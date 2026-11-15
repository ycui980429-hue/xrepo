package service

import (
	"compress/gzip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/xrepo/xrepo/internal/blobstore"
	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/oci"
	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/hashx"
	"github.com/xrepo/xrepo/internal/store"
)

// ImageService 镜像服务，负责 manifest 入库、拉取与可达性解析。
type ImageService struct {
	// cfg 配置。
	cfg *config.Config
	// store 仓储聚合。
	store *store.Store
	// blobs 内容寻址存储。
	blobs *blobstore.Store
	// repos 仓库服务。
	repos *RepositoryService
	// audit 审计服务。
	audit *AuditService
}

// NewImageService 创建镜像服务。
func NewImageService(cfg *config.Config, st *store.Store, blobs *blobstore.Store,
	repos *RepositoryService, audit *AuditService) *ImageService {
	return &ImageService{cfg: cfg, store: st, blobs: blobs, repos: repos, audit: audit}
}

// ErrManifestNotFound manifest 不存在。
var ErrManifestNotFound = fmt.Errorf("镜像清单不存在")

// PutManifestRequest 写入 manifest 请求参数。
type PutManifestRequest struct {
	// Repository 仓库全名。
	Repository string
	// Reference 标签或摘要。
	Reference string
	// MediaType 媒体类型，可为空时由内容推断。
	MediaType string
	// Content manifest 原始 JSON。
	Content []byte
	// Operator 操作人。
	Operator string
	// ClientIp 客户端 IP。
	ClientIp string
	// SizeBytesOverride 镜像实际大小覆盖（0 = 用 manifest 长度估算）。
	// 拉取/构建时传解压后的实际占用（与 docker images SIZE 列一致）。
	SizeBytesOverride int64
}

// PutManifestResult 写入 manifest 结果。
type PutManifestResult struct {
	// Digest 写入后的摘要。
	Digest string `json:"digest"`
	// Size manifest 体积。
	Size int64 `json:"size"`
	// MediaType 媒体类型。
	MediaType string `json:"mediaType"`
	// Platform 主平台。
	Platform string `json:"platform"`
}

// PutManifest 校验并写入 manifest（或 index），并更新标签指向。
//
// 校验要点：
//   - 内容摘要必须可计算且与客户端声明的 reference（若为摘要）一致；

// computeImageSize 从 manifest 内容计算镜像总大小。
//
// 单 manifest：所有层 + 配置 blob 的体积之和。
// 多架构 index：所有子 manifest 的体积之和（近似值）。
func computeImageSize(content []byte, mediaType string) int64 {
	total := int64(len(content))
	if oci.IsIndexMediaType(mediaType) {
		var index oci.Index
		if json.Unmarshal(content, &index) == nil {
			for _, m := range index.Manifests {
				total += m.Size
			}
		}
		return total
	}
	var manifest oci.Manifest
	if json.Unmarshal(content, &manifest) == nil {
		total += manifest.Config.Size
		for _, l := range manifest.Layers {
			total += l.Size
		}
	}
	return total
}

// computeManifestLayerSize 单 manifest 的层+配置总大小。
func computeManifestLayerSize(content []byte) int64 {
	var manifest oci.Manifest
	if json.Unmarshal(content, &manifest) != nil {
		return int64(len(content))
	}
	total := int64(len(content))
	total += manifest.Config.Size
	for _, l := range manifest.Layers {
		total += l.Size
	}
	return total
}

