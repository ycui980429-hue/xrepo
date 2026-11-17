package service

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"

	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/oci"
	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/remote"
)

// RemotePullService 从外部镜像仓库拉取镜像并入库。
//
// 面向信创场景的「外网拉取 → 内网分发」工作流：服务端直接从
// Docker Hub 或任意 OCI 兼容仓库拉取 manifest 与数据块，经内容
// 寻址存储入库，与本地推送共享存储与去重逻辑。
type RemotePullService struct {
	// image 镜像服务（数据块写入与 manifest 入库）。
	image *ImageService
	// audit 审计服务。
	audit *AuditService
}

// NewRemotePullService 构造远程拉取服务。
func NewRemotePullService(image *ImageService, audit *AuditService) *RemotePullService {
	return &RemotePullService{image: image, audit: audit}
}

// RemotePullRequest 远程拉取请求。
type RemotePullRequest struct {
	// Image 镜像引用，如 nginx:1.25、ghcr.io/org/img:v1。
	Image string
	// Platform 目标平台，如 linux/arm64；为空时按服务端架构推断。
	Platform string
	// Username 仓库用户名（匿名拉取可空）。
	Username string
	// Password 仓库密码或访问令牌。
	Password string
	// Mirror Docker Hub 镜像源（内网环境指定；空则用环境变量或直连）。
	Mirror string
	// Operator 操作人（审计用）。
	Operator string
}

// RemotePullResult 远程拉取结果。
type RemotePullResult struct {
	// Repository 入库后的仓库名。
	Repository string
	// Tag 入库后的标签。
	Tag string
	// Digest manifest 摘要。
	Digest string
	// Platform 实际拉取的平台。
	Platform string
	// LayersPulled 新下载的层数。
	LayersPulled int
	// LayersSkipped 已存在而跳过的层数（内容寻址去重）。
	LayersSkipped int
	// TotalBytes 本次下载的字节数。
	TotalBytes int64
	// Source 拉取来源（仓库主机）。
	Source string
}

// progressFunc 拉取进度回调。
type progressFunc func(message string)

// Pull 执行远程拉取。
//
// 流程：解析引用 → 仓库鉴权 → 拉 manifest（多架构则选平台）→
// 逐层下载入库（已存在的层直接跳过）→ manifest 入库建立标签。
//
// 上游错误统一包装为业务错误：NotFound 与 UpstreamUnavailable
// 能在 CLI/桌面端给出可读提示，而不是笼统的服务内部错误。
func (s *RemotePullService) Pull(ctx context.Context, req RemotePullRequest, progress progressFunc) (*RemotePullResult, error) {
	ref, err := remote.ParseRef(req.Image)
	if err != nil {
		return nil, errs.Newf(codes.ParamInvalid, "镜像引用不合法：%v", err)
	}
	report := func(msg string) {
		if progress != nil {
			progress(msg)
		}
	}

	client := remote.NewClient(ref, "", req.Mirror)
	report("连接仓库 " + ref.Host)
	if err := client.Authenticate(ctx, req.Username, req.Password); err != nil {
		return nil, errs.Newf(codes.UpstreamUnavailable, "连接仓库 %s 失败：%v", ref.Host, err)
	}

	// 1. 拉 manifest；多架构 index 先选平台再取子 manifest。
	content, mediaType, digest, err := client.GetManifest(ctx, ref.Tag)
	if err != nil {
		return nil, wrapUpstreamError(err, ref.Host)
	}
	mediaType = normalizeMediaType(mediaType, content)

	var platform string
	if isIndexMediaType(mediaType) {
		osName, arch := targetPlatformOf(req.Platform)
		childDigest, chosen, err := remote.SelectManifest(content, osName, arch)
		if err != nil {
			return nil, errs.Newf(codes.ManifestInvalid, "%v", err)
		}
		platform = chosen.String()
		report("多架构镜像，已选择平台 " + platform)
		content, mediaType, digest, err = client.GetManifest(ctx, childDigest)
		if err != nil {
			return nil, wrapUpstreamError(err, ref.Host)
		}
		mediaType = normalizeMediaType(mediaType, content)
	} else {
		osName, arch := targetPlatformOf(req.Platform)
		platform = osName + "/" + arch
	}

	// 2. 解析单架构 manifest，逐个数据块下载入库。
	var manifest oci.Manifest
	if err := json.Unmarshal(content, &manifest); err != nil {
		return nil, fmt.Errorf("解析 manifest 失败: %w", err)
	}

	blobs := append([]oci.Descriptor{manifest.Config}, manifest.Layers...)
	result := &RemotePullResult{
		Repository: ref.Path,
		Tag:        ref.Tag,
		Digest:     digest,
		Platform:   platform,
		Source:     ref.Host,
	}

	for i, blob := range blobs {
		exists, err := s.image.HasBlob(blob.Digest)
		if err != nil {
			return nil, fmt.Errorf("检查数据块失败: %w", err)
		}
		if exists {
			result.LayersSkipped++
			report(fmt.Sprintf("第 %d/%d 块已存在，跳过（%s）", i+1, len(blobs), shortDigestOf(blob.Digest)))
			continue
		}
		report(fmt.Sprintf("下载第 %d/%d 块：%s", i+1, len(blobs), shortDigestOf(blob.Digest)))
		reader, _, err := client.GetBlob(ctx, blob.Digest)
		if err != nil {
			return nil, wrapUpstreamError(err, ref.Host)
		}
		storedDigest, size, err := s.image.PutBlob(ctx, reader, blob.Digest, blob.MediaType)
		_ = reader.Close()
		if err != nil {
			return nil, fmt.Errorf("存储数据块 %s 失败: %w", shortDigestOf(blob.Digest), err)
		}
		_ = storedDigest
		result.LayersPulled++
		result.TotalBytes += size
		report(fmt.Sprintf("第 %d/%d 块完成（%s）", i+1, len(blobs), humanBytesOf(size)))
	}

	// 3. 测量每层的解压后大小：PutBlob 存的是压缩数据，docker images 的
	//    SIZE 列显示的是解压后的文件系统占用（用户语义：「实际大小」）。
	//
	//    必须在下载完成之后测量——此前放在下载前，blob 尚不存在，
	//    OpenBlob 全部失败导致 actualSize 恒为 0，SIZE 列退化为压缩体积。
	var actualSize int64
	for _, layer := range manifest.Layers {
		size, measureErr := s.measureUncompressedBlob(layer.Digest)
		if measureErr != nil {
			// 测量失败时回退到压缩体积，至少保持单调可用。
			if blobSize, sizeErr := s.image.BlobSize(layer.Digest); sizeErr == nil {
				actualSize += blobSize
			}
			continue
		}
		actualSize += size
	}

	// 4. manifest 入库，建立标签。
	_, err = s.image.PutManifest(ctx, PutManifestRequest{
		Repository:        ref.Path,
		Reference:         ref.Tag,
		MediaType:         mediaType,
		Content:           content,
		Operator:          req.Operator,
		SizeBytesOverride: actualSize,
	})
	if err != nil {
		return nil, fmt.Errorf("镜像入库失败: %w", err)
	}

	s.audit.Record(ctx, AuditEntry{
		Username: req.Operator,
		Action:   "image.remote-pull",
		Resource: ref.Path + ":" + ref.Tag,
		Result:   model.AuditSuccess,
		Detail: fmt.Sprintf("从 %s 拉取（%s），新下载 %d 块，跳过 %d 块",
			ref.Host, platform, result.LayersPulled, result.LayersSkipped),
	})
	return result, nil
}

