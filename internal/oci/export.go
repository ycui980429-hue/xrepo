package oci

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// ExportFormat 导出格式。
type ExportFormat string

const (
	// ExportOCILayout 导出为标准 OCI Image Layout，兼容 skopeo / crane / containerd。
	ExportOCILayout ExportFormat = "oci-layout"
	// ExportDockerArchive 导出为 docker save 兼容格式，可直接 docker load 导入。
	ExportDockerArchive ExportFormat = "docker-archive"
	// ExportXrepoArchive 导出为本项目扩展格式，额外携带 xrepo.json 元数据。
	ExportXrepoArchive ExportFormat = "xrepo-archive"
)

// ExportOptions 导出参数。
type ExportOptions struct {
	// Format 导出格式，默认 oci-layout。
	Format ExportFormat
	// Repository 仓库全名，写入归档注解。
	Repository string
	// Tag 标签名，写入归档注解。
	Tag string
	// Compression 压缩方式：none / gzip，默认 none。
	Compression string
}

// ExportSource 导出数据源，由服务层提供，屏蔽存储细节。
type ExportSource interface {
	// OpenBlob 打开指定摘要的内容流，调用方负责关闭。
	OpenBlob(digest string) (io.ReadCloser, error)
	// BlobSize 返回指定摘要的体积，tar 头需要准确长度。
	BlobSize(digest string) (int64, error)
	// RootManifest 返回仓库标签对应的顶层对象（manifest 或 index）原始内容与媒体类型。
	RootManifest() (raw []byte, mediaType string, err error)
	// ResolveBlob 返回从顶层对象出发递归可达的全部 blob 摘要列表。
	ResolveBlob() ([]string, error)
}

// leafLayer 导出需要的层引用。
type exportLayer struct {
	// Digest 层摘要。
	Digest string
	// Size 层体积。
	Size int64
}

// Export 按指定格式写出归档到 writer。
//
// 三种格式共用同一套可达性遍历逻辑，差异仅在最终打包结构：
//   - OCI Layout：blobs/<algo>/<hex> + index.json + oci-layout；
//   - docker-archive：manifest.json + 各层文件 + 配置 JSON；
//   - xrepo-archive：OCI Layout + xrepo.json 元数据。
func Export(writer io.Writer, source ExportSource, options ExportOptions) error {
	if options.Format == "" {
		options.Format = ExportOCILayout
	}

	rootRaw, rootMediaType, err := source.RootManifest()
	if err != nil {
		return fmt.Errorf("读取顶层 manifest 失败: %w", err)
	}
	rootDigest, err := digestOfBytes(rootRaw)
	if err != nil {
		return err
	}

	blobDigests, err := source.ResolveBlob()
	if err != nil {
		return fmt.Errorf("解析 blob 依赖失败: %w", err)
	}

	tarWriter := tar.NewWriter(writer)
	defer func() { _ = tarWriter.Close() }()

	switch options.Format {
	case ExportDockerArchive:
		err = exportDockerArchive(tarWriter, source, rootRaw, rootMediaType, rootDigest, blobDigests, options)
	case ExportXrepoArchive:
		err = exportOCILayout(tarWriter, source, rootRaw, rootMediaType, rootDigest, blobDigests, options, true)
	case ExportOCILayout:
		err = exportOCILayout(tarWriter, source, rootRaw, rootMediaType, rootDigest, blobDigests, options, false)
	default:
		return fmt.Errorf("不支持的导出格式: %s", options.Format)
	}
	if err != nil {
		return err
	}
	return tarWriter.Close()
}

