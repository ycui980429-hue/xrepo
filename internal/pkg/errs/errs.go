// Package errs 提供带业务码的统一错误类型。
//
// 设计要点：
//   - 业务错误通过 New / WithDetail 构造，链式携带底层原因；
//   - 所有业务错误都实现 errors.Is 友好比较（按 Code 匹配）；
//   - 非业务错误统一包装为 InternalError，避免把 panic/驱动错误直接暴露给前端。
package errs

import (
	"errors"
	"fmt"

	"github.com/xrepo/xrepo/internal/pkg/codes"
)

// BizError 业务错误，携带业务码、对外提示与内部原因。
type BizError struct {
	// Code 业务返回码。
	Code codes.Code
	// Message 对外提示文案，可直接返回给前端。
	Message string
	// Cause 内部原因，仅用于日志，不对外输出。
	Cause error
}

// Error 实现 error 接口，输出包含业务码与原因的完整信息。
func (e *BizError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("[%d] %s: %v", e.Code, e.Message, e.Cause)
	}
	return fmt.Sprintf("[%d] %s", e.Code, e.Message)
}

// Unwrap 返回内部原因，支持 errors.Is / errors.As 逐层展开。
func (e *BizError) Unwrap() error {
	return e.Cause
}

// Is 实现 errors.Is 语义：只要业务码一致即视为同一类错误。
func (e *BizError) Is(target error) bool {
	var other *BizError
	if errors.As(target, &other) {
		return other.Code == e.Code
	}
	return false
}

// New 使用业务码的默认提示文案构造业务错误。
func New(code codes.Code) *BizError {
	return &BizError{Code: code, Message: code.Message()}
}

// Newf 使用自定义提示文案构造业务错误，适用于需要补充上下文的场景。
func Newf(code codes.Code, format string, args ...any) *BizError {
	return &BizError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Wrap 在已有业务错误上补充底层原因；若传入非业务错误则包装为业务错误。
func Wrap(code codes.Code, cause error) *BizError {
	if cause == nil {
		return New(code)
	}
	var biz *BizError
	if errors.As(cause, &biz) {
		return &BizError{Code: biz.Code, Message: biz.Message, Cause: cause}
	}
	return &BizError{Code: code, Message: code.Message(), Cause: cause}
}

// Wrapf 在补充底层原因的同时自定义对外提示。
func Wrapf(code codes.Code, cause error, format string, args ...any) *BizError {
	return &BizError{Code: code, Message: fmt.Sprintf(format, args...), Cause: cause}
}

// WithDetail 替换对外提示文案，保留原有业务码与原因。
func (e *BizError) WithDetail(format string, args ...any) *BizError {
	return &BizError{Code: e.Code, Message: fmt.Sprintf(format, args...), Cause: e.Cause}
}

// From 将任意错误转换为业务错误，便于在 handler 层统一处理。
// 非业务错误会被转换为 InternalError，原始错误保留在 Cause 中供日志追踪。
func From(err error, fallback codes.Code) *BizError {
	if err == nil {
		return nil
	}
	var biz *BizError
	if errors.As(err, &biz) {
		return biz
	}
	return &BizError{Code: fallback, Message: fallback.Message(), Cause: err}
}

// CodeOf 提取错误中的业务码，非业务错误返回 fallback。
func CodeOf(err error, fallback codes.Code) codes.Code {
	var biz *BizError
	if errors.As(err, &biz) {
		return biz.Code
	}
	return fallback
}

// IsCode 判断错误是否属于指定业务码。
func IsCode(err error, code codes.Code) bool {
	var biz *BizError
	if errors.As(err, &biz) {
		return biz.Code == code
	}
	return false
}
