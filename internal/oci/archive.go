package oci

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// 归档解析相关错误。
var (
	// ErrArchiveUnsupported 无法识别的归档格式。
	ErrArchiveUnsupported = errors.New("无法识别的镜像归档格式")
	// ErrArchiveBroken 归档内容缺失或损坏。
	ErrArchiveBroken = errors.New("镜像归档内容不完整或已损坏")
	// ErrArchiveUnsafe 归档包含不安全路径（路径穿越、绝对路径、符号链接）。
	ErrArchiveUnsafe = errors.New("镜像归档包含不安全路径")
)

// 归档内单文件体积上限（64 GiB），防止恶意归档撑爆磁盘。
const maxArchiveEntryBytes int64 = 64 << 30

// ArchiveImage 归档中的单个镜像，已展开为可直接入库的结构。
type ArchiveImage struct {
	// Repository 仓库全名，如 library/nginx。
	Repository string
	// Tag 标签名。
	Tag string
	// RootDigest 顶层对象摘要：单架构镜像等于 manifest 摘要，
	// 多架构镜像等于 index 摘要。
	RootDigest string
	// RootMediaType 顶层对象媒体类型。
	RootMediaType string
	// RootRaw 顶层对象原始 JSON 字节。
	RootRaw []byte
	// ManifestDigest 主平台单架构 manifest 摘要，用于平台筛选与展示。
	ManifestDigest string
	// Platform 主平台信息（多架构索引取第一个可识别平台）。
	Platform *Platform
	// Manifests 所有单架构 manifest，含多架构索引下的子 manifest。
	Manifests []ArchiveManifest
	// CreatedAt 镜像构建时间，取自配置 JSON。
	CreatedAt string
	// SizeBytes 镜像总占用（配置 + 全部层，去重前）。
	SizeBytes int64
}

// ArchiveManifest 归档中的单个 manifest 及其关联内容。
type ArchiveManifest struct {
	// Digest manifest 摘要。
	Digest string
	// MediaType manifest 媒体类型。
	MediaType string
	// Raw manifest 原始 JSON 字节。
	Raw []byte
	// ConfigDigest 配置摘要。
	ConfigDigest string
	// ConfigRaw 配置原始 JSON 字节。
	ConfigRaw []byte
	// Platform 平台信息。
	Platform *Platform
	// Layers 层描述符，摘要已归一化为存储摘要。
	Layers []Descriptor
}

// Archive 已解析的镜像归档。
type Archive struct {
	// Format 归档格式。
	Format ArchiveFormat
	// WorkDir 解包后的工作目录，调用方负责清理。
	WorkDir string
	// Images 归档内的镜像列表。
	Images []*ArchiveImage
	// BlobCount 去重后的 blob 数量。
	BlobCount int
	// TotalBytes 去重后的总字节数。
	TotalBytes int64

	// blobPaths 摘要到实际文件路径的映射，由解析过程填充。
	blobPaths map[string]string
}

// BlobPaths 返回“摘要 -> 文件路径”映射，供服务层直接把文件纳入内容寻址存储。
// 所有格式在解析阶段已归一化为 OCI layout，因此映射来源统一。
func (a *Archive) BlobPaths() map[string]string {
	return a.blobPaths
}

// ExtractArchive 将 tar 归档解包到工作目录并解析。
//
// 解析阶段统一做格式归一化：docker save 的未压缩层会被重新计算摘要并写入
// blobs/ 目录，manifest 亦重写为 OCI 媒体类型，从而让后续导入逻辑无需区分格式。
func ExtractArchive(reader io.Reader, workDir string) (*Archive, error) {
	if err := os.MkdirAll(workDir, 0o750); err != nil {
		return nil, fmt.Errorf("创建解包目录失败: %w", err)
	}

	if err := extractTar(reader, workDir); err != nil {
		return nil, err
	}

	hasOciLayout := fileExists(filepath.Join(workDir, "oci-layout"))
	hasIndexJson := fileExists(filepath.Join(workDir, "index.json"))
	hasManifestJson := fileExists(filepath.Join(workDir, "manifest.json"))

	switch DetectArchiveFormat(hasManifestJson, hasOciLayout, hasIndexJson) {
	case FormatOCILayout:
		return parseOCILayout(workDir)
	case FormatDockerArchive:
		return parseDockerArchive(workDir)
	default:
		return nil, fmt.Errorf("%w: 未找到 manifest.json 或 oci-layout/index.json", ErrArchiveUnsupported)
	}
}