// exportOCILayout 写出 OCI Image Layout 结构。
func exportOCILayout(tarWriter *tar.Writer, source ExportSource, rootRaw []byte,
	rootMediaType, rootDigest string, blobDigests []string, options ExportOptions, withMeta bool) error {

	layoutJson := []byte(`{"imageLayoutVersion":"1.0.0"}`)
	if err := writeTarEntry(tarWriter, "oci-layout", layoutJson, 0o640); err != nil {
		return err
	}

	index := Index{
		SchemaVersion: 2,
		MediaType:     MediaTypeOCIIndex,
		Manifests: []Descriptor{{
			MediaType: rootMediaType,
			Digest:    rootDigest,
			Size:      int64(len(rootRaw)),
			Annotations: map[string]string{
				"org.opencontainers.image.ref.name": options.Tag,
				"io.xrepo.repository":               options.Repository,
				"io.xrepo.tag":                      options.Tag,
			},
		}},
	}
	indexRaw, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 index.json 失败: %w", err)
	}
	if err := writeTarEntry(tarWriter, "index.json", indexRaw, 0o640); err != nil {
		return err
	}

	// 先写顶层对象本体，再写其余 blob。
	if err := writeBlobEntry(tarWriter, source, rootDigest, rootRaw); err != nil {
		return err
	}
	for _, digest := range blobDigests {
		if digest == rootDigest {
			continue
		}
		if err := writeBlobFromSource(tarWriter, source, digest); err != nil {
			return err
		}
	}

	if withMeta {
		meta := map[string]any{
			"format":     string(ExportXrepoArchive),
			"version":    "1.0.0",
			"repository": options.Repository,
			"tag":        options.Tag,
			"digest":     rootDigest,
			"mediaType":  rootMediaType,
			"exportedAt": time.Now().UTC().Format(time.RFC3339),
			"generator":  "xrepo",
		}
		metaRaw, err := json.MarshalIndent(meta, "", "  ")
		if err != nil {
			return fmt.Errorf("序列化元数据失败: %w", err)
		}
		if err := writeTarEntry(tarWriter, "xrepo.json", metaRaw, 0o640); err != nil {
			return err
		}
	}
	return nil
}

// exportDockerArchive 写出 docker save 兼容结构。
func exportDockerArchive(tarWriter *tar.Writer, source ExportSource, rootRaw []byte,
	rootMediaType, rootDigest string, blobDigests []string, options ExportOptions) error {

	if IsIndexMediaType(rootMediaType) {
		return fmt.Errorf("dcoker-archive 格式不支持多架构索引，请改用 oci-layout 格式导出")
	}

	manifest, err := ParseManifest(rootRaw)
	if err != nil {
		return fmt.Errorf("解析 manifest 失败: %w", err)
	}

	configRaw, err := readBlobAll(source, manifest.Config.Digest)
	if err != nil {
		return err
	}
	configName := layerFileName(manifest.Config.Digest)
	if !hasJsonSuffix(configName) {
		configName += ".json"
	}
	if err := writeTarEntry(tarWriter, configName, configRaw, 0o640); err != nil {
		return err
	}

	layerFiles := make([]string, 0, len(manifest.Layers))
	for _, layer := range manifest.Layers {
		// docker save 旧格式要求层文件位于以摘要命名的目录内且名为 layer.tar。
		layerPath := layerFileName(layer.Digest) + "/layer.tar"
		if err := writeBlobAs(tarWriter, source, layer.Digest, layerPath, layer.Size); err != nil {
			return err
		}
		layerFiles = append(layerFiles, layerPath)
	}

	repoTag := options.Repository + ":" + options.Tag
	dockerManifest := []map[string]any{{
		"Config":   configName,
		"RepoTags": []string{repoTag},
		"Layers":   layerFiles,
	}}
	// 补齐多标签场景需要的 repositories 文件，旧版 docker 依赖此文件。
	repositories := map[string]map[string]string{
		options.Repository: {options.Tag: layerFileName(rootDigest)},
	}

	manifestRaw, err := json.MarshalIndent(dockerManifest, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 manifest.json 失败: %w", err)
	}
	if err := writeTarEntry(tarWriter, "manifest.json", manifestRaw, 0o640); err != nil {
		return err
	}

	repositoriesRaw, err := json.MarshalIndent(repositories, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 repositories 失败: %w", err)
	}
	return writeTarEntry(tarWriter, "repositories", repositoriesRaw, 0o640)
}

// writeBlobEntry 写出内存中已知内容的 blob。
func writeBlobEntry(tarWriter *tar.Writer, source ExportSource, digest string, raw []byte) error {
	path := blobPathOf(digest)
	return writeTarEntry(tarWriter, path, raw, 0o640)
}

// writeBlobFromSource 从数据源读取 blob 并按 OCI Layout 路径写出。
func writeBlobFromSource(tarWriter *tar.Writer, source ExportSource, digest string) error {
	size, err := source.BlobSize(digest)
	if err != nil {
		return fmt.Errorf("获取 blob %s 体积失败: %w", digest, err)
	}
	return writeBlobAs(tarWriter, source, digest, blobPathOf(digest), size)
}

