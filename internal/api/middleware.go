package api

import (
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/ctxkit"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/logx"
	"github.com/xrepo/xrepo/internal/pkg/resp"
)

// RequestIdHeader 请求追踪号头名，客户端可传入以串联全链路。
const RequestIdHeader = "X-Request-Id"

// RequestId 注入请求追踪号中间件。
//
// 优先复用客户端传入的 X-Request-Id，缺失时生成 UUID，并写回响应头，
// 便于用户反馈问题时直接提供追踪号。
func RequestId() gin.HandlerFunc {
	return func(c *gin.Context) {
		requestId := strings.TrimSpace(c.GetHeader(RequestIdHeader))
		if requestId == "" || len(requestId) > 128 {
			requestId = strings.ReplaceAll(uuid.NewString(), "-", "")
		}
		ctxkit.SetRequestId(c, requestId)
		c.Header(RequestIdHeader, requestId)
		c.Next()
	}
}

// AccessLog 访问日志中间件，记录耗时、状态码与客户端信息。
func AccessLog() gin.HandlerFunc {
	return func(c *gin.Context) {
		started := time.Now()
		c.Next()

		// 静态资源与健康检查不记录，避免日志噪音。
		path := c.Request.URL.Path
		if strings.HasPrefix(path, "/static/") || path == "/healthz" {
			return
		}

		fields := []any{
			"method", c.Request.Method,
			"path", path,
			"status", c.Writer.Status(),
			"durationMs", time.Since(started).Milliseconds(),
			"clientIp", c.ClientIP(),
			"requestId", ctxkit.RequestId(c),
			"username", ctxkit.Username(c),
		}
		if errsMsg := c.Errors.ByType(gin.ErrorTypePrivate).String(); errsMsg != "" {
			fields = append(fields, "errors", errsMsg)
		}

		if c.Writer.Status() >= http.StatusInternalServerError {
			logx.L().Error("请求处理异常", fields...)
			return
		}
		logx.L().Info("请求完成", fields...)
	}
}

// Recovery panic 恢复中间件，保证 panic 以统一格式返回且不中断服务。
func Recovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if recovered := recover(); recovered != nil {
				logx.Error("请求处理发生 panic", nil,
					"panic", recovered, "stack", string(debug.Stack()),
					"path", c.Request.URL.Path, "requestId", ctxkit.RequestId(c))
				if !c.Writer.Written() {
					resp.AbortWithCode(c, codes.InternalError)
					return
				}
				c.Abort()
			}
		}()
		c.Next()
	}
}

// Cors 跨域中间件，默认允许同源；信创内网通常由反向代理统一处理跨域。
func Cors(allowedOrigins []string) gin.HandlerFunc {
	allowAll := len(allowedOrigins) == 0
	originSet := make(map[string]bool, len(allowedOrigins))
	for _, origin := range allowedOrigins {
		originSet[origin] = true
	}

	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		switch {
		case origin == "":
			// 非浏览器请求，无需处理。
		case allowAll:
			c.Header("Access-Control-Allow-Origin", "*")
		case originSet[origin]:
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Vary", "Origin")
		}

		if origin != "" {
			c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, PATCH, HEAD, OPTIONS")
			c.Header("Access-Control-Allow-Headers",
				"Authorization, Content-Type, X-Request-Id, Accept, Content-Length, Range")
			c.Header("Access-Control-Expose-Headers",
				"Docker-Content-Digest, WWW-Authenticate, Content-Length, Content-Range, X-Request-Id")
			c.Header("Access-Control-Max-Age", "86400")
		}

		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// MaxBodySize 限制请求体大小，防止超大上传耗尽磁盘。
func MaxBodySize(maxBytes int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.ContentLength > maxBytes {
			resp.AbortWithError(c, errs.Newf(codes.ParamInvalid,
				"请求体超过 %d MB 上限", maxBytes/1024/1024))
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes)
		c.Next()
	}
}
