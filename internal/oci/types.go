// Package oci 实现容器镜像格式的解析与导出。
//
// 支持三种归档格式：
//   - docker-archive：`docker save` 产物（manifest.json + repositories + 各层 tar）；
//   - oci-layout：OCI Image Layout 规范产物（oci-layout + index.json + blobs/）；
//   - xrepo-archive：本项目导出格式，本质是带元数据的 OCI Layout，便于回灌与跨平台迁移。
//
// 解析结果统一抽象为 Archive，屏蔽上游格式差异，供服务层直接入库。
package oci

import (
	"encoding/json"
	"time"
)

// 媒体类型常量，与 OCI Image Spec / Docker Schema2 保持一致。
const (
	// MediaTypeDockerManifest Docker Schema2 manifest。
	MediaTypeDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
	// MediaTypeDockerManifestList Docker Schema2 manifest list（多架构）。
	MediaTypeDockerManifestList = "application/vnd.docker.distribution.manifest.list.v2+json"
	// MediaTypeDockerConfig Docker 镜像配置 JSON。
	MediaTypeDockerConfig = "application/vnd.docker.container.image.v1+json"
	// MediaTypeDockerLayer Docker 未压缩层。
	MediaTypeDockerLayer = "application/vnd.docker.image.rootfs.diff.tar"
	// MediaTypeDockerLayerGzip Docker gzip 压缩层。
	MediaTypeDockerLayerGzip = "application/vnd.docker.image.rootfs.diff.tar.gzip"
	// MediaTypeDockerForeignLayer 外部层引用，导入时不可达。
	MediaTypeDockerForeignLayer = "application/vnd.docker.image.rootfs.foreign.diff.tar.gzip"

	// MediaTypeOCIManifest OCI 单架构 manifest。
	MediaTypeOCIManifest = "application/vnd.oci.image.manifest.v1+json"
	// MediaTypeOCIIndex OCI 多架构索引。
	MediaTypeOCIIndex = "application/vnd.oci.image.index.v1+json"
	// MediaTypeOCIConfig OCI 镜像配置 JSON。
	MediaTypeOCIConfig = "application/vnd.oci.image.config.v1+json"
	// MediaTypeOCILayer OCI 未压缩层。
	MediaTypeOCILayer = "application/vnd.oci.image.layer.v1.tar"
	// MediaTypeOCILayerGzip OCI gzip 压缩层。
	MediaTypeOCILayerGzip = "application/vnd.oci.image.layer.v1.tar+gzip"
	// MediaTypeOCILayerZstd OCI zstd 压缩层。
	MediaTypeOCILayerZstd = "application/vnd.oci.image.layer.v1.tar+zstd"
	// MediaTypeOCINondistributable 非分发层，需从上游获取。
	MediaTypeOCINondistributable = "application/vnd.oci.image.layer.nondistributable.v1.tar+gzip"

	// MediaTypeArtifactManifest OCI 1.1 制品 manifest。
	MediaTypeArtifactManifest = "application/vnd.oci.artifact.manifest.v1+json"
)

// Descriptor OCI 内容描述符。
type Descriptor struct {
	// MediaType 媒体类型。
	MediaType string `json:"mediaType"`
	// Digest 内容摘要，格式 算法:十六进制。
	Digest string `json:"digest"`
	// Size 内容字节数。
	Size int64 `json:"size"`
	// Urls 外部获取地址，非分发层场景使用。
	Urls []string `json:"urls,omitempty"`
	// Annotations 附加注解。
	Annotations map[string]string `json:"annotations,omitempty"`
	// Platform 平台信息，仅 index 中的 manifest 描述符携带。
	Platform *Platform `json:"platform,omitempty"`
	// ArtifactType 制品类型，OCI 1.1 引入。
	ArtifactType string `json:"artifactType,omitempty"`
}