// writeBlobAs 从数据源读取 blob 并写到指定归档路径。
// size 必须为准确体积：tar 头不接受负值，未知长度需由调用方先行测量。
func writeBlobAs(tarWriter *tar.Writer, source ExportSource, digest, archivePath string, size int64) error {
	reader, err := source.OpenBlob(digest)
	if err != nil {
		return fmt.Errorf("读取 blob %s 失败: %w", digest, err)
	}
	defer func() { _ = reader.Close() }()

	header := &tar.Header{
		Name:    archivePath,
		Mode:    0o640,
		ModTime: time.Now(),
		Format:  tar.FormatPAX,
		Size:    size,
	}
	if err := tarWriter.WriteHeader(header); err != nil {
		return fmt.Errorf("写出归档头失败: %w", err)
	}
	if _, err := io.Copy(tarWriter, reader); err != nil {
		return fmt.Errorf("写出 blob 内容失败: %w", err)
	}
	return nil
}

// readBlobAll 读取 blob 全部内容。
func readBlobAll(source ExportSource, digest string) ([]byte, error) {
	reader, err := source.OpenBlob(digest)
	if err != nil {
		return nil, fmt.Errorf("读取 blob %s 失败: %w", digest, err)
	}
	defer func() { _ = reader.Close() }()

	content, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("读取 blob 内容失败: %w", err)
	}
	return content, nil
}

// writeTarEntry 写出一个内存内容的归档条目。
func writeTarEntry(tarWriter *tar.Writer, name string, content []byte, mode int64) error {
	header := &tar.Header{
		Name:    name,
		Mode:    mode,
		ModTime: time.Now(),
		Size:    int64(len(content)),
		Format:  tar.FormatPAX,
	}
	if err := tarWriter.WriteHeader(header); err != nil {
		return fmt.Errorf("写出归档头失败: %w", err)
	}
	if _, err := tarWriter.Write(content); err != nil {
		return fmt.Errorf("写出归档内容失败: %w", err)
	}
	return nil
}

// blobPathOf 计算 OCI Layout 中的 blob 归档路径。
func blobPathOf(digest string) string {
	parts := splitDigest(digest)
	return "blobs/" + parts[0] + "/" + parts[1]
}

// splitDigest 拆分摘要为算法与十六进制两段，格式非法时按 sha256 兜底。
func splitDigest(digest string) [2]string {
	for i := 0; i < len(digest); i++ {
		if digest[i] == ':' {
			return [2]string{digest[:i], digest[i+1:]}
		}
	}
	return [2]string{"sha256", digest}
}

// hasJsonSuffix 判断文件名是否以 .json 结尾。
func hasJsonSuffix(name string) bool {
	return len(name) > 5 && name[len(name)-5:] == ".json"
}

// FileExportSource 基于本地文件系统的导出数据源，供 CLI 与服务层复用。
type FileExportSource struct {
	// RootManifestRaw 顶层对象内容。
	RootManifestRaw []byte
	// RootMediaType 顶层对象媒体类型。
	RootMediaType string
	// Blobs 摘要到本地文件路径的映射。
	Blobs map[string]string
	// Resolved 递归可达的摘要列表。
	Resolved []string
	// Opener 自定义打开函数，为空时按 Blobs 映射打开本地文件。
	Opener func(digest string) (io.ReadCloser, error)
	// SizeProvider 自定义体积查询函数，为空时按 Blobs 映射读取文件大小。
	SizeProvider func(digest string) (int64, error)
}

// OpenBlob 打开指定摘要内容。
func (s *FileExportSource) OpenBlob(digest string) (io.ReadCloser, error) {
	if s.Opener != nil {
		return s.Opener(digest)
	}
	path, ok := s.Blobs[digest]
	if !ok {
		return nil, fmt.Errorf("blob 不存在: %s", digest)
	}
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("blob 文件缺失: %s", digest)
		}
		return nil, err
	}
	return file, nil
}

// BlobSize 返回指定摘要的体积。
func (s *FileExportSource) BlobSize(digest string) (int64, error) {
	if s.SizeProvider != nil {
		return s.SizeProvider(digest)
	}
	path, ok := s.Blobs[digest]
	if !ok {
		return 0, fmt.Errorf("blob 不存在: %s", digest)
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0, fmt.Errorf("读取 blob 体积失败: %w", err)
	}
	return info.Size(), nil
}

// RootManifest 返回顶层对象内容与媒体类型。
func (s *FileExportSource) RootManifest() ([]byte, string, error) {
	return s.RootManifestRaw, s.RootMediaType, nil
}

// ResolveBlob 返回递归可达摘要列表。
func (s *FileExportSource) ResolveBlob() ([]string, error) {
	return s.Resolved, nil
}
