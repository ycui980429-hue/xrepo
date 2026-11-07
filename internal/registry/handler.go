// Package registry 实现 OCI Distribution Spec（Registry V2）协议端点。
//
// 该包刻意不套用 resp.Body 统一返回格式，原因：
//   - Registry V2 是行业标准协议，客户端（docker / podman / skopeo / containerd）
//     依赖原生响应体与状态码；
//   - 错误响应遵循 OCI 错误规范：{"errors":[{"code":"...","message":"...","detail":...}]}。
//
// 支持的端点：
//
//	GET    /v2/                                    版本探测
//	GET    /v2/_catalog                            仓库列表
//	GET    /v2/<name>/tags/list                    标签列表
//	HEAD   /v2/<name>/manifests/<ref>              探测 manifest
//	GET    /v2/<name>/manifests/<ref>              拉取 manifest
//	PUT    /v2/<name>/manifests/<ref>              推送 manifest
//	DELETE /v2/<name>/manifests/<ref>              删除 manifest
//	HEAD   /v2/<name>/blobs/<digest>               探测 blob
//	GET    /v2/<name>/blobs/<digest>               拉取 blob
//	POST   /v2/<name>/blobs/uploads/               开启分块上传
//	PATCH  /v2/<name>/blobs/uploads/<session>      追加分块
//	PUT    /v2/<name>/blobs/uploads/<session>      完成上传
//	DELETE /v2/<name>/blobs/uploads/<session>      取消上传
//	GET    /v2/<name>/referrers/<digest>           参照物列表（OCI 1.1）
package registry

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/service"
)

// Handler Registry V2 协议处理器。
type Handler struct {
	// services 服务容器。
	services *service.Container
}

// NewHandler 创建协议处理器。
func NewHandler(services *service.Container) *Handler {
	return &Handler{services: services}
}

// Register 注册 Registry V2 路由。
//
// 说明：路径中的 <name> 可能包含斜杠（如 library/nginx），
// 因此使用通配路径参数捕获剩余部分，再在解析阶段拆分出操作段。
func (h *Handler) Register(group *gin.RouterGroup) {
	// gin 不允许在同一路径节点同时注册固定段与通配段。
	// 因此 /v2/、/v2/_catalog、/v2/auth/token 以及各镜像端点
	// 全部由同一个通配路由分派，避免路由树冲突。
	group.Any("/v2/*path", h.Dispatch)
}

// VersionCheck 版本探测，用于客户端判断是否需要认证。
func (h *Handler) VersionCheck(c *gin.Context) {
	c.Header("Docker-Distribution-API-Version", "registry/2.0")
	c.Status(http.StatusOK)
}

// Dispatch 按路径结构分派到具体处理器。
func (h *Handler) Dispatch(c *gin.Context) {
	rawPath := strings.TrimPrefix(c.Param("path"), "/")
	rawPath = strings.TrimSuffix(rawPath, "/")

	// 空路径即版本探测（GET/HEAD /v2/），客户端用它判断是否需要认证。
	if rawPath == "" {
		h.VersionCheck(c)
		return
	}

	// 仓库枚举与令牌端点使用固定路径，优先匹配。
	switch rawPath {
	case "_catalog":
		h.Catalog(c)
		return
	case "auth/token":
		h.TokenEndpoint(c)
		return
	}

	route, err := parseRoute(rawPath)
	if err != nil {
		h.writeError(c, http.StatusBadRequest, ErrorCodeNameInvalid, err.Error())
		return
	}

	// 上传会话按 HTTP 方法区分动作。
	if route.Action == actionBlobUploadPatch {
		switch c.Request.Method {
		case http.MethodPatch:
			route.Action = actionBlobUploadPatch
		case http.MethodPut:
			route.Action = actionBlobUploadFinish
		case http.MethodDelete:
			route.Action = actionBlobUploadCancel
		default:
			h.writeError(c, http.StatusMethodNotAllowed, ErrorCodeUnsupported,
				"上传会话仅支持 PATCH / PUT / DELETE")
			return
		}
	}

	switch route.Action {
	case actionManifestGet:
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead:
			h.GetManifest(c, route)
		case http.MethodPut:
			h.PutManifest(c, route)
		case http.MethodDelete:
			h.DeleteManifest(c, route)
		default:
			h.writeError(c, http.StatusMethodNotAllowed, ErrorCodeUnsupported,
				"manifest 仅支持 GET / HEAD / PUT / DELETE")
		}
	case actionManifestPut:
		h.PutManifest(c, route)
	case actionManifestDelete:
		h.DeleteManifest(c, route)
	case actionBlobGet:
		h.GetBlob(c, route)
	case actionBlobUploadStart:
		h.StartBlobUpload(c, route)
	case actionBlobUploadPatch:
		h.AppendBlobUpload(c, route)
	case actionBlobUploadFinish:
		h.FinishBlobUpload(c, route)
	case actionBlobUploadCancel:
		h.CancelBlobUpload(c, route)
	case actionTagsList:
		h.ListTags(c, route)
	case actionReferrers:
		h.ListReferrers(c, route)
	default:
		h.writeError(c, http.StatusNotFound, ErrorCodeUnsupported, "不支持的接口: "+string(route.Action))
	}
}

