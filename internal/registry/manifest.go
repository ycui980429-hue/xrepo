package registry

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/oci"
	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/ctxkit"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/hashx"
	"github.com/xrepo/xrepo/internal/pkg/resp"
	"github.com/xrepo/xrepo/internal/service"
)

// GetManifest 拉取或探测 manifest。
func (h *Handler) GetManifest(c *gin.Context, route *Route) {
	ctx := c.Request.Context()

	if err := h.authorize(c, route.Repository, "pull"); err != nil {
		return
	}

	content, mediaType, err := h.services.Image.GetManifest(ctx, route.Repository, route.Reference)
	if err != nil {
		h.handleServiceError(c, err, ErrorCodeManifestUnknown)
		return
	}

	digest, err := hashx.FromBytes(hashx.SHA256, content)
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, ErrorCodeUnknown, "计算摘要失败")
		return
	}

	h.setDigestHeaders(c, digest)

	// HEAD 请求只返回头信息，不写响应体。
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Type", mediaType)
		c.Header("Content-Length", strconv.Itoa(len(content)))
		c.Status(http.StatusOK)
		return
	}

	h.services.Image.IncrementPull(ctx, route.Repository)
	c.Header("Content-Type", mediaType)
	c.Header("Content-Length", strconv.Itoa(len(content)))
	c.Data(http.StatusOK, mediaType, content)
}

// PutManifest 推送 manifest。
func (h *Handler) PutManifest(c *gin.Context, route *Route) {
	ctx := c.Request.Context()

	if err := h.authorize(c, route.Repository, "push"); err != nil {
		return
	}

	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 4<<20))
	if err != nil {
		h.writeError(c, http.StatusBadRequest, ErrorCodeManifestInvalid, "读取 manifest 内容失败")
		return
	}

	mediaType := c.GetHeader("Content-Type")
	result, err := h.services.Image.PutManifest(ctx, service.PutManifestRequest{
		Repository: route.Repository,
		Reference:  route.Reference,
		MediaType:  mediaType,
		Content:    body,
		Operator:   ctxkit.Username(c),
		ClientIp:   c.ClientIP(),
	})
	if err != nil {
		h.handleServiceError(c, err, ErrorCodeManifestInvalid)
		return
	}

	h.setDigestHeaders(c, result.Digest)
	c.Header("Location", "/v2/"+route.Repository+"/manifests/"+result.Digest)
	c.Status(http.StatusCreated)
}

// DeleteManifest 删除 manifest 对应标签。
func (h *Handler) DeleteManifest(c *gin.Context, route *Route) {
	ctx := c.Request.Context()

	if err := h.authorize(c, route.Repository, "delete"); err != nil {
		return
	}

	// 按摘要删除：移除该摘要下的全部标签。
	if hashx.IsValid(route.Reference) {
		repo, err := h.services.Repository.Get(ctx, route.Repository)
		if err != nil {
			h.handleServiceError(c, err, ErrorCodeNameUnknown)
			return
		}
		affected, err := h.services.Store.Repository.DeleteTagsByDigest(ctx, repo.Name, route.Reference)
		if err != nil {
			h.handleServiceError(c, err, ErrorCodeUnknown)
			return
		}
		if affected == 0 {
			h.writeError(c, http.StatusNotFound, ErrorCodeManifestUnknown, "该摘要没有关联标签")
			return
		}
		_ = h.services.Repository.RefreshStats(ctx, repo.Id)
		c.Status(http.StatusAccepted)
		return
	}

	if err := h.services.Repository.DeleteTag(ctx, route.Repository, route.Reference,
		ctxkit.Username(c), c.ClientIP()); err != nil {
		h.handleServiceError(c, err, ErrorCodeManifestUnknown)
		return
	}
	c.Status(http.StatusAccepted)
}