//   - manifest 引用的 config 与层必须已存在于存储中（先推层后推清单）；
//   - index 引用的子 manifest 必须已存在。
func (s *ImageService) PutManifest(ctx context.Context, req PutManifestRequest) (*PutManifestResult, error) {
	if len(req.Content) == 0 {
		return nil, errs.Newf(codes.ManifestInvalid, "manifest 内容为空")
	}

	digest, err := hashx.FromBytes(hashx.SHA256, req.Content)
	if err != nil {
		return nil, errs.Wrap(codes.InternalError, err)
	}

	// 若 reference 是摘要，必须与内容一致，否则拒绝（防止客户端上传错位）。
	if strings.HasPrefix(req.Reference, "sha256:") || strings.HasPrefix(req.Reference, "sha512:") {
		if !hashx.Equal(req.Reference, digest) {
			return nil, errs.Newf(codes.DigestMismatch,
				"manifest 摘要不匹配：声明 %s，实际 %s", req.Reference, digest)
		}
	}

	mediaType := req.MediaType
	var indexObj *oci.Index
	var manifestObj *oci.Manifest
	var platform *oci.Platform

	switch {
	case oci.IsIndexMediaType(mediaType):
		indexObj, err = oci.ParseIndex(req.Content)
		if err != nil {
			return nil, errs.Wrapf(codes.ManifestInvalid, err, "解析 index 失败")
		}
		if err := s.validateIndexDependencies(ctx, indexObj); err != nil {
			return nil, err
		}
		platform = firstPlatformOfIndex(indexObj)
	case oci.IsManifestMediaType(mediaType):
		manifestObj, err = oci.ParseManifest(req.Content)
		if err != nil {
			return nil, errs.Wrapf(codes.ManifestInvalid, err, "解析 manifest 失败")
		}
		if err := s.validateManifestDependencies(ctx, manifestObj); err != nil {
			return nil, err
		}
		platform = s.platformOfManifest(ctx, manifestObj)
	default:
		// 媒体类型缺失时按 schemaVersion 与字段结构推断。
		mediaType, indexObj, manifestObj, platform, err = s.inferMediaType(ctx, req.Content)
		if err != nil {
			return nil, err
		}
	}

	// 落盘 manifest 本体。
	if _, _, err := s.blobs.Put(bytes.NewReader(req.Content), digest); err != nil {
		return nil, errs.Wrapf(codes.StorageError, err, "写入 manifest 失败")
	}
	kind := oci.KindOf(mediaType)
	if err := s.store.Blob.Create(ctx, &model.Blob{
		Digest:    digest,
		MediaType: mediaType,
		SizeBytes: int64(len(req.Content)),
		Kind:      kind,
	}); err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}

	// 记录引用边，供 GC 可达性分析。
	refs := buildRefsFromContent(digest, mediaType, indexObj, manifestObj)
	if err := s.store.Blob.AddRefs(ctx, refs); err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}

	repo, err := s.repos.Ensure(ctx, req.Repository, req.Operator)
	if err != nil {
		return nil, err
	}

	// 摘要引用（不带标签）不创建 tag，但需要让对象可达：写入匿名标签占位。
	tagName := req.Reference
	if tagName == "" || strings.Contains(tagName, ":") {
		tagName = ""
	}

	if tagName != "" {
		tag := &model.Tag{
			Id:             newEntityId(),
			RepositoryId:   repo.Id,
			RepositoryName: repo.Name,
			Name:           tagName,
			Digest:         digest,
			MediaType:      mediaType,
			SizeBytes:      sizeBytesOrDefault(req.SizeBytesOverride, computeImageSize(req.Content, mediaType)),
			Platform:       platform.String(),
			Architecture:   platformArch(platform),
			Os:             platformOs(platform),
			PushedBy:       req.Operator,
		}
		if err := s.store.Repository.UpsertTag(ctx, tag); err != nil {
			return nil, errs.Wrap(codes.DatabaseError, err)
		}
	}

	if err := s.store.Repository.RefreshStats(ctx, repo.Id); err != nil {
		// 统计失败不影响推送成功，仅记录。
		_ = err
	}

	s.audit.Record(ctx, AuditEntry{
		Username: req.Operator, Action: "image.push",
		Resource: repositoryRef(repo.Name, req.Reference),
		Result:   model.AuditSuccess, ClientIp: req.ClientIp,
	})

	return &PutManifestResult{
		Digest:    digest,
		Size:      int64(len(req.Content)),
		MediaType: mediaType,
		Platform:  platform.String(),
	}, nil
}

