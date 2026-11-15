package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/oci"
	"github.com/xrepo/xrepo/internal/runtime"
	"github.com/xrepo/xrepo/internal/runtime/native"
)

// nativeResolver 把 xrepo 的镜像仓库适配为自研引擎的镜像解析器。
//
// 职责：引擎问"这个镜像有哪些层、层内容在哪"，本适配器回答。
// 这样引擎无需了解内容寻址存储的目录结构，仓库也无需了解容器细节，
// 两者通过这个薄适配层解耦。
type nativeResolver struct {
	// images 镜像服务。
	images *ImageService
	// store 仓储聚合，用于查询标签与镜像元信息。
	store interface {
		TagLookup(ctx context.Context, repository, tag string) (*model.Tag, error)
	}
}

// NewNativeDriver 构造自研引擎驱动，注入镜像解析器。
//
// 返回的是 runtime.Driver，上层无需感知自研与 Docker 的差异。
func NewNativeDriver(rootDir string, images *ImageService) runtime.Driver {
	resolver := &imageResolver{images: images}
	return native.NewDriver(rootDir, resolver)
}

// imageResolver 实现 native.ImageResolver。
type imageResolver struct {
	// images 镜像服务。
	images *ImageService
}

// Resolve 解析镜像引用为引擎所需的元信息。
func (r *imageResolver) Resolve(ctx context.Context, reference string) (*native.ImageMeta, error) {
	// 拆分为仓库与标签。
	repository, tag := splitReference(reference)
	if repository == "" {
		return nil, fmt.Errorf("镜像引用不合法: %s", reference)
	}

	// 读取 manifest，得到层与配置的描述符。
	content, mediaType, err := r.images.GetManifest(ctx, repository, tag)
	if err != nil {
		return nil, err
	}

	// 多架构索引：取第一个可运行平台（与本机架构匹配优先）。
	if oci.IsIndexMediaType(mediaType) {
		manifest, pickedTag, err := r.pickPlatformManifest(ctx, content, repository)
		if err != nil {
			return nil, err
		}
		tag = pickedTag
		content = manifest
	}

	manifest, err := oci.ParseManifest(content)
	if err != nil {
		return nil, fmt.Errorf("解析 manifest 失败: %w", err)
	}

	// 读取配置 JSON，取入口点与环境变量。
	configRaw, err := r.readBlob(ctx, manifest.Config.Digest)
	if err != nil {
		return nil, fmt.Errorf("读取镜像配置失败: %w", err)
	}
	imageConfig, err := oci.ParseImageConfig(configRaw)
	if err != nil {
		return nil, fmt.Errorf("解析镜像配置失败: %w", err)
	}

	// 收集层摘要。
	layers := make([]string, 0, len(manifest.Layers))
	var totalSize int64
	for _, layer := range manifest.Layers {
		if !oci.IsLayerMediaType(layer.MediaType) {
			continue
		}
		layers = append(layers, layer.Digest)
		totalSize += layer.Size
	}
	if len(layers) == 0 {
		return nil, fmt.Errorf("镜像 %s 不包含可用的文件层", reference)
	}

	platform := imageConfig.ParsedPlatform()
	meta := &native.ImageMeta{
		Id:           manifest.Config.Digest,
		References:   []string{repository + ":" + tag},
		Layers:       layers,
		ConfigDigest: manifest.Config.Digest,
		Env:          imageConfig.Config.Env,
		Entrypoint:   imageConfig.Config.Entrypoint,
		Cmd:          imageConfig.Config.Cmd,
		WorkingDir:   imageConfig.Config.WorkingDir,
		User:         imageConfig.Config.User,
		SizeBytes:    totalSize,
		CreatedAt:    imageConfig.CreatedAt(),
	}
	if platform != nil {
		meta.Architecture = platform.Architecture
		meta.Os = platform.Os
	}
	return meta, nil
}