// extractTar 解包 tar 并做安全检查：
//   - 拒绝绝对路径与 .. 穿越；
//   - 拒绝符号链接、硬链接、设备文件（镜像归档不应包含）；
//   - 单文件体积与总条目数受限。
func extractTar(reader io.Reader, workDir string) error {
	tarReader := tar.NewReader(reader)
	root := filepath.Clean(workDir)
	entryCount := 0

	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: 读取归档失败: %v", ErrArchiveBroken, err)
		}

		entryCount++
		if entryCount > 2_000_000 {
			return fmt.Errorf("%w: 归档条目过多", ErrArchiveBroken)
		}

		name := filepath.Clean(strings.TrimPrefix(header.Name, "./"))
		if name == "." || name == "" {
			continue
		}
		if filepath.IsAbs(name) || name == ".." ||
			strings.HasPrefix(name, ".."+string(filepath.Separator)) ||
			strings.Contains(name, ".."+string(filepath.Separator)) {
			return fmt.Errorf("%w: %s", ErrArchiveUnsafe, header.Name)
		}

		target := filepath.Join(root, name)
		if target != root && !strings.HasPrefix(target, root+string(filepath.Separator)) {
			return fmt.Errorf("%w: %s", ErrArchiveUnsafe, header.Name)
		}

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o750); err != nil {
				return fmt.Errorf("创建目录失败: %w", err)
			}
		case tar.TypeReg:
			if header.Size > maxArchiveEntryBytes {
				return fmt.Errorf("%w: 文件 %s 超过体积上限", ErrArchiveBroken, header.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
				return fmt.Errorf("创建父目录失败: %w", err)
			}
			file, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
			if err != nil {
				return fmt.Errorf("创建文件失败: %w", err)
			}
			if _, err := io.Copy(file, io.LimitReader(tarReader, header.Size)); err != nil {
				_ = file.Close()
				return fmt.Errorf("写入文件失败: %w", err)
			}
			if err := file.Close(); err != nil {
				return fmt.Errorf("关闭文件失败: %w", err)
			}
		case tar.TypeSymlink, tar.TypeLink:
			// 镜像归档中不应出现链接；拒绝以免解包逃逸工作目录。
			return fmt.Errorf("%w: 归档包含链接 %s", ErrArchiveUnsafe, header.Name)
		default:
			// 跳过设备文件、FIFO 等其余类型。
			continue
		}
	}
	return nil
}

// dockerManifestEntry docker save 中 manifest.json 的元素结构。
type dockerManifestEntry struct {
	Config   string   `json:"Config"`
	RepoTags []string `json:"RepoTags"`
	Layers   []string `json:"Layers"`
}

