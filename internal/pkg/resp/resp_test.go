package resp

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/ctxkit"
	"github.com/xrepo/xrepo/internal/pkg/errs"
)

// newContext 构造带追踪号的测试上下文。
func newContext(recorder *httptest.ResponseRecorder) *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/test", nil)
	ctxkit.SetRequestId(c, "test-request-id")
	return c
}

// decodeBody 解析响应体为 map。
func decodeBody(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	body := map[string]any{}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析响应失败: %v，原始内容: %s", err, recorder.Body.String())
	}
	return body
}

// TestOk 验证成功响应的统一格式。
func TestOk(t *testing.T) {
	recorder := httptest.NewRecorder()
	c := newContext(recorder)

	Ok(c, map[string]string{"name": "library/nginx"})

	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码错误: %d", recorder.Code)
	}
	body := decodeBody(t, recorder)

	if body["code"].(float64) != 0 {
		t.Fatalf("业务码应为 0: %v", body["code"])
	}
	if body["message"] != "操作成功" {
		t.Fatalf("文案错误: %v", body["message"])
	}
	if body["requestId"] != "test-request-id" {
		t.Fatalf("追踪号错误: %v", body["requestId"])
	}
	if body["timestamp"] == nil {
		t.Fatal("应包含时间戳")
	}
	data, _ := body["data"].(map[string]any)
	if data["name"] != "library/nginx" {
		t.Fatalf("数据错误: %v", body["data"])
	}
}

// TestOkPage 验证分页响应结构。
func TestOkPage(t *testing.T) {
	recorder := httptest.NewRecorder()
	c := newContext(recorder)

	OkPage(c, []string{"a", "b"}, 42, 2, 20)

	body := decodeBody(t, recorder)
	data, _ := body["data"].(map[string]any)

	if data["total"].(float64) != 42 {
		t.Fatalf("总数错误: %v", data["total"])
	}
	if data["page"].(float64) != 2 || data["pageSize"].(float64) != 20 {
		t.Fatalf("分页字段错误: %v", data)
	}
	items, _ := data["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("列表长度错误: %d", len(items))
	}
}

// TestOkMsg 验证无数据成功响应。
func TestOkMsg(t *testing.T) {
	recorder := httptest.NewRecorder()
	c := newContext(recorder)

	OkMsg(c, "仓库已删除")

	body := decodeBody(t, recorder)
	if body["message"] != "仓库已删除" {
		t.Fatalf("文案错误: %v", body["message"])
	}
	if _, exists := body["data"]; exists {
		t.Fatal("无数据响应不应包含 data 字段")
	}
}

// TestFailWithBizError 验证业务错误响应映射。
func TestFailWithBizError(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   float64
	}{
		{
			name:       "参数错误映射 400",
			err:        errs.New(codes.ParamInvalid),
			wantStatus: http.StatusBadRequest,
			wantCode:   10001,
		},
		{
			name:       "未认证映射 401",
			err:        errs.New(codes.Unauthorized),
			wantStatus: http.StatusUnauthorized,
			wantCode:   10002,
		},
		{
			name:       "无权限映射 403",
			err:        errs.New(codes.Forbidden),
			wantStatus: http.StatusForbidden,
			wantCode:   10003,
		},
		{
			name:       "不存在映射 404",
			err:        errs.New(codes.NotFound),
			wantStatus: http.StatusNotFound,
			wantCode:   10004,
		},
		{
			name:       "冲突映射 409",
			err:        errs.New(codes.Conflict),
			wantStatus: http.StatusConflict,
			wantCode:   10005,
		},
		{
			name:       "普通错误映射 500",
			err:        errors.New("未知异常"),
			wantStatus: http.StatusInternalServerError,
			wantCode:   20001,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c := newContext(recorder)
			Fail(c, tc.err)

			if recorder.Code != tc.wantStatus {
				t.Fatalf("状态码错误：期望 %d，实际 %d", tc.wantStatus, recorder.Code)
			}
			body := decodeBody(t, recorder)
			if body["code"].(float64) != tc.wantCode {
				t.Fatalf("业务码错误：期望 %v，实际 %v", tc.wantCode, body["code"])
			}
			// 失败响应不应泄露内部错误原文。
			if tc.wantCode == 20001 && body["message"] == "未知异常" {
				t.Fatal("不应把内部错误原文返回给客户端")
			}
		})
	}
}

// TestFailMsg 验证自定义文案。
func TestFailMsg(t *testing.T) {
	recorder := httptest.NewRecorder()
	c := newContext(recorder)

	FailMsg(c, codes.Conflict, "仓库 library/nginx 已存在")

	body := decodeBody(t, recorder)
	if body["message"] != "仓库 library/nginx 已存在" {
		t.Fatalf("文案错误: %v", body["message"])
	}
	if body["code"].(float64) != 10005 {
		t.Fatalf("业务码错误: %v", body["code"])
	}
}

// TestAbortWithError 验证中断后续处理。
func TestAbortWithError(t *testing.T) {
	recorder := httptest.NewRecorder()
	c := newContext(recorder)

	AbortWithError(c, errs.New(codes.Unauthorized))

	if !c.IsAborted() {
		t.Fatal("应中断后续中间件")
	}
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("状态码错误: %d", recorder.Code)
	}
}