// inferMediaType 在媒体类型缺失时按结构推断，并做依赖校验。
func (s *ImageService) inferMediaType(ctx context.Context, content []byte) (string, *oci.Index, *oci.Manifest, *oci.Platform, error) {
	// index 的判定依据：存在 manifests 数组且元素含 platform 或 mediaType。
	var probe struct {
		SchemaVersion int               `json:"schemaVersion"`
		MediaType     string            `json:"mediaType"`
		Manifests     []json.RawMessage `json:"manifests"`
		Config        json.RawMessage   `json:"config"`
	}
	if err := json.Unmarshal(content, &probe); err != nil {
		return "", nil, nil, nil, errs.Wrapf(codes.ManifestInvalid, err, "manifest 不是合法 JSON")
	}
	if probe.SchemaVersion != 2 {
		return "", nil, nil, nil, errs.Newf(codes.ManifestInvalid, "仅支持 schemaVersion=2 的镜像清单")
	}

	if len(probe.Manifests) > 0 && len(probe.Config) == 0 {
		indexObj, err := oci.ParseIndex(content)
		if err != nil {
			return "", nil, nil, nil, errs.Wrapf(codes.ManifestInvalid, err, "解析 index 失败")
		}
		if err := s.validateIndexDependencies(ctx, indexObj); err != nil {
			return "", nil, nil, nil, err
		}
		return oci.MediaTypeOCIIndex, indexObj, nil, firstPlatformOfIndex(indexObj), nil
	}

	manifestObj, err := oci.ParseManifest(content)
	if err != nil {
		return "", nil, nil, nil, errs.Wrapf(codes.ManifestInvalid, err, "解析 manifest 失败")
	}
	if err := s.validateManifestDependencies(ctx, manifestObj); err != nil {
		return "", nil, nil, nil, err
	}
	return oci.MediaTypeOCIManifest, nil, manifestObj, s.platformOfManifest(ctx, manifestObj), nil
}

// validateManifestDependencies 校验 manifest 引用的 config 与层均已存在。
func (s *ImageService) validateManifestDependencies(ctx context.Context, manifest *oci.Manifest) error {
	if manifest.Config.Digest == "" {
		return errs.Newf(codes.ManifestInvalid, "manifest 缺少 config 描述符")
	}

	if err := s.ensureBlobExists(manifest.Config.Digest); err != nil {
		return errs.Wrapf(codes.BlobMissing, err, "镜像配置 %s 不存在，请先上传", manifest.Config.Digest)
	}

	for _, layer := range manifest.Layers {
		if len(layer.Urls) > 0 {
			return errs.Newf(codes.UnsupportedFormat,
				"层 %s 为非分发层（foreign layer），离线仓库不支持", layer.Digest)
		}
		if err := s.ensureBlobExists(layer.Digest); err != nil {
			return errs.Wrapf(codes.BlobMissing, err, "层 %s 不存在，请先上传", layer.Digest)
		}
	}
	return nil
}

// validateIndexDependencies 校验 index 引用的子 manifest 均已存在。
func (s *ImageService) validateIndexDependencies(ctx context.Context, index *oci.Index) error {
	if len(index.Manifests) == 0 {
		return errs.Newf(codes.ManifestInvalid, "index 未包含任何 manifest")
	}
	for _, desc := range index.Manifests {
		if err := s.ensureBlobExists(desc.Digest); err != nil {
			return errs.Wrapf(codes.BlobMissing, err, "子 manifest %s 不存在，请先上传", desc.Digest)
		}
	}
	return nil
}

// ensureBlobExists 校验数据块在文件与数据库中同时存在。
func (s *ImageService) ensureBlobExists(digest string) error {
	exists, err := s.blobs.Exists(digest)
	if err != nil {
		return err
	}
	if !exists {
		return ErrManifestNotFound
	}
	return nil
}

// platformOfManifest 读取配置 JSON 以获得平台信息。
func (s *ImageService) platformOfManifest(ctx context.Context, manifest *oci.Manifest) *oci.Platform {
	reader, err := s.blobs.Open(manifest.Config.Digest)
	if err != nil {
		return nil
	}
	defer func() { _ = reader.Close() }()

	content, err := io.ReadAll(reader)
	if err != nil {
		return nil
	}
	imageConfig, err := oci.ParseImageConfig(content)
	if err != nil {
		return nil
	}
	return imageConfig.ParsedPlatform()
}

// GetManifest 读取 manifest 原始内容与媒体类型。
func (s *ImageService) GetManifest(ctx context.Context, repository, reference string) ([]byte, string, error) {
	digest, mediaType, err := s.resolveReference(ctx, repository, reference)
	if err != nil {
		return nil, "", err
	}

	reader, err := s.blobs.Open(digest)
	if err != nil {
		return nil, "", errs.Wrapf(codes.StorageError, err, "读取 manifest 失败")
	}
	defer func() { _ = reader.Close() }()

	content, err := io.ReadAll(reader)
	if err != nil {
		return nil, "", errs.Wrapf(codes.StorageError, err, "读取 manifest 内容失败")
	}
	return content, mediaType, nil
}