// parseDockerArchive 解析 docker save 归档并归一化为 OCI 结构。
//
// 关键差异处理：
//   - docker save 的层文件为未压缩 tar，摘要需按文件实际内容重新计算；
//   - 同一份层可能被多个镜像复用，按内容摘要天然去重；
//   - 层内文件名与 diffId 的对应关系仅在 repositories/config 中体现，本实现
//     以内容摘要为准，保证导入后拉取内容一致。
func parseDockerArchive(workDir string) (*Archive, error) {
	raw, err := os.ReadFile(filepath.Join(workDir, "manifest.json"))
	if err != nil {
		return nil, fmt.Errorf("%w: 读取 manifest.json 失败", ErrArchiveBroken)
	}

	var entries []dockerManifestEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("%w: 解析 manifest.json 失败: %v", ErrArchiveBroken, err)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("%w: manifest.json 为空", ErrArchiveBroken)
	}

	archive := &Archive{
		Format:    FormatDockerArchive,
		WorkDir:   workDir,
		blobPaths: make(map[string]string),
	}

	// layerDigestCache 缓存层文件路径到摘要的映射，避免同一层重复哈希。
	layerDigestCache := make(map[string]string)

	for _, entry := range entries {
		if len(entry.RepoTags) == 0 {
			// 无标签的中间镜像（dangling）跳过，避免导入不可达对象。
			continue
		}

		configPath := filepath.Join(workDir, filepath.Clean(entry.Config))
		configRaw, err := os.ReadFile(configPath)
		if err != nil {
			return nil, fmt.Errorf("%w: 读取镜像配置 %s 失败", ErrArchiveBroken, entry.Config)
		}
		configDigest, err := digestOfBytes(configRaw)
		if err != nil {
			return nil, err
		}
		if err := archive.registerBlob(configPath, configDigest, configRaw); err != nil {
			return nil, err
		}

		imageConfig, _ := ParseImageConfig(configRaw)
		platform := imageConfig.ParsedPlatform()

		layers := make([]Descriptor, 0, len(entry.Layers))
		for _, layerFile := range entry.Layers {
			layerPath := filepath.Join(workDir, filepath.Clean(layerFile))
			layerDigest, ok := layerDigestCache[layerPath]
			if !ok {
				digest, _, err := digestOfFile(layerPath)
				if err != nil {
					return nil, fmt.Errorf("%w: 读取层文件 %s 失败", ErrArchiveBroken, layerFile)
				}
				layerDigest = digest
				layerDigestCache[layerPath] = digest
			}
			// 统一以未压缩 tar 媒体类型标记，与实际内容一致。
			layers = append(layers, Descriptor{
				MediaType: MediaTypeOCILayer,
				Digest:    layerDigest,
				Size:      fileSize(layerPath),
			})
			if _, exists := archive.blobPaths[layerDigest]; !exists {
				archive.blobPaths[layerDigest] = layerPath
			}
		}

		manifest := Manifest{
			SchemaVersion: 2,
			MediaType:     MediaTypeOCIManifest,
			Config: Descriptor{
				MediaType: MediaTypeOCIConfig,
				Digest:    configDigest,
				Size:      int64(len(configRaw)),
			},
			Layers: layers,
		}
		manifestRaw, err := json.Marshal(manifest)
		if err != nil {
			return nil, fmt.Errorf("序列化 manifest 失败: %w", err)
		}
		manifestDigest, err := digestOfBytes(manifestRaw)
		if err != nil {
			return nil, err
		}
		// manifest 需要落成文件才能被统一导入，写入工作目录。
		manifestPath := filepath.Join(workDir, ".normalized", layerFileName(manifestDigest)+".json")
		if err := os.MkdirAll(filepath.Dir(manifestPath), 0o750); err != nil {
			return nil, fmt.Errorf("创建归一化目录失败: %w", err)
		}
		if err := os.WriteFile(manifestPath, manifestRaw, 0o640); err != nil {
			return nil, fmt.Errorf("写入归一化 manifest 失败: %w", err)
		}
		archive.blobPaths[manifestDigest] = manifestPath

		archiveManifest := ArchiveManifest{
			Digest:       manifestDigest,
			MediaType:    MediaTypeOCIManifest,
			Raw:          manifestRaw,
			ConfigDigest: configDigest,
			ConfigRaw:    configRaw,
			Platform:     platform,
			Layers:       layers,
		}

		for _, repoTag := range entry.RepoTags {
			repository, tag := SplitRepoTag(repoTag)
			image := &ArchiveImage{
				Repository:     repository,
				Tag:            tag,
				RootDigest:     manifestDigest,
				RootMediaType:  MediaTypeOCIManifest,
				RootRaw:        manifestRaw,
				ManifestDigest: manifestDigest,
				Platform:       platform,
				Manifests:      []ArchiveManifest{archiveManifest},
				SizeBytes:      int64(len(configRaw)),
			}
			if imageConfig != nil {
				image.CreatedAt = imageConfig.Created
			}
			for _, layer := range layers {
				image.SizeBytes += layer.Size
			}
			archive.Images = append(archive.Images, image)
		}
	}

	if len(archive.Images) == 0 {
		return nil, fmt.Errorf("%w: 归档内无可用镜像标签", ErrArchiveBroken)
	}

	archive.computeStats()
	return archive, nil
}