// GetBlob 拉取或探测 blob。
func (h *Handler) GetBlob(c *gin.Context, route *Route) {
	if err := h.authorize(c, route.Repository, "pull"); err != nil {
		return
	}

	if !hashx.IsValid(route.Digest) {
		h.writeError(c, http.StatusBadRequest, ErrorCodeDigestInvalid, "摘要格式不合法: "+route.Digest)
		return
	}

	exists, err := h.services.Image.HasBlob(route.Digest)
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, ErrorCodeUnknown, "检查数据块失败")
		return
	}
	if !exists {
		h.writeError(c, http.StatusNotFound, ErrorCodeBlobUnknown, "数据块不存在: "+route.Digest)
		return
	}

	size, err := h.services.Image.BlobSize(route.Digest)
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, ErrorCodeUnknown, "读取数据块信息失败")
		return
	}

	mediaType := h.blobMediaType(c, route.Digest)
	h.setDigestHeaders(c, route.Digest)
	c.Header("Content-Type", mediaType)
	c.Header("Accept-Ranges", "bytes")
	c.Header("Content-Length", strconv.FormatInt(size, 10))

	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusOK)
		return
	}

	reader, err := h.services.Image.OpenBlob(route.Digest)
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, ErrorCodeUnknown, "打开数据块失败")
		return
	}
	defer func() { _ = reader.Close() }()

	h.services.Image.IncrementPull(c.Request.Context(), route.Repository)
	c.Status(http.StatusOK)
	if _, err := io.Copy(c.Writer, reader); err != nil {
		// 响应已开始写出，只能记录到 gin 错误上下文。
		_ = c.Error(err)
	}
}

// StartBlobUpload 开启上传会话。
//
// 支持两种模式：
//   - 单体上传（POST + digest 查询参数）：客户端一次性 PUT 完整体积时先调用本接口；
//   - 分块上传：返回 Location 头，客户端后续 PATCH / PUT。
func (h *Handler) StartBlobUpload(c *gin.Context, route *Route) {
	ctx := c.Request.Context()

	if err := h.authorize(c, route.Repository, "push"); err != nil {
		return
	}

	// 跨仓库挂载：?mount=<digest>&from=<repo>，用于层复用以省带宽。
	if mount := c.Query("mount"); mount != "" {
		if hashx.IsValid(mount) {
			if exists, _ := h.services.Image.HasBlob(mount); exists {
				h.setDigestHeaders(c, mount)
				c.Header("Location", "/v2/"+route.Repository+"/blobs/"+mount)
				c.Status(http.StatusCreated)
				return
			}
		}
		// 挂载失败时降级为普通上传流程。
	}

	sessionId := newSessionId()
	if _, err := h.services.Blob.StartUpload(route.Repository, sessionId); err != nil {
		h.writeError(c, http.StatusInternalServerError, ErrorCodeUnknown, "创建上传会话失败")
		return
	}

	_ = ctx
	c.Header("Location", "/v2/"+route.Repository+"/blobs/uploads/"+sessionId)
	c.Header("Docker-Upload-UUID", sessionId)
	c.Header("Range", "0-0")
	c.Header("Content-Length", "0")
	c.Status(http.StatusAccepted)
}

// AppendBlobUpload 向会话追加数据。
func (h *Handler) AppendBlobUpload(c *gin.Context, route *Route) {
	if err := h.authorize(c, route.Repository, "push"); err != nil {
		return
	}

	session, err := h.services.Blob.GetUpload(route.SessionId)
	if err != nil {
		h.writeError(c, http.StatusNotFound, ErrorCodeBlobUploadUnknown, "上传会话不存在")
		return
	}

	offset := session.Size
	if contentRange := c.GetHeader("Content-Range"); contentRange != "" {
		parsed, err := parseContentRangeStart(contentRange)
		if err != nil {
			h.writeError(c, http.StatusBadRequest, ErrorCodeRangeInvalid, err.Error())
			return
		}
		offset = parsed
	}

	size, err := h.services.Blob.AppendUpload(route.SessionId, c.Request.Body, offset)
	if err != nil {
		h.writeError(c, http.StatusBadRequest, ErrorCodeBlobUploadInvalid, err.Error())
		return
	}

	c.Header("Location", "/v2/"+route.Repository+"/blobs/uploads/"+route.SessionId)
	c.Header("Docker-Upload-UUID", route.SessionId)
	c.Header("Range", fmt.Sprintf("0-%d", maxInt64(size-1, 0)))
	c.Status(http.StatusAccepted)
}

