package registry

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/model"
)

// OCI 错误码常量，遵循 OCI Distribution Spec 定义。
const (
	// ErrorCodeBlobUnknown 请求的 blob 不存在。
	ErrorCodeBlobUnknown = "BLOB_UNKNOWN"
	// ErrorCodeBlobUploadInvalid 上传会话无效。
	ErrorCodeBlobUploadInvalid = "BLOB_UPLOAD_INVALID"
	// ErrorCodeBlobUploadUnknown 上传会话不存在。
	ErrorCodeBlobUploadUnknown = "BLOB_UPLOAD_UNKNOWN"
	// ErrorCodeDigestInvalid 摘要格式或内容不合法。
	ErrorCodeDigestInvalid = "DIGEST_INVALID"
	// ErrorCodeManifestBlobUnknown manifest 引用的 blob 不存在。
	ErrorCodeManifestBlobUnknown = "MANIFEST_BLOB_UNKNOWN"
	// ErrorCodeManifestInvalid manifest 格式不合法。
	ErrorCodeManifestInvalid = "MANIFEST_INVALID"
	// ErrorCodeManifestUnknown manifest 不存在。
	ErrorCodeManifestUnknown = "MANIFEST_UNKNOWN"
	// ErrorCodeNameInvalid 仓库名不合法。
	ErrorCodeNameInvalid = "NAME_INVALID"
	// ErrorCodeNameUnknown 仓库不存在。
	ErrorCodeNameUnknown = "NAME_UNKNOWN"
	// ErrorCodeSizeInvalid 内容体积不匹配。
	ErrorCodeSizeInvalid = "SIZE_INVALID"
	// ErrorCodeUnauthorized 未认证。
	ErrorCodeUnauthorized = "UNAUTHORIZED"
	// ErrorCodeDenied 无权限。
	ErrorCodeDenied = "DENIED"
	// ErrorCodeUnsupported 不支持的接口。
	ErrorCodeUnsupported = "UNSUPPORTED"
	// ErrorCodeRangeInvalid Range 请求不合法。
	ErrorCodeRangeInvalid = "RANGE_INVALID"
	// ErrorCodeUnknown 未知错误。
	ErrorCodeUnknown = "UNKNOWN"
)

// ErrorItem OCI 错误条目。
type ErrorItem struct {
	// Code 错误码。
	Code string `json:"code"`
	// Message 错误描述。
	Message string `json:"message"`
	// Detail 附加明细。
	Detail any `json:"detail,omitempty"`
}

// ErrorBody OCI 错误响应体。
type ErrorBody struct {
	// Errors 错误列表。
	Errors []ErrorItem `json:"errors"`
}

// writeError 输出符合 OCI 规范的错误响应。
// Registry 接口不使用统一返回格式，以保持与生态客户端兼容。
func (h *Handler) writeError(c *gin.Context, status int, code, message string) {
	c.Header("Content-Type", "application/json; charset=utf-8")
	c.Header("Docker-Distribution-API-Version", "registry/2.0")
	c.JSON(status, ErrorBody{Errors: []ErrorItem{{Code: code, Message: message}}})
	c.Abort()
}

// writeErrorDetail 输出带明细的 OCI 错误响应。
func (h *Handler) writeErrorDetail(c *gin.Context, status int, code, message string, detail any) {
	c.Header("Content-Type", "application/json; charset=utf-8")
	c.Header("Docker-Distribution-API-Version", "registry/2.0")
	c.JSON(status, ErrorBody{Errors: []ErrorItem{{Code: code, Message: message, Detail: detail}}})
	c.Abort()
}

// mapErrorToOciCode 将业务错误转换为 OCI 错误码。
func mapErrorToOciCode(message string) (int, string) {
	lower := strings.ToLower(message)
	switch {
	case strings.Contains(lower, "不存在") || strings.Contains(lower, "not found"):
		return http.StatusNotFound, ErrorCodeManifestUnknown
	case strings.Contains(lower, "不合法") || strings.Contains(lower, "invalid"):
		return http.StatusBadRequest, ErrorCodeManifestInvalid
	case strings.Contains(lower, "无权限") || strings.Contains(lower, "forbidden"):
		return http.StatusForbidden, ErrorCodeDenied
	case strings.Contains(lower, "未登录") || strings.Contains(lower, "unauthorized"):
		return http.StatusUnauthorized, ErrorCodeUnauthorized
	default:
		return http.StatusInternalServerError, ErrorCodeUnknown
	}
}

// tagsListResponse 标签列表响应。
type tagsListResponse struct {
	// Name 仓库名。
	Name string `json:"name"`
	// Tags 标签列表。
	Tags []string `json:"tags"`
}

// catalogResponse 仓库列表响应。
type catalogResponse struct {
	// Repositories 仓库名列表。
	Repositories []string `json:"repositories"`
}

// referrersResponse 参照物索引响应，结构与 OCI index 一致。
type referrersResponse struct {
	// SchemaVersion 规范版本。
	SchemaVersion int `json:"schemaVersion"`
	// MediaType 媒体类型。
	MediaType string `json:"mediaType"`
	// Manifests 参照物描述符列表。
	Manifests []any `json:"manifests"`
}

// buildTagsList 由标签实体构造响应。
func buildTagsList(repository string, tags []*model.Tag) *tagsListResponse {
	names := make([]string, 0, len(tags))
	for _, tag := range tags {
		names = append(names, tag.Name)
	}
	return &tagsListResponse{Name: repository, Tags: names}
}