// parseOCILayout 解析 OCI Image Layout 与 xrepo-archive。
func parseOCILayout(workDir string) (*Archive, error) {
	indexRaw, err := os.ReadFile(filepath.Join(workDir, "index.json"))
	if err != nil {
		return nil, fmt.Errorf("%w: 读取 index.json 失败", ErrArchiveBroken)
	}
	index, err := ParseIndex(indexRaw)
	if err != nil {
		return nil, fmt.Errorf("%w: 解析 index.json 失败: %v", ErrArchiveBroken, err)
	}
	if len(index.Manifests) == 0 {
		return nil, fmt.Errorf("%w: index.json 中无 manifest", ErrArchiveBroken)
	}

	format := FormatOCILayout
	if fileExists(filepath.Join(workDir, "xrepo.json")) {
		format = FormatXrepoArchive
	}
	archive := &Archive{
		Format:    format,
		WorkDir:   workDir,
		blobPaths: make(map[string]string),
	}

	for _, desc := range index.Manifests {
		raw, path, err := readOCILayoutBlob(workDir, desc.Digest)
		if err != nil {
			return nil, err
		}
		archive.blobPaths[desc.Digest] = path

		repository, tag := tagOfDescriptor(desc)
		repository = normalizeRepositoryName(repository)

		if IsIndexMediaType(desc.MediaType) {
			subIndex, err := ParseIndex(raw)
			if err != nil {
				return nil, fmt.Errorf("%w: 解析子索引失败: %v", ErrArchiveBroken, err)
			}
			image, err := archive.buildIndexImage(repository, tag, desc, subIndex, raw)
			if err != nil {
				return nil, err
			}
			archive.Images = append(archive.Images, image)
			continue
		}

		manifest, err := ParseManifest(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: 解析 manifest 失败: %v", ErrArchiveBroken, err)
		}
		image, err := archive.buildManifestImage(workDir, repository, tag, desc, manifest, raw)
		if err != nil {
			return nil, err
		}
		archive.Images = append(archive.Images, image)
	}

	if len(archive.Images) == 0 {
		return nil, fmt.Errorf("%w: index.json 中无可用镜像", ErrArchiveBroken)
	}

	archive.computeStats()
	return archive, nil
}

// buildIndexImage 由多架构索引构造镜像条目。
func (a *Archive) buildIndexImage(repository, tag string, desc Descriptor, index *Index, raw []byte) (*ArchiveImage, error) {
	image := &ArchiveImage{
		Repository:    repository,
		Tag:           tag,
		RootDigest:    desc.Digest,
		RootMediaType: desc.MediaType,
		RootRaw:       raw,
	}
	if desc.Platform != nil {
		image.Platform = desc.Platform
	}

	for _, subDesc := range index.Manifests {
		manifestRaw, manifestPath, err := readOCILayoutBlob(a.WorkDir, subDesc.Digest)
		if err != nil {
			return nil, err
		}
		a.blobPaths[subDesc.Digest] = manifestPath

		manifest, err := ParseManifest(manifestRaw)
		if err != nil {
			return nil, fmt.Errorf("%w: 解析子 manifest %s 失败: %v", ErrArchiveBroken, subDesc.Digest, err)
		}

		configRaw, configPath, err := readOCILayoutBlob(a.WorkDir, manifest.Config.Digest)
		if err != nil {
			return nil, err
		}
		a.blobPaths[manifest.Config.Digest] = configPath

		imageConfig, _ := ParseImageConfig(configRaw)
		platform := subDesc.Platform
		if platform == nil && imageConfig != nil {
			platform = imageConfig.ParsedPlatform()
		}
		if image.Platform == nil && platform != nil {
			image.Platform = platform
		}

		if err := a.validateLayers(manifest.Layers); err != nil {
			return nil, err
		}

		image.Manifests = append(image.Manifests, ArchiveManifest{
			Digest:       subDesc.Digest,
			MediaType:    subDesc.MediaType,
			Raw:          manifestRaw,
			ConfigDigest: manifest.Config.Digest,
			ConfigRaw:    configRaw,
			Platform:     platform,
			Layers:       manifest.Layers,
		})

		image.SizeBytes += manifest.Config.Size
		for _, layer := range manifest.Layers {
			image.SizeBytes += layer.Size
		}
		if image.CreatedAt == "" && imageConfig != nil {
			image.CreatedAt = imageConfig.Created
		}
	}

	if len(image.Manifests) > 0 {
		image.ManifestDigest = image.Manifests[0].Digest
	}
	return image, nil
}

