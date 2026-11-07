// Package resp 定义全局统一返回格式。
//
// 所有 HTTP 接口（含错误分支）一律返回 Body 结构：
//
//	{
//	  "code": 0,
//	  "message": "操作成功",
//	  "requestId": "3f2a...",
//	  "timestamp": 1735689600000,
//	  "data": {...}
//	}
//
// 分页数据统一使用 PageData 包裹，避免各接口分页字段不一致。
// 例外：OCI Registry V2 协议接口必须遵循上游规范，不使用该包装（见 registry 包）。
package resp

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/ctxkit"
	"github.com/xrepo/xrepo/internal/pkg/errs"
)

// Body 统一响应体。
type Body struct {
	// Code 业务返回码，0 表示成功。
	Code codes.Code `json:"code"`
	// Message 提示文案，成功时为“操作成功”。
	Message string `json:"message"`
	// RequestId 请求追踪号，便于按日志定位问题。
	RequestId string `json:"requestId"`
	// Timestamp 服务端响应时间戳（毫秒）。
	Timestamp int64 `json:"timestamp"`
	// Data 业务数据，失败时为空。
	Data any `json:"data,omitempty"`
}

// PageData 分页数据结构。
type PageData struct {
	// Items 当前页数据列表。
	Items any `json:"items"`
	// Total 满足条件的总条数。
	Total int64 `json:"total"`
	// Page 当前页码，从 1 开始。
	Page int `json:"page"`
	// PageSize 每页条数。
	PageSize int `json:"pageSize"`
}

// NewPageData 构造分页数据。
func NewPageData(items any, total int64, page, pageSize int) *PageData {
	return &PageData{Items: items, Total: total, Page: page, PageSize: pageSize}
}

// buildBody 构造响应体，统一填充追踪号与时间戳。
func buildBody(c *gin.Context, code codes.Code, message string, data any) Body {
	return Body{
		Code:      code,
		Message:   message,
		RequestId: ctxkit.RequestId(c),
		Timestamp: time.Now().UnixMilli(),
		Data:      data,
	}
}

// Ok 返回成功响应并携带业务数据。
func Ok(c *gin.Context, data any) {
	c.JSON(http.StatusOK, buildBody(c, codes.Success, codes.Success.Message(), data))
}

// OkPage 返回成功响应并携带分页数据。
func OkPage(c *gin.Context, items any, total int64, page, pageSize int) {
	Ok(c, NewPageData(items, total, page, pageSize))
}

// OkMsg 返回成功响应并自定义提示文案，用于无数据返回的写操作。
func OkMsg(c *gin.Context, message string) {
	c.JSON(http.StatusOK, buildBody(c, codes.Success, message, nil))
}

// Fail 返回失败响应，HTTP 状态码取业务码的默认映射。
func Fail(c *gin.Context, err error) {
	biz := errs.From(err, codes.InternalError)
	c.JSON(biz.Code.HTTPStatus(), buildBody(c, biz.Code, biz.Message, nil))
}

// FailCode 使用业务码的默认文案返回失败响应。
func FailCode(c *gin.Context, code codes.Code) {
	c.JSON(code.HTTPStatus(), buildBody(c, code, code.Message(), nil))
}

// FailMsg 使用自定义文案返回失败响应，业务码保持默认 HTTP 映射。
func FailMsg(c *gin.Context, code codes.Code, message string) {
	c.JSON(code.HTTPStatus(), buildBody(c, code, message, nil))
}

// AbortWithError 返回失败响应并中断后续中间件，用于拦截器场景。
func AbortWithError(c *gin.Context, err error) {
	Fail(c, err)
	c.Abort()
}

// AbortWithCode 返回失败响应并中断后续中间件。
func AbortWithCode(c *gin.Context, code codes.Code) {
	FailCode(c, code)
	c.Abort()
}