// routeAction 路由动作枚举。
type routeAction string

const (
	// actionManifestGet 拉取或探测 manifest。
	actionManifestGet routeAction = "manifest.get"
	// actionManifestPut 推送 manifest。
	actionManifestPut routeAction = "manifest.put"
	// actionManifestDelete 删除 manifest。
	actionManifestDelete routeAction = "manifest.delete"
	// actionBlobGet 拉取或探测 blob。
	actionBlobGet routeAction = "blob.get"
	// actionBlobUploadStart 开启上传会话。
	actionBlobUploadStart routeAction = "blob.upload.start"
	// actionBlobUploadPatch 追加分块。
	actionBlobUploadPatch routeAction = "blob.upload.patch"
	// actionBlobUploadFinish 完成上传。
	actionBlobUploadFinish routeAction = "blob.upload.finish"
	// actionBlobUploadCancel 取消上传。
	actionBlobUploadCancel routeAction = "blob.upload.cancel"
	// actionTagsList 标签列表。
	actionTagsList routeAction = "tags.list"
	// actionReferrers 参照物列表。
	actionReferrers routeAction = "referrers.list"
)

// Route 解析后的 Registry 路由信息。
type Route struct {
	// Repository 仓库全名。
	Repository string
	// Reference 标签或摘要。
	Reference string
	// Digest blob 摘要。
	Digest string
	// SessionId 上传会话 ID。
	SessionId string
	// Action 动作类型。
	Action routeAction
}

// parseRoute 解析 Registry 路径。
//
// 路径形态：
//
//	<name>/manifests/<reference>
//	<name>/blobs/<digest>
//	<name>/blobs/uploads/
//	<name>/blobs/uploads/<sessionId>
//	<name>/tags/list
//	<name>/referrers/<digest>
func parseRoute(rawPath string) (*Route, error) {
	// 上传会话路径在去掉尾部斜杠后可能有两种形态：
	//   <name>/blobs/uploads            开启上传
	//   <name>/blobs/uploads/<session>  继续/结束上传
	// 需要先单独处理，避免被 "/blobs/" 抢先匹配成 blob 摘要。
	if idx := strings.Index(rawPath, "/blobs/uploads"); idx > 0 {
		repository := rawPath[:idx]
		remainder := strings.TrimPrefix(rawPath[idx+len("/blobs/uploads"):], "/")
		route := &Route{Repository: repository}
		if remainder == "" {
			route.Action = actionBlobUploadStart
		} else {
			route.SessionId = remainder
			// 继续上传（PATCH）与结束上传（PUT）共用同一路径，由 HTTP 方法区分。
			route.Action = actionBlobUploadPatch
		}
		return route, nil
	}

	// 注意匹配顺序：更长、更具体的前缀必须排在前面，
	// 否则更短的 marker 会先命中。
	actions := []struct {
		marker string
		action routeAction
	}{
		{"/manifests/", actionManifestGet},
		{"/blobs/", actionBlobGet},
		{"/referrers/", actionReferrers},
		{"/tags/list", actionTagsList},
	}

	for _, item := range actions {
		index := strings.Index(rawPath, item.marker)
		if index <= 0 {
			continue
		}

		repository := rawPath[:index]
		remainder := rawPath[index+len(item.marker):]
		route := &Route{Repository: repository, Action: item.action}

		switch item.action {
		case actionManifestGet:
			if remainder == "" {
				return nil, fmt.Errorf("缺少 manifest 引用（标签或摘要）")
			}
			route.Reference = remainder
		case actionBlobGet:
			if remainder == "" {
				return nil, fmt.Errorf("缺少 blob 摘要")
			}
			route.Digest = remainder
		case actionTagsList:
			if remainder != "" {
				return nil, fmt.Errorf("标签列表路径不合法: %s", rawPath)
			}
		case actionReferrers:
			if remainder == "" {
				return nil, fmt.Errorf("缺少 referrers 摘要")
			}
			route.Digest = remainder
		}
		return route, nil
	}
	return nil, fmt.Errorf("无法识别的 Registry 路径: %s", rawPath)
}