// buildManifestImage 由单架构 manifest 构造镜像条目。
func (a *Archive) buildManifestImage(workDir, repository, tag string, desc Descriptor, manifest *Manifest, raw []byte) (*ArchiveImage, error) {
	configRaw, configPath, err := readOCILayoutBlob(workDir, manifest.Config.Digest)
	if err != nil {
		return nil, err
	}
	a.blobPaths[manifest.Config.Digest] = configPath

	imageConfig, _ := ParseImageConfig(configRaw)
	platform := desc.Platform
	if platform == nil && imageConfig != nil {
		platform = imageConfig.ParsedPlatform()
	}
	if err := a.validateLayers(manifest.Layers); err != nil {
		return nil, err
	}

	image := &ArchiveImage{
		Repository:     repository,
		Tag:            tag,
		RootDigest:     desc.Digest,
		RootMediaType:  desc.MediaType,
		RootRaw:        raw,
		ManifestDigest: desc.Digest,
		Platform:       platform,
		Manifests: []ArchiveManifest{{
			Digest:       desc.Digest,
			MediaType:    desc.MediaType,
			Raw:          raw,
			ConfigDigest: manifest.Config.Digest,
			ConfigRaw:    configRaw,
			Platform:     platform,
			Layers:       manifest.Layers,
		}},
		SizeBytes: manifest.Config.Size,
	}
	if imageConfig != nil {
		image.CreatedAt = imageConfig.Created
	}
	for _, layer := range manifest.Layers {
		image.SizeBytes += layer.Size
	}
	return image, nil
}

// validateLayers 校验层描述符：非分发层离线不可用，必须拒绝。
func (a *Archive) validateLayers(layers []Descriptor) error {
	for _, layer := range layers {
		if err := validateDigest(layer.Digest); err != nil {
			return fmt.Errorf("%w: %v", ErrArchiveBroken, err)
		}
		if len(layer.Urls) > 0 || layer.MediaType == MediaTypeOCINondistributable ||
			layer.MediaType == MediaTypeDockerForeignLayer {
			return fmt.Errorf("%w: 层 %s 为非分发层，离线环境无法导入", ErrArchiveBroken, layer.Digest)
		}
		path, err := ociBlobPath(a.WorkDir, layer.Digest)
		if err != nil {
			return err
		}
		if _, exists := a.blobPaths[layer.Digest]; !exists {
			a.blobPaths[layer.Digest] = path
		}
	}
	return nil
}

// registerBlob 登记一个内存中的 blob 内容，必要时落盘以便统一处理。
func (a *Archive) registerBlob(sourcePath, digest string, content []byte) error {
	if _, exists := a.blobPaths[digest]; exists {
		return nil
	}
	if sourcePath != "" && fileExists(sourcePath) {
		a.blobPaths[digest] = sourcePath
		return nil
	}
	targetPath := filepath.Join(a.WorkDir, ".normalized", layerFileName(digest))
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o750); err != nil {
		return fmt.Errorf("创建归一化目录失败: %w", err)
	}
	if err := os.WriteFile(targetPath, content, 0o640); err != nil {
		return fmt.Errorf("写入归一化内容失败: %w", err)
	}
	a.blobPaths[digest] = targetPath
	return nil
}