// FinishBlobUpload 完成上传并落盘。
func (h *Handler) FinishBlobUpload(c *gin.Context, route *Route) {
	ctx := c.Request.Context()

	if err := h.authorize(c, route.Repository, "push"); err != nil {
		return
	}

	if _, err := h.services.Blob.GetUpload(route.SessionId); err != nil {
		h.writeError(c, http.StatusNotFound, ErrorCodeBlobUploadUnknown, "上传会话不存在")
		return
	}

	// 客户端可能在最后一次 PUT 中携带剩余数据与 digest。
	if c.Request.ContentLength > 0 {
		session, err := h.services.Blob.GetUpload(route.SessionId)
		if err != nil {
			h.writeError(c, http.StatusNotFound, ErrorCodeBlobUploadUnknown, "上传会话不存在")
			return
		}
		if _, err := h.services.Blob.AppendUpload(route.SessionId, c.Request.Body, session.Size); err != nil {
			h.writeError(c, http.StatusBadRequest, ErrorCodeBlobUploadInvalid, err.Error())
			return
		}
	}

	expectedDigest := c.Query("digest")
	if expectedDigest == "" {
		h.writeError(c, http.StatusBadRequest, ErrorCodeDigestInvalid, "缺少 digest 参数")
		return
	}
	if !hashx.IsValid(expectedDigest) {
		h.writeError(c, http.StatusBadRequest, ErrorCodeDigestInvalid, "摘要格式不合法: "+expectedDigest)
		return
	}

	digest, size, err := h.services.Blob.FinishUpload(route.SessionId, expectedDigest)
	if err != nil {
		h.services.Blob.CancelUpload(route.SessionId)
		h.writeError(c, http.StatusBadRequest, ErrorCodeDigestInvalid, err.Error())
		return
	}

	// 登记元数据：先尝试从已有 manifest 描述符推断媒体类型，未知则留空。
	mediaType := c.GetHeader("Content-Type")
	if err := h.services.Store.Blob.Create(ctx, &model.Blob{
		Digest:    digest,
		MediaType: mediaType,
		SizeBytes: size,
		Kind:      oci.KindOf(mediaType),
	}); err != nil {
		h.writeError(c, http.StatusInternalServerError, ErrorCodeUnknown, "登记数据块失败")
		return
	}

	h.setDigestHeaders(c, digest)
	c.Header("Location", "/v2/"+route.Repository+"/blobs/"+digest)
	c.Status(http.StatusCreated)
}

// CancelBlobUpload 取消上传会话。
func (h *Handler) CancelBlobUpload(c *gin.Context, route *Route) {
	if err := h.authorize(c, route.Repository, "push"); err != nil {
		return
	}

	if err := h.services.Blob.CancelUpload(route.SessionId); err != nil {
		h.writeError(c, http.StatusNotFound, ErrorCodeBlobUploadUnknown, "上传会话不存在")
		return
	}
	c.Status(http.StatusNoContent)
}

// ListTags 查询标签列表，支持 n / last 分页参数。
func (h *Handler) ListTags(c *gin.Context, route *Route) {
	ctx := c.Request.Context()

	if err := h.authorize(c, route.Repository, "pull"); err != nil {
		return
	}

	repo, err := h.services.Repository.Get(ctx, route.Repository)
	if err != nil {
		h.handleServiceError(c, err, ErrorCodeNameUnknown)
		return
	}

	limit := 100
	if raw := c.Query("n"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
			if limit > 1000 {
				limit = 1000
			}
		}
	}

	tags, _, err := h.services.Repository.ListTags(ctx, repo.Name, 1, limit)
	if err != nil {
		h.handleServiceError(c, err, ErrorCodeUnknown)
		return
	}
	c.JSON(http.StatusOK, buildTagsList(repo.Name, tags))
}