// wrapUpstreamError 把上游仓库错误转换为业务错误。
//
// NotFound 与其他上游错误（连接失败、鉴权拒绝、HTTP 异常）分开，
// 便于客户端给出准确提示。
func wrapUpstreamError(err error, host string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, remote.ErrNotFound) {
		return errs.Newf(codes.NotFound, "%v", err)
	}
	return errs.Newf(codes.UpstreamUnavailable, "仓库 %s：%v", host, err)
}

// targetPlatformOf 决定目标平台。
//
// 镜像始终是 linux 平台；架构取显式指定值，缺省跟随服务端架构
// （服务端多与容器同机部署，同架构最常见）。
func targetPlatformOf(explicit string) (string, string) {
	if explicit != "" {
		parts := strings.SplitN(strings.TrimSpace(explicit), "/", 2)
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
			return parts[0], parts[1]
		}
		if len(parts) == 1 && parts[0] != "" {
			return "linux", parts[0]
		}
	}
	return "linux", runtime.GOARCH
}

// isIndexMediaType 判断是否多架构 index / manifest list。
func isIndexMediaType(mediaType string) bool {
	return mediaType == oci.MediaTypeOCIIndex || mediaType == oci.MediaTypeDockerManifestList
}

// normalizeMediaType 媒体类型规范化。
//
// 部分仓库 Content-Type 返回简写或缺省，按内容特征补齐，
// 入库后的 inferMediaType 也能兜底，这里先给规范值。
func normalizeMediaType(mediaType string, content []byte) string {
	mediaType = strings.TrimSpace(strings.Split(mediaType, ";")[0])
	if mediaType == "" || mediaType == "application/octet-stream" {
		var probe struct {
			Manifests any `json:"manifests"`
		}
		if json.Unmarshal(content, &probe) == nil && probe.Manifests != nil {
			return oci.MediaTypeOCIIndex
		}
		return oci.MediaTypeOCIManifest
	}
	return mediaType
}

// shortDigestOf 摘要展示截短（sha256:abc…）。
func shortDigestOf(digest string) string {
	if len(digest) > 19 {
		return digest[:19] + "…"
	}
	return digest
}

// humanBytesOf 字节数人性化展示。
func humanBytesOf(size int64) string {
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	value := float64(size)
	units := []string{"KB", "MB", "GB"}
	for _, name := range units {
		value /= unit
		if value < unit {
			return fmt.Sprintf("%.1f %s", value, name)
		}
	}
	return fmt.Sprintf("%.1f TB", value/1024)
}

// measureUncompressedBlob 测量单个层 blob 解压后的字节数。
//
// 层通常是 gzip（tar+gzip），解压后即容器内实际占用的文件系统体积；
// 非 gzip 层（未压缩 tar）按存储体积计。config blob 不走此路径。
func (s *RemotePullService) measureUncompressedBlob(digest string) (int64, error) {
	reader, err := s.image.OpenBlob(digest)
	if err != nil {
		return 0, fmt.Errorf("打开数据块 %s 失败: %w", shortDigestOf(digest), err)
	}
	defer func() { _ = reader.Close() }()

	gz, gzErr := gzip.NewReader(reader)
	if gzErr != nil {
		// 非 gzip：按压缩（即实际）体积计。
		return s.image.BlobSize(digest)
	}
	defer func() { _ = gz.Close() }()

	var total int64
	buf := make([]byte, 64*1024)
	for {
		n, readErr := gz.Read(buf)
		total += int64(n)
		if readErr != nil {
			if readErr == io.EOF {
				return total, nil
			}
			return total, readErr
		}
	}
}
