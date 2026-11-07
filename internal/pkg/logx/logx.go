// Package logx 提供基于标准库 slog 的结构化日志封装。
//
// 约定：
//   - 日志统一为 JSON 便于采集（信创环境常见 ELK / Loki 采集）；
//   - 字段名使用小驼峰，与接口返回保持一致；
//   - 通过 WithRequestId / WithUser 派生带上下文字段 logger。
package logx

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
)

// Options 日志初始化参数。
type Options struct {
	// Level 日志级别：debug / info / warn / error，默认 info。
	Level string
	// Format 输出格式：json / text，默认 json。
	Format string
	// Output 输出目标，默认标准输出；传入 "stderr" 时输出到错误流。
	Output string
}

// logger 全局 logger 实例，未初始化时使用默认配置。
var logger = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

// Init 初始化全局 logger，多次调用以最后一次为准。
func Init(opt Options) {
	level := parseLevel(opt.Level)

	var writer io.Writer = os.Stdout
	if strings.EqualFold(opt.Output, "stderr") {
		writer = os.Stderr
	}

	handlerOpt := &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			// 时间统一为 RFC3339 带毫秒，便于跨时区排查。
			if attr.Key == slog.TimeKey {
				return slog.String("time", attr.Value.Time().Format("2006-01-02T15:04:05.000Z07:00"))
			}
			return attr
		},
	}

	var handler slog.Handler
	if strings.EqualFold(opt.Format, "text") {
		handler = slog.NewTextHandler(writer, handlerOpt)
	} else {
		handler = slog.NewJSONHandler(writer, handlerOpt)
	}

	logger = slog.New(handler)
	slog.SetDefault(logger)
}

// parseLevel 解析日志级别字符串，未知级别回退 info。
func parseLevel(level string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// L 返回全局 logger。
func L() *slog.Logger {
	return logger
}

// With 追加静态字段，返回派生 logger。
func With(args ...any) *slog.Logger {
	return logger.With(args...)
}

// WithRequestId 派生带请求追踪号的 logger。
func WithRequestId(requestId string) *slog.Logger {
	return logger.With(slog.String("requestId", requestId))
}

// WithUser 派生带用户信息的 logger。
func WithUser(userId, username string) *slog.Logger {
	return logger.With(slog.String("userId", userId), slog.String("username", username))
}

// Debug 输出 debug 级别日志。
func Debug(msg string, args ...any) {
	logger.Debug(msg, args...)
}

// Info 输出 info 级别日志。
func Info(msg string, args ...any) {
	logger.Info(msg, args...)
}

// Warn 输出 warn 级别日志。
func Warn(msg string, args ...any) {
	logger.Warn(msg, args...)
}

// Error 输出 error 级别日志，err 作为独立字段便于检索。
func Error(msg string, err error, args ...any) {
	fields := make([]any, 0, len(args)+2)
	fields = append(fields, slog.Any("err", err))
	fields = append(fields, args...)
	logger.Error(msg, fields...)
}

// Ctx 从 context 中提取值并派生 logger；当前仅透传，预留链路追踪扩展点。
func Ctx(ctx context.Context) *slog.Logger {
	if ctx == nil {
		return logger
	}
	if requestId, ok := ctx.Value(ctxKeyRequestId).(string); ok && requestId != "" {
		return WithRequestId(requestId)
	}
	return logger
}

// ctxKeyRequestId 内部上下文键，避免与业务包冲突。
type ctxKey string

const ctxKeyRequestId ctxKey = "requestId"

// WithContextRequestId 把请求追踪号写入 context，供下游 Ctx 使用。
func WithContextRequestId(ctx context.Context, requestId string) context.Context {
	return context.WithValue(ctx, ctxKeyRequestId, requestId)
}