// pickPlatformManifest 从多架构索引中挑选与本机架构匹配的 manifest。
//
// 为什么需要：镜像可能有 amd64 与 arm64 两个版本，直接取第一个可能
// 架构不符导致 "exec format error"。这里按本机架构优先选择，
// 找不到匹配时退回第一个并在上层由内核报错。
func (r *imageResolver) pickPlatformManifest(ctx context.Context, indexRaw []byte,
	repository string) ([]byte, string, error) {

	index, err := oci.ParseIndex(indexRaw)
	if err != nil {
		return nil, "", fmt.Errorf("解析镜像索引失败: %w", err)
	}

	hostArch := hostArchitecture()
	var fallback *oci.Descriptor
	for i := range index.Manifests {
		desc := &index.Manifests[i]
		if desc.Platform != nil && desc.Platform.Architecture == hostArch &&
			(desc.Platform.Os == "linux" || desc.Platform.Os == "") {
			content, err := r.readBlob(ctx, desc.Digest)
			if err != nil {
				return nil, "", err
			}
			return content, resolveTagName(desc, repository), nil
		}
		if fallback == nil && oci.IsManifestMediaType(desc.MediaType) {
			fallback = desc
		}
	}

	if fallback == nil {
		return nil, "", fmt.Errorf("镜像索引中没有可用的 manifest")
	}
	content, err := r.readBlob(ctx, fallback.Digest)
	if err != nil {
		return nil, "", err
	}
	return content, resolveTagName(fallback, repository), nil
}

// resolveTagName 从描述符注解推断标签名，缺省返回 latest。
func resolveTagName(desc *oci.Descriptor, repository string) string {
	if desc.Annotations != nil {
		if tag, ok := desc.Annotations["io.xrepo.tag"]; ok && tag != "" {
			return tag
		}
		if refName, ok := desc.Annotations["org.opencontainers.image.ref.name"]; ok && refName != "" {
			_, tag := splitReference(refName)
			return tag
		}
	}
	return "latest"
}

// OpenLayer 打开镜像层内容。
func (r *imageResolver) OpenLayer(ctx context.Context, digest string) (io.ReadCloser, error) {
	return r.images.OpenBlob(digest)
}

// HasImage 判断镜像是否存在。
func (r *imageResolver) HasImage(ctx context.Context, reference string) bool {
	repository, tag := splitReference(reference)
	if repository == "" {
		return false
	}
	_, _, err := r.images.ResolveDigest(ctx, repository, tag)
	return err == nil
}

// PutBlobFromReader 存储数据块（构建提交层与配置用）。
func (r *imageResolver) PutBlobFromReader(ctx context.Context, reader io.Reader, mediaType string) (string, error) {
	digest, _, err := r.images.PutBlob(ctx, reader, "", mediaType)
	if err != nil {
		return "", err
	}
	return digest, nil
}

// BlobSize 返回数据块体积。
func (r *imageResolver) BlobSize(ctx context.Context, digest string) (int64, error) {
	return r.images.BlobSize(digest)
}

// PutManifestForBuild 构建产物入库（建立仓库与标签）。
func (r *imageResolver) PutManifestForBuild(ctx context.Context, repository, tag string, content []byte) error {
	_, err := r.images.PutManifest(ctx, PutManifestRequest{
		Repository: repository,
		Reference:  tag,
		MediaType:  oci.MediaTypeOCIManifest,
		Content:    content,
		Operator:   "build",
	})
	return err
}

// OpenConfigBlob 打开镜像配置 blob（构建继承基础镜像配置）。
func (r *imageResolver) OpenConfigBlob(ctx context.Context, digest string) (io.ReadCloser, error) {
	return r.images.OpenBlob(digest)
}

// readBlob 读取小文件内容（配置 JSON、子 manifest）。
func (r *imageResolver) readBlob(ctx context.Context, digest string) ([]byte, error) {
	reader, err := r.images.OpenBlob(digest)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()

	content, err := io.ReadAll(io.LimitReader(reader, 8<<20))
	if err != nil {
		return nil, err
	}
	return content, nil
}

// splitReference 把镜像引用拆为仓库与标签。
func splitReference(reference string) (string, string) {
	trimmed := strings.TrimSpace(reference)
	if trimmed == "" {
		return "", ""
	}

	// 去掉摘要后缀。
	if idx := strings.Index(trimmed, "@"); idx >= 0 {
		trimmed = trimmed[:idx]
	}

	// 去掉 registry 前缀（含端口）。
	if idx := strings.Index(trimmed, "/"); idx > 0 {
		first := trimmed[:idx]
		if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
			trimmed = trimmed[idx+1:]
		}
	}

	lastSlash := strings.LastIndex(trimmed, "/")
	lastColon := strings.LastIndex(trimmed, ":")
	if lastColon > lastSlash && lastColon >= 0 {
		return trimmed[:lastColon], trimmed[lastColon+1:]
	}
	return trimmed, "latest"
}

// 确保 JSON 在包内被使用（配置解析复用）。
var _ = json.Unmarshal