// Platform 平台信息。
type Platform struct {
	// Architecture CPU 架构，如 amd64、arm64、loong64。
	Architecture string `json:"architecture"`
	// Os 操作系统，如 linux。
	Os string `json:"os"`
	// Variant 架构变体，如 arm 的 v7、v8。
	Variant string `json:"variant,omitempty"`
	// OsVersion 系统版本，Windows 镜像使用。
	OsVersion string `json:"os.version,omitempty"`
	// OsFeatures 系统特性。
	OsFeatures []string `json:"os.features,omitempty"`
}

// String 返回 linux/amd64 形式的平台标识。
func (p *Platform) String() string {
	if p == nil {
		return ""
	}
	out := p.Os + "/" + p.Architecture
	if p.Variant != "" {
		out += "/" + p.Variant
	}
	return out
}

// Manifest OCI / Docker Schema2 manifest。
type Manifest struct {
	// SchemaVersion 规范版本，固定为 2。
	SchemaVersion int `json:"schemaVersion"`
	// MediaType 媒体类型。
	MediaType string `json:"mediaType,omitempty"`
	// ArtifactType 制品类型，OCI 1.1。
	ArtifactType string `json:"artifactType,omitempty"`
	// Config 镜像配置描述符。
	Config Descriptor `json:"config"`
	// Layers 层描述符列表，按顺序应用。
	Layers []Descriptor `json:"layers"`
	// Annotations 附加注解。
	Annotations map[string]string `json:"annotations,omitempty"`
	// Subject 关联主体，OCI 1.1 引用场景。
	Subject *Descriptor `json:"subject,omitempty"`
}

// Index OCI 索引 / Docker manifest list。
type Index struct {
	// SchemaVersion 规范版本，固定为 2。
	SchemaVersion int `json:"schemaVersion"`
	// MediaType 媒体类型。
	MediaType string `json:"mediaType,omitempty"`
	// Manifests 子 manifest 描述符列表。
	Manifests []Descriptor `json:"manifests"`
	// Annotations 附加注解。
	Annotations map[string]string `json:"annotations,omitempty"`
	// Subject 关联主体。
	Subject *Descriptor `json:"subject,omitempty"`
}

// ImageConfig 镜像配置 JSON 的常用字段子集。
type ImageConfig struct {
	// Architecture CPU 架构。
	Architecture string `json:"architecture"`
	// Os 操作系统。
	Os string `json:"os"`
	// Variant 架构变体。
	Variant string `json:"variant,omitempty"`
	// Created 构建时间。
	Created string `json:"created,omitempty"`
	// Author 构建者。
	Author string `json:"author,omitempty"`
	// Config 运行时配置。
	Config ContainerConfig `json:"config,omitempty"`
	// RootFs 根文件系统层摘要列表。
	RootFs RootFs `json:"rootfs,omitempty"`
}

// ContainerConfig 运行时配置子集。
type ContainerConfig struct {
	// Cmd 默认启动命令。
	Cmd []string `json:"Cmd,omitempty"`
	// Entrypoint 入口命令。
	Entrypoint []string `json:"Entrypoint,omitempty"`
	// Env 环境变量。
	Env []string `json:"Env,omitempty"`
	// WorkingDir 工作目录。
	WorkingDir string `json:"WorkingDir,omitempty"`
	// Labels 镜像标签元数据。
	Labels map[string]string `json:"Labels,omitempty"`
	// ExposedPorts 暴露端口。
	ExposedPorts map[string]struct{} `json:"ExposedPorts,omitempty"`
	// User 运行用户。
	User string `json:"User,omitempty"`
	// StopSignal 停止信号。
	StopSignal string `json:"StopSignal,omitempty"`
}

// RootFs 根文件系统信息。
type RootFs struct {
	// Type 层类型，固定 layers。
	Type string `json:"type"`
	// DiffIds 未压缩层摘要列表，与 manifest 层顺序一致。
	DiffIds []string `json:"diff_ids"`
}