// computeStats 汇总去重后的 blob 数量与总字节数。
func (a *Archive) computeStats() {
	a.BlobCount = len(a.blobPaths)
	var total int64
	for _, path := range a.blobPaths {
		total += fileSize(path)
	}
	a.TotalBytes = total
}

// readOCILayoutBlob 读取 OCI layout 中的 blob 内容并返回路径。
func readOCILayoutBlob(workDir, digest string) ([]byte, string, error) {
	path, err := ociBlobPath(workDir, digest)
	if err != nil {
		return nil, "", err
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("%w: 读取 %s 失败", ErrArchiveBroken, digest)
	}
	return content, path, nil
}

// ociBlobPath 计算 OCI Layout 中摘要对应的 blob 路径并校验存在性。
func ociBlobPath(workDir, digest string) (string, error) {
	if err := validateDigest(digest); err != nil {
		return "", fmt.Errorf("%w: %v", ErrArchiveBroken, err)
	}
	parts := strings.SplitN(digest, ":", 2)
	path := filepath.Join(workDir, "blobs", parts[0], parts[1])
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: 缺少 blob %s", ErrArchiveBroken, digest)
	}
	return path, nil
}

// tagOfDescriptor 从描述符注解中提取仓库与标签。
// OCI 规范的 org.opencontainers.image.ref.name 通常只含标签，
// 本项目扩展注解 io.xrepo.repository 携带完整仓库名。
func tagOfDescriptor(desc Descriptor) (repository, tag string) {
	if desc.Annotations == nil {
		return "library/unnamed", "latest"
	}
	repository = desc.Annotations["io.xrepo.repository"]
	tag = desc.Annotations["io.xrepo.tag"]

	refName := strings.TrimSpace(desc.Annotations["org.opencontainers.image.ref.name"])
	if refName != "" {
		refRepo, refTag := SplitRepoTag(refName)
		if repository == "" {
			repository = refRepo
		}
		if tag == "" {
			tag = refTag
		}
	}
	if repository == "" {
		repository = "library/unnamed"
	}
	if tag == "" {
		tag = "latest"
	}
	return repository, tag
}

// SplitRepoTag 拆分 repo:tag，缺少标签时默认 latest；同时剥离摘要后缀。
func SplitRepoTag(ref string) (repository, tag string) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", ""
	}
	if idx := strings.Index(ref, "@"); idx >= 0 {
		ref = ref[:idx]
	}
	lastSlash := strings.LastIndex(ref, "/")
	lastColon := strings.LastIndex(ref, ":")
	if lastColon > lastSlash && lastColon >= 0 {
		repository = ref[:lastColon]
		tag = ref[lastColon+1:]
	} else {
		repository = ref
	}
	if tag == "" {
		tag = "latest"
	}
	return repository, tag
}

// normalizeRepositoryName 规范化仓库名：去掉 registry 前缀与多余斜杠，
// 单段名称补 library/ 命名空间，保证与仓库命名规则一致。
func normalizeRepositoryName(name string) string {
	name = strings.Trim(strings.TrimSpace(name), "/")
	if name == "" {
		return "library/unnamed"
	}
	// 去掉首个 / 之前形如 host:port 的 registry 前缀。
	if idx := strings.Index(name, "/"); idx > 0 {
		first := name[:idx]
		if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
			name = name[idx+1:]
		}
	}
	if !strings.Contains(name, "/") {
		name = "library/" + name
	}
	return name
}

// fileSize 返回文件体积，读取失败时返回 0。
func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// layerFileName 将摘要转换为文件名（去掉算法前缀）。
func layerFileName(digest string) string {
	return strings.TrimPrefix(strings.TrimSpace(digest), "sha256:")
}

// fileExists 判断文件是否存在且为普通文件。
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
