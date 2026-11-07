package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/ctxkit"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/logx"
	"github.com/xrepo/xrepo/internal/pkg/resp"
	"github.com/xrepo/xrepo/internal/service"
)

// AuthRequired 管理端鉴权中间件，要求携带有效令牌。
//
// 免登录模式（桌面版）：若配置开启 localNoAuth，则自动以本机管理员身份
// 建立会话，前端无需登录页即可直接使用全部功能。
// 该模式在配置校验阶段已强制要求监听回环地址。
func AuthRequired(auth *service.AuthService, localUser *model.User, localNoAuth bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		// 免登录模式：直接注入本机管理员身份。
		if localNoAuth && localUser != nil {
			ctxkit.SetUser(c, localUser.Id, localUser.Username, localUser.Role, localSessionToken)
			c.Next()
			return
		}

		token := bearerTokenOf(c)
		if token == "" {
			resp.AbortWithError(c, errs.Newf(codes.Unauthorized, "缺少 Authorization 令牌"))
			return
		}

		user, _, err := auth.Authenticate(c.Request.Context(), token)
		if err != nil {
			resp.AbortWithError(c, err)
			return
		}

		ctxkit.SetUser(c, user.Id, user.Username, user.Role, token)
		c.Next()
	}
}

// localSessionToken 本机会话的占位令牌。
//
// 说明：免登录模式下不存在真实签名令牌，这里给一个固定标识，
// 仅用于审计日志区分「本机会话」与「令牌会话」，不参与任何验签。
const localSessionToken = "local-session"

// AdminRequired 管理员权限中间件，需叠加在 AuthRequired 之后。
func AdminRequired() gin.HandlerFunc {
	return func(c *gin.Context) {
		if ctxkit.Role(c) != model.RoleAdmin {
			resp.AbortWithError(c, errs.Newf(codes.Forbidden, "该操作仅限管理员"))
			return
		}
		c.Next()
	}
}

// CanPushRequired 推送权限中间件，管理员与开发者可通过。
func CanPushRequired() gin.HandlerFunc {
	return func(c *gin.Context) {
		role := ctxkit.Role(c)
		if role != model.RoleAdmin && role != model.RoleDeveloper {
			resp.AbortWithError(c, errs.Newf(codes.Forbidden, "当前账号无推送权限"))
			return
		}
		c.Next()
	}
}

// bearerTokenOf 从 Authorization 头或查询参数中提取 Bearer 令牌。
func bearerTokenOf(c *gin.Context) string {
	header := strings.TrimSpace(c.GetHeader("Authorization"))
	if header != "" {
		parts := strings.SplitN(header, " ", 2)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			return strings.TrimSpace(parts[1])
		}
	}
	// Registry 客户端拉取静态资源时会用查询参数传递令牌。
	return strings.TrimSpace(c.Query("token"))
}

// contextWithTimeout 派生带超时的请求上下文，用于非 HTTP 生命周期场景。
func contextWithTimeout(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, timeout)
}

// clientIp 返回客户端 IP，优先取反向代理头。
func clientIp(c *gin.Context) string {
	ip := c.ClientIP()
	if ip == "" {
		return "unknown"
	}
	return ip
}

// noContent 返回 204 响应，用于删除等无返回体操作。
func noContent(c *gin.Context) {
	c.Status(http.StatusNoContent)
}

// respondError 统一错误响应封装，便于 handler 内直观调用。
//
// 响应体只携带面向用户的 Message；底层原因（Cause 链）在这里
// 全量写入服务日志——排障时没有原因链，连接失败与凭证错误
// 这类问题只能靠猜。
func respondError(c *gin.Context, err error) {
	if err != nil {
		logx.Error("请求处理失败",
			fmt.Errorf("%s: %w", c.Request.URL.Path, err),
			"原因链", errorChainOf(err))
	}
	resp.Fail(c, err)
}

// errorChainOf 展开错误因果链，避免只看到最外层包装。
func errorChainOf(err error) string {
	parts := make([]string, 0, 3)
	for e := err; e != nil; e = errors.Unwrap(e) {
		parts = append(parts, e.Error())
		if len(parts) >= 3 {
			break
		}
	}
	seen := map[string]bool{}
	unique := parts[:0]
	for _, p := range parts {
		if !seen[p] {
			seen[p] = true
			unique = append(unique, p)
		}
	}
	return strings.Join(unique, " ← ")
}

// parsePaging 解析分页参数，非法值回退默认值。
func parsePaging(c *gin.Context) (page int, pageSize int) {
	page = 1
	pageSize = 20

	if raw := c.Query("page"); raw != "" {
		if value, err := parseInt(raw); err == nil {
			page = value
		}
	}
	if raw := c.Query("pageSize"); raw != "" {
		if value, err := parseInt(raw); err == nil {
			pageSize = value
		}
	}
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	return page, pageSize
}

// parseInt 简易十进制整型解析，避免为单一用途引入依赖。
func parseInt(raw string) (int, error) {
	value := 0
	negative := false
	for i, ch := range raw {
		if i == 0 && ch == '-' {
			negative = true
			continue
		}
		if ch < '0' || ch > '9' {
			return 0, errs.Newf(codes.ParamInvalid, "数字格式不合法: %s", raw)
		}
		value = value*10 + int(ch-'0')
	}
	if negative {
		value = -value
	}
	return value, nil
}