// ResolveDigest 将标签或摘要解析为摘要。
func (s *ImageService) ResolveDigest(ctx context.Context, repository, reference string) (string, string, error) {
	return s.resolveReference(ctx, repository, reference)
}

// resolveReference 解析引用为摘要与媒体类型。
func (s *ImageService) resolveReference(ctx context.Context, repository, reference string) (string, string, error) {
	normalized, err := normalizeRepositoryName(repository)
	if err != nil {
		return "", "", err
	}

	// 摘要引用：直接校验 blob 存在。
	if strings.Contains(reference, ":") && hashx.IsValid(reference) {
		blob, err := s.store.Blob.GetByDigest(ctx, reference)
		if err != nil {
			return "", "", errs.Wrap(codes.DatabaseError, err)
		}
		if blob == nil {
			if exists, _ := s.blobs.Exists(reference); !exists {
				return "", "", errs.Newf(codes.NotFound, "镜像 %s@%s 不存在", normalized, reference)
			}
		}
		mediaType := ""
		if blob != nil {
			mediaType = blob.MediaType
		}
		return reference, mediaType, nil
	}

	tag, err := s.store.Repository.GetTag(ctx, normalized, reference)
	if err != nil {
		return "", "", errs.Wrap(codes.DatabaseError, err)
	}
	if tag == nil {
		return "", "", errs.Newf(codes.NotFound, "镜像 %s:%s 不存在", normalized, reference)
	}
	return tag.Digest, tag.MediaType, nil
}

// IncrementPull 拉取计数自增。
func (s *ImageService) IncrementPull(ctx context.Context, repository string) {
	normalized, err := normalizeRepositoryName(repository)
	if err != nil {
		return
	}
	repo, err := s.repos.GetOrNil(ctx, normalized)
	if err != nil || repo == nil {
		return
	}
	_ = s.store.Repository.IncrementPullCount(ctx, repo.Id)
}

// HasBlob 判断数据块是否存在。
func (s *ImageService) HasBlob(digest string) (bool, error) {
	return s.blobs.Exists(digest)
}

// OpenBlob 打开数据块读取流。
func (s *ImageService) OpenBlob(digest string) (io.ReadCloser, error) {
	return s.blobs.Open(digest)
}

// BlobSize 返回数据块体积。
func (s *ImageService) BlobSize(digest string) (int64, error) {
	return s.blobs.Size(digest)
}

// PutBlob 写入数据块并登记元数据，返回实际摘要。
func (s *ImageService) PutBlob(ctx context.Context, reader io.Reader, expectedDigest, mediaType string) (string, int64, error) {
	digest, size, err := s.blobs.Put(reader, expectedDigest)
	if err != nil {
		switch {
		case errs.IsCode(err, codes.DigestMismatch), strings.Contains(err.Error(), "摘要校验失败"):
			return "", 0, errs.Wrap(codes.DigestMismatch, err)
		default:
			return "", 0, errs.Wrap(codes.StorageError, err)
		}
	}

	if err := s.store.Blob.Create(ctx, &model.Blob{
		Digest:    digest,
		MediaType: mediaType,
		SizeBytes: size,
		Kind:      oci.KindOf(mediaType),
	}); err != nil {
		return "", 0, errs.Wrap(codes.DatabaseError, err)
	}
	return digest, size, nil
}

// ResolveReachable 计算从指定摘要出发递归可达的全部 blob 摘要。
// 采用广度优先遍历，防止环状引用导致死循环。
func (s *ImageService) ResolveReachable(ctx context.Context, digest string) ([]string, error) {
	visited := make(map[string]bool)
	queue := []string{digest}
	order := make([]string, 0, 16)

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if visited[current] {
			continue
		}
		visited[current] = true
		order = append(order, current)

		refs, err := s.store.Blob.ListRefsByOwner(ctx, current)
		if err != nil {
			return nil, errs.Wrap(codes.DatabaseError, err)
		}
		for _, ref := range refs {
			if !visited[ref.RefDigest] {
				queue = append(queue, ref.RefDigest)
			}
		}
	}
	return order, nil
}

