package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/oci"
	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/remote"
)

// RemotePushService 把本仓库的镜像推送到外部 Registry。
//
// 与 RemotePullService 对称：pull 负责「外网 → 内网」，push 负责
// 「内网 → 外网/私有仓库」，覆盖信创环境镜像分发的两个方向。
type RemotePushService struct {
	// image 镜像服务（manifest 与数据块读取）。
	image *ImageService
	// audit 审计服务。
	audit *AuditService
}

// NewRemotePushService 构造远程推送服务。
func NewRemotePushService(image *ImageService, audit *AuditService) *RemotePushService {
	return &RemotePushService{image: image, audit: audit}
}

// RemotePushRequest 远程推送请求。
type RemotePushRequest struct {
	// Image 本仓库镜像引用，如 library/nginx:alpine。
	Image string
	// Remote 外部目标，如 ghcr.io/org/img:v1。
	Remote string
	// Username 外部仓库用户名。
	Username string
	// Password 外部仓库密码或令牌。
	Password string
	// Operator 操作人。
	Operator string
}

// RemotePushResult 远程推送结果。
type RemotePushResult struct {
	// Repository 目标仓库路径。
	Repository string
	// Tag 目标标签。
	Tag string
	// Digest manifest 摘要。
	Digest string
	// LayersPushed 实际上传的层数。
	LayersPushed int
	// LayersSkipped 上游已存在而跳过的层数。
	LayersSkipped int
	// Destination 目标主机。
	Destination string
}

// Push 执行远程推送。
func (s *RemotePushService) Push(ctx context.Context, req RemotePushRequest) (*RemotePushResult, error) {
	// 源镜像必须存在于本仓库。
	content, mediaType, err := s.image.GetManifest(ctx,
		repositoryOfImage(req.Image), tagOfImage(req.Image))
	digest := ""
	if err != nil {
		return nil, errs.Wrapf(codes.NotFound, err, "本仓库不存在镜像 %s", req.Image)
	}
	mediaType = strings.TrimSpace(strings.Split(mediaType, ";")[0])

	var manifest oci.Manifest
	if err := json.Unmarshal(content, &manifest); err != nil {
		return nil, errs.Newf(codes.ManifestInvalid, "解析 manifest 失败: %v", err)
	}

	ref, err := remote.ParseRef(req.Remote)
	if err != nil {
		return nil, errs.Newf(codes.ParamInvalid, "目标引用不合法：%v", err)
	}
	client := remote.NewClient(ref, "", "")
	if err := client.AuthenticatePush(ctx, req.Username, req.Password); err != nil {
		return nil, errs.Newf(codes.UpstreamUnavailable, "连接目标仓库 %s 失败：%v", ref.Host, err)
	}

	result := &RemotePushResult{Repository: ref.Path, Tag: ref.Tag, Digest: digest, Destination: ref.Host}

	// 逐块上传（config + layers）。
	blobs := append([]oci.Descriptor{manifest.Config}, manifest.Layers...)
	for _, blob := range blobs {
		exists, err := s.image.HasBlob(blob.Digest)
		if err != nil {
			return nil, errs.Wrap(codes.StorageError, err)
		}
		if !exists {
			return nil, errs.Newf(codes.BlobMissing, "数据块 %s 缺失，镜像不完整", shortDigestOf(blob.Digest))
		}
		reader, err := s.image.OpenBlob(blob.Digest)
		if err != nil {
			return nil, errs.Wrap(codes.StorageError, err)
		}
		contentBytes, readErr := io.ReadAll(reader)
		_ = reader.Close()
		if readErr != nil {
			return nil, errs.Wrap(codes.StorageError, readErr)
		}
		skipped, err := client.PushBlob(ctx, blob.Digest, contentBytes)
		if err != nil {
			return nil, errs.Newf(codes.UpstreamUnavailable, "上传数据块失败：%v", err)
		}
		if skipped {
			result.LayersSkipped++
		} else {
			result.LayersPushed++
		}
	}

	if err := client.PushManifest(ctx, ref.Tag, content, mediaType); err != nil {
		return nil, errs.Newf(codes.UpstreamUnavailable, "%v", err)
	}

	s.audit.Record(ctx, AuditEntry{
		Username: req.Operator, Action: "image.remote-push", Resource: ref.Path + ":" + ref.Tag,
		Result:   model.AuditSuccess,
		Detail: fmt.Sprintf("推送到 %s（%d 块）", ref.Host, result.LayersPushed),
	})
	return result, nil
}