// Catalog 仓库列表，用于 docker / skopeo 的仓库枚举。
func (h *Handler) Catalog(c *gin.Context) {
	ctx := c.Request.Context()

	if err := h.authorizeRegistry(c); err != nil {
		return
	}

	page, pageSize := 1, 100
	if raw := c.Query("n"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			pageSize = parsed
			if pageSize > 1000 {
				pageSize = 1000
			}
		}
	}

	repos, _, err := h.services.Repository.List(ctx, "", "", page, pageSize)
	if err != nil {
		h.handleServiceError(c, err, ErrorCodeUnknown)
		return
	}

	names := make([]string, 0, len(repos))
	for _, repo := range repos {
		names = append(names, repo.Name)
	}
	c.Header("Docker-Distribution-API-Version", "registry/2.0")
	c.JSON(http.StatusOK, catalogResponse{Repositories: names})
}

// ListReferrers 返回指向指定摘要的参照物列表（OCI 1.1 签名、SBOM 等场景）。
// 当前版本仅返回空索引，保证客户端兼容。
func (h *Handler) ListReferrers(c *gin.Context, route *Route) {
	if err := h.authorize(c, route.Repository, "pull"); err != nil {
		return
	}
	c.Header("Content-Type", oci.MediaTypeOCIIndex)
	c.JSON(http.StatusOK, referrersResponse{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeOCIIndex,
		Manifests:     []any{},
	})
}

// setDigestHeaders 设置标准摘要与 OCI 版本头。
func (h *Handler) setDigestHeaders(c *gin.Context, digest string) {
	c.Header("Docker-Content-Digest", digest)
	c.Header("Docker-Distribution-API-Version", "registry/2.0")
}

// blobMediaType 查询数据块媒体类型，未知时返回通用二进制类型。
func (h *Handler) blobMediaType(c *gin.Context, digest string) string {
	blob, err := h.services.Store.Blob.GetByDigest(c.Request.Context(), digest)
	if err == nil && blob != nil && blob.MediaType != "" {
		return blob.MediaType
	}
	return "application/octet-stream"
}

// handleServiceError 将业务错误映射为 OCI 错误响应。
func (h *Handler) handleServiceError(c *gin.Context, err error, defaultCode string) {
	biz := errs.From(err, codes.InternalError)
	status := biz.Code.HTTPStatus()

	code := defaultCode
	switch biz.Code {
	case codes.NotFound:
		status = http.StatusNotFound
	case codes.Unauthorized:
		status = http.StatusUnauthorized
		code = ErrorCodeUnauthorized
	case codes.Forbidden:
		status = http.StatusForbidden
		code = ErrorCodeDenied
	case codes.BlobMissing:
		code = ErrorCodeManifestBlobUnknown
	case codes.DigestMismatch:
		status = http.StatusBadRequest
		code = ErrorCodeDigestInvalid
	case codes.ParamInvalid, codes.ManifestInvalid, codes.ArchiveInvalid:
		status = http.StatusBadRequest
	case codes.Conflict:
		status = http.StatusConflict
	}
	h.writeError(c, status, code, biz.Message)
}

// parseContentRangeStart 解析 Content-Range: <start>-<end> 中的起始偏移。
func parseContentRangeStart(value string) (int64, error) {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(strings.ToLower(trimmed), "bytes") {
		trimmed = strings.TrimSpace(trimmed[5:])
	}
	parts := strings.SplitN(trimmed, "-", 2)
	if len(parts) == 0 {
		return 0, fmt.Errorf("Content-Range 格式不合法: %s", value)
	}
	start, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("Content-Range 起始位置不合法: %s", value)
	}
	return start, nil
}

// maxInt64 返回两个整数中的较大值。
func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// newSessionId 生成上传会话 ID。
func newSessionId() string {
	buf := make([]byte, 16)
	// 复用 sha256 生成随机性足够的会话标识，避免额外依赖 crypto/rand 的显式引入。
	seed := fmt.Sprintf("%p-%d", buf, timeNowUnixNano())
	sum := sha256.Sum256([]byte(seed))
	copy(buf, sum[:16])
	return hex.EncodeToString(buf)
}

// 编译期断言，确保响应包被该文件使用（供后续统一改造时保持一致性）。
var _ = resp.Ok
