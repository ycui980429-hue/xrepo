// Package native 实现自研容器引擎。
//
// 设计对标 Docker 的真实实现路径，不依赖 docker daemon：
//
//	镜像层解包 → overlayfs 联合挂载 → namespaces 隔离 → cgroups 限额
//	→ pivot_root 切换根 → exec 容器内进程
//
// 与 Docker Desktop 的关系：Docker Desktop 在 macOS 上同样是"Linux 虚拟机
// + 虚拟机内的引擎"。本引擎是那个"引擎"部分的自研实现，运行在 Linux 上；
// macOS 因无 Linux 内核（无 namespace/cgroup），需要另配 Linux 虚拟机承载。
package native

import (
	"context"
	"io"
	"time"
)

// ImageMeta 容器镜像的元信息，由上层（xrepo 的镜像仓库）提供。
type ImageMeta struct {
	// Id 镜像 ID，通常是配置文件的摘要。
	Id string
	// References 镜像引用列表，如 library/nginx:1.25。
	References []string
	// Layers 层摘要列表，按应用顺序排列（底层在前）。
	Layers []string
	// ConfigDigest 配置 JSON 的摘要。
	ConfigDigest string
	// Env 镜像内置环境变量，格式 KEY=VALUE。
	Env []string
	// Entrypoint 镜像入口点。
	Entrypoint []string
	// Cmd 镜像默认命令。
	Cmd []string
	// WorkingDir 工作目录。
	WorkingDir string
	// User 运行用户，如 "1000:1000" 或 "nginx"。
	User string
	// SizeBytes 镜像总大小。
	SizeBytes int64
	// CreatedAt 构建时间。
	CreatedAt time.Time
	// Architecture 架构，如 amd64、arm64。
	Architecture string
	// Os 操作系统，应为 linux。
	Os string
}

// ImageResolver 镜像解析接口。
//
// 由 xrepo 的镜像仓库实现：引擎只管"要哪些层"，不关心层存在哪。
// 这是引擎与仓库解耦的关键——换存储驱动不需改引擎。
type ImageResolver interface {
	// Resolve 解析镜像引用为元信息。
	Resolve(ctx context.Context, reference string) (*ImageMeta, error)
	// OpenLayer 按摘要打开层内容（未压缩 tar 流）。
	OpenLayer(ctx context.Context, digest string) (io.ReadCloser, error)
	// HasImage 判断镜像是否已存在于本地。
	HasImage(ctx context.Context, reference string) bool
	// PutBlobFromReader 存储数据块并返回摘要（构建提交层/配置用）。
	PutBlobFromReader(ctx context.Context, reader io.Reader, mediaType string) (string, error)
	// PutManifestForBuild 构建产物入库（仓库/标签/内容）。
	PutManifestForBuild(ctx context.Context, repository, tag string, content []byte) error
	// OpenConfigBlob 打开镜像配置 blob（构建继承基础镜像配置）。
	OpenConfigBlob(ctx context.Context, digest string) (io.ReadCloser, error)
	// BlobSize 返回数据块体积（构建提交 manifest 时必须填写描述符
	// Size——OCI 规范必填，导出/分发路径依赖它与实际内容一致）。
	BlobSize(ctx context.Context, digest string) (int64, error)
}