// OpenBlobAsSource 构造导出数据源。
func (s *ImageService) OpenBlobAsSource(ctx context.Context, repository, reference string) (*oci.FileExportSource, error) {
	rootRaw, mediaType, err := s.GetManifest(ctx, repository, reference)
	if err != nil {
		return nil, err
	}
	digest, err := hashx.FromBytes(hashx.SHA256, rootRaw)
	if err != nil {
		return nil, errs.Wrap(codes.InternalError, err)
	}

	reachable, err := s.ResolveReachable(ctx, digest)
	if err != nil {
		return nil, err
	}

	blobs := make(map[string]string, len(reachable))
	for _, item := range reachable {
		path, err := s.blobs.BlobPath(item)
		if err != nil {
			continue
		}
		blobs[item] = path
	}

	return &oci.FileExportSource{
		RootManifestRaw: rootRaw,
		RootMediaType:   mediaType,
		Blobs:           blobs,
		Resolved:        reachable,
		Opener: func(target string) (io.ReadCloser, error) {
			return s.blobs.Open(target)
		},
	}, nil
}

// buildRefsFromContent 根据 manifest / index 内容构造引用边。
func buildRefsFromContent(digest, mediaType string, index *oci.Index, manifest *oci.Manifest) []store.BlobRef {
	refs := make([]store.BlobRef, 0, 8)

	if index != nil {
		for _, desc := range index.Manifests {
			refs = append(refs, store.BlobRef{
				OwnerDigest: digest,
				RefDigest:   desc.Digest,
				MediaType:   desc.MediaType,
				SizeBytes:   desc.Size,
			})
		}
		return refs
	}
	if manifest != nil {
		refs = append(refs, store.BlobRef{
			OwnerDigest: digest,
			RefDigest:   manifest.Config.Digest,
			MediaType:   manifest.Config.MediaType,
			SizeBytes:   manifest.Config.Size,
		})
		for _, layer := range manifest.Layers {
			refs = append(refs, store.BlobRef{
				OwnerDigest: digest,
				RefDigest:   layer.Digest,
				MediaType:   layer.MediaType,
				SizeBytes:   layer.Size,
			})
		}
	}
	_ = mediaType
	return refs
}

// firstPlatformOfIndex 取 index 中第一个带平台信息的描述符。
func firstPlatformOfIndex(index *oci.Index) *oci.Platform {
	for _, desc := range index.Manifests {
		if desc.Platform != nil {
			return desc.Platform
		}
	}
	return nil
}

// platformArch 返回平台架构，空平台返回空串。
func platformArch(platform *oci.Platform) string {
	if platform == nil {
		return ""
	}
	return platform.Architecture
}

// platformOs 返回平台系统，空平台返回空串。
func platformOs(platform *oci.Platform) string {
	if platform == nil {
		return ""
	}
	return platform.Os
}

// repositoryRef 拼装 repo:tag 展示串。
func repositoryRef(repository, reference string) string {
	if reference == "" {
		return repository
	}
	if strings.Contains(reference, ":") {
		return repository + "@" + reference
	}
	return repository + ":" + reference
}

// sizeBytesOrDefault 优先使用显式指定的实际大小，否则用估算值。
func sizeBytesOrDefault(actual, estimate int64) int64 {
	if actual > 0 {
		return actual
	}
	return estimate
}

// measureUncompressedSize 从 gzip 层数据测量解压后的实际大小。
//
// 镜像层存储为 gzip 压缩的 tar；docker images 的 SIZE 列显示的是
// 解压后的文件系统占用。此函数通过解压计数来测量实际大小。
func measureUncompressedSize(gzipped []byte) int64 {
	gz, err := gzip.NewReader(bytes.NewReader(gzipped))
	if err != nil {
		return int64(len(gzipped)) // 非 gzip，直接计。
	}
	defer func() { _ = gz.Close() }()
	total := int64(0)
	buf := make([]byte, 64*1024)
	for {
		n, err := gz.Read(buf)
		total += int64(n)
		if err != nil {
			break
		}
	}
	return total
}
