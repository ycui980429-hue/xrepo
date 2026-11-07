// Package ctxkit 封装 gin.Context 中的公共上下文读写，避免各层直接操作裸字符串键。
package ctxkit

import (
	"github.com/gin-gonic/gin"
)

// 上下文键常量，统一前缀避免与其他中间件冲突。
const (
	// keyRequestId 请求追踪号。
	keyRequestId = "xrepo.requestId"
	// keyUserId 当前登录用户 ID。
	keyUserId = "xrepo.userId"
	// keyUsername 当前登录用户名。
	keyUsername = "xrepo.username"
	// keyRole 当前登录用户角色。
	keyRole = "xrepo.role"
	// keyToken 当前请求携带的令牌原文，用于登出时加入黑名单。
	keyToken = "xrepo.token"
)

// SetRequestId 写入请求追踪号。
func SetRequestId(c *gin.Context, requestId string) {
	c.Set(keyRequestId, requestId)
}

// RequestId 读取请求追踪号，不存在时返回空字符串。
func RequestId(c *gin.Context) string {
	if v, ok := c.Get(keyRequestId); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// SetUser 写入当前登录用户信息。
func SetUser(c *gin.Context, userId, username, role, token string) {
	c.Set(keyUserId, userId)
	c.Set(keyUsername, username)
	c.Set(keyRole, role)
	c.Set(keyToken, token)
}

// UserId 读取当前登录用户 ID。
func UserId(c *gin.Context) string {
	return getString(c, keyUserId)
}

// Username 读取当前登录用户名。
func Username(c *gin.Context) string {
	return getString(c, keyUsername)
}

// Role 读取当前登录用户角色。
func Role(c *gin.Context) string {
	return getString(c, keyRole)
}

// Token 读取当前请求令牌原文。
func Token(c *gin.Context) string {
	return getString(c, keyToken)
}

// getString 从上下文中读取字符串值，类型不匹配或不存在时返回空字符串。
func getString(c *gin.Context, key string) string {
	if v, ok := c.Get(key); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}
