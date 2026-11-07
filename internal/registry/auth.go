package registry

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/jwtx"
	"github.com/xrepo/xrepo/internal/service"
)

// authorize 校验当前请求是否具备对指定仓库的指定动作权限。
//
// 认证流程（与 Docker Registry V2 一致）：
//  1. 携带 Bearer 令牌：校验签名与 access 声明；
//  2. 携带 Basic 认证：直接校验账号密码（便于 curl 与调试）；
//  3. 均未携带：公开仓库且允许匿名拉取时放行读操作，否则返回 401 + WWW-Authenticate。
func (h *Handler) authorize(c *gin.Context, repository, action string) error {
	ctx := c.Request.Context()
	token := bearerToken(c)

	if token != "" {
		claims, err := h.services.Auth.VerifyToken(token)
		if err != nil {
			h.challenge(c, repository, action)
			return err
		}
		if claims.HasAction(repository, action) {
			return nil
		}
		// 管理端令牌（user 范围）视为超级权限，便于 Web 端直接操作。
		if hasUserScope(claims) {
			return nil
		}
		h.writeError(c, http.StatusForbidden, ErrorCodeDenied,
			"令牌缺少对 "+repository+" 的 "+action+" 权限")
		return errs.New(codes.Forbidden)
	}

	username, password, hasBasic := c.Request.BasicAuth()
	if hasBasic {
		user, err := h.services.Auth.Login(ctx, username, password, c.ClientIP())
		if err != nil {
			h.writeError(c, http.StatusUnauthorized, ErrorCodeUnauthorized, "用户名或密码错误")
			return err
		}
		if action == "push" || action == "delete" {
			if !user.User.CanPush() {
				h.writeError(c, http.StatusForbidden, ErrorCodeDenied, "当前账号无推送权限")
				return errs.New(codes.Forbidden)
			}
		}
		return nil
	}

	// 匿名访问：仅公开仓库的读操作可放行。
	if action == "pull" && h.services.Config.Auth.AllowAnonymousPull {
		repo, err := h.services.Repository.GetOrNil(ctx, repository)
		if err == nil && repo != nil && repo.IsPublic() {
			return nil
		}
	}

	h.challenge(c, repository, action)
	return errs.New(codes.Unauthorized)
}

// authorizeRegistry 校验注册表级操作（如 catalog 枚举）。
func (h *Handler) authorizeRegistry(c *gin.Context) error {
	token := bearerToken(c)
	if token == "" {
		username, password, hasBasic := c.Request.BasicAuth()
		if hasBasic {
			if _, err := h.services.Auth.Login(c.Request.Context(), username, password, c.ClientIP()); err == nil {
				return nil
			}
		}
		h.writeError(c, http.StatusUnauthorized, ErrorCodeUnauthorized, "需要身份认证")
		return errs.New(codes.Unauthorized)
	}

	claims, err := h.services.Auth.VerifyToken(token)
	if err != nil {
		h.writeError(c, http.StatusUnauthorized, ErrorCodeUnauthorized, "令牌无效")
		return err
	}
	if hasUserScope(claims) || claims.HasAction("", "pull") {
		return nil
	}
	for _, entry := range claims.Access {
		if entry.Type == "registry" || entry.Type == "repository" {
			return nil
		}
	}
	h.writeError(c, http.StatusForbidden, ErrorCodeDenied, "令牌无仓库枚举权限")
	return errs.New(codes.Forbidden)
}

// challenge 返回 401 并附带 Bearer 认证挑战头，指引客户端申请令牌。
func (h *Handler) challenge(c *gin.Context, repository, action string) {
	scope := ""
	if repository != "" {
		scope = "&scope=repository:" + repository + ":" + action
	}
	realm := "/v2/auth/token"
	c.Header("WWW-Authenticate",
		`Bearer realm="`+realm+`",service="xrepo-registry"`+strings.ReplaceAll(scope, "&", `,`))
	h.writeError(c, http.StatusUnauthorized, ErrorCodeUnauthorized, "需要身份认证")
}

// TokenEndpoint 实现 Registry V2 令牌签发端点（/v2/auth/token）。
//
// 客户端凭 Basic 认证换取短期 Bearer 令牌，响应格式遵循 Docker Registry 规范。
func (h *Handler) TokenEndpoint(c *gin.Context) {
	ctx := c.Request.Context()

	request := service.TokenRequest{
		Service: c.Query("service"),
		Account: c.Query("account"),
		Scope:   c.QueryArray("scope"),
	}
	if username, password, hasBasic := c.Request.BasicAuth(); hasBasic {
		request.Username = username
		request.Password = password
	}

	result, err := h.services.Token.Issue(ctx, request)
	if err != nil {
		h.writeError(c, http.StatusUnauthorized, ErrorCodeUnauthorized, "令牌签发失败")
		return
	}
	c.JSON(http.StatusOK, result)
}

// bearerToken 提取 Bearer 令牌，支持 Authorization 头与 token 查询参数。
func bearerToken(c *gin.Context) string {
	header := strings.TrimSpace(c.GetHeader("Authorization"))
	if header != "" {
		parts := strings.SplitN(header, " ", 2)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			return strings.TrimSpace(parts[1])
		}
	}
	return strings.TrimSpace(c.Query("token"))
}

// hasUserScope 判断令牌是否为管理端用户令牌（具备全量权限）。
func hasUserScope(claims *jwtx.Claims) bool {
	for _, entry := range claims.Access {
		if entry.Type == "user" {
			return true
		}
	}
	return claims.Role == model.RoleAdmin
}

// timeNowUnixNano 返回当前纳秒时间戳，供会话 ID 生成使用。
func timeNowUnixNano() int64 {
	return time.Now().UnixNano()
}