// ParsedPlatform 从镜像配置中解析出的平台信息。
func (c *ImageConfig) ParsedPlatform() *Platform {
	if c == nil {
		return nil
	}
	return &Platform{Architecture: c.Architecture, Os: c.Os, Variant: c.Variant}
}

// CreatedAt 解析构建时间，无法解析时返回零值。
func (c *ImageConfig) CreatedAt() time.Time {
	if c == nil || c.Created == "" {
		return time.Time{}
	}
	layouts := []string{time.RFC3339Nano, time.RFC3339}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, c.Created); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}

// IsManifestMediaType 判断媒体类型是否为单架构 manifest。
func IsManifestMediaType(mediaType string) bool {
	switch mediaType {
	case MediaTypeOCIManifest, MediaTypeDockerManifest, MediaTypeArtifactManifest:
		return true
	default:
		return false
	}
}

// IsIndexMediaType 判断媒体类型是否为多架构索引。
func IsIndexMediaType(mediaType string) bool {
	switch mediaType {
	case MediaTypeOCIIndex, MediaTypeDockerManifestList:
		return true
	default:
		return false
	}
}

// IsLayerMediaType 判断媒体类型是否为镜像层。
func IsLayerMediaType(mediaType string) bool {
	switch mediaType {
	case MediaTypeOCILayer, MediaTypeOCILayerGzip, MediaTypeOCILayerZstd,
		MediaTypeOCINondistributable, MediaTypeDockerLayer, MediaTypeDockerLayerGzip,
		MediaTypeDockerForeignLayer:
		return true
	default:
		return false
	}
}

// IsConfigMediaType 判断媒体类型是否为镜像配置。
func IsConfigMediaType(mediaType string) bool {
	switch mediaType {
	case MediaTypeOCIConfig, MediaTypeDockerConfig:
		return true
	default:
		return false
	}
}

// KindOf 推断数据块类别，用于入库统计与 GC 策略。
func KindOf(mediaType string) string {
	switch {
	case IsIndexMediaType(mediaType):
		return "index"
	case IsManifestMediaType(mediaType):
		return "manifest"
	case IsConfigMediaType(mediaType):
		return "imageConfig"
	case IsLayerMediaType(mediaType):
		return "imageLayer"
	default:
		return "manifest"
	}
}

// DetectArchiveFormat 通过元信息猜测归档类型。
func DetectArchiveFormat(hasManifestJson, hasOciLayout, hasIndexJson bool) ArchiveFormat {
	switch {
	case hasOciLayout && hasIndexJson:
		return FormatOCILayout
	case hasManifestJson:
		return FormatDockerArchive
	default:
		return FormatUnknown
	}
}

// ArchiveFormat 归档格式枚举。
type ArchiveFormat string

const (
	// FormatUnknown 无法识别的格式。
	FormatUnknown ArchiveFormat = "unknown"
	// FormatDockerArchive docker save 产物。
	FormatDockerArchive ArchiveFormat = "docker-archive"
	// FormatOCILayout OCI Image Layout 产物。
	FormatOCILayout ArchiveFormat = "oci-layout"
	// FormatXrepoArchive 本项目导出格式。
	FormatXrepoArchive ArchiveFormat = "xrepo-archive"
)

// String 返回格式字符串。
func (f ArchiveFormat) String() string {
	return string(f)
}

// ParseManifest 解析 manifest JSON。
func ParseManifest(data []byte) (*Manifest, error) {
	manifest := &Manifest{}
	if err := json.Unmarshal(data, manifest); err != nil {
		return nil, err
	}
	return manifest, nil
}

// ParseIndex 解析 index JSON。
func ParseIndex(data []byte) (*Index, error) {
	index := &Index{}
	if err := json.Unmarshal(data, index); err != nil {
		return nil, err
	}
	return index, nil
}

// ParseImageConfig 解析镜像配置 JSON。
func ParseImageConfig(data []byte) (*ImageConfig, error) {
	config := &ImageConfig{}
	if err := json.Unmarshal(data, config); err != nil {
		return nil, err
	}
	return config, nil
}
