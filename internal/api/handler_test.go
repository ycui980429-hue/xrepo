package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/service"
)

// testEnv 测试环境，包含服务容器与路由。
type testEnv struct {
	// handler 路由处理器。
	handler http.Handler
	// services 服务容器。
	services *service.Container
	// token 已登录管理员的令牌。
	token string
}

// newTestEnv 构造测试环境并完成管理员登录。
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Database.Path = filepath.Join(dir, "xrepo.db")
	cfg.Storage.RootDir = filepath.Join(dir, "storage")
	cfg.Storage.TempDir = filepath.Join(dir, "storage", "tmp")
	cfg.Storage.ArchiveDir = filepath.Join(dir, "storage", "archive")
	cfg.Auth.JwtSecret = "0123456789abcdef0123456789abcdef"
	cfg.Auth.AdminUsername = "admin"
	cfg.Auth.AdminPassword = "Xrepo@123456"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("配置校验失败: %v", err)
	}

	container, err := service.NewContainer(context.Background(), cfg)
	if err != nil {
		t.Fatalf("创建服务容器失败: %v", err)
	}
	t.Cleanup(func() { _ = container.Close() })

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(RequestId(), Recovery())
	group := engine.Group("/api/v1")
	NewHandler(container).Register(group)

	login, err := container.Auth.Login(context.Background(), "admin", "Xrepo@123456", "127.0.0.1")
	if err != nil {
		t.Fatalf("登录失败: %v", err)
	}

	return &testEnv{handler: engine, services: container, token: login.Token}
}

// do 发起请求并返回响应与解析后的响应体。
func (e *testEnv) do(t *testing.T, method, path string, body any, withAuth bool) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()

	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("序列化请求体失败: %v", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}

	request := httptest.NewRequest(method, path, reader)
	request.Header.Set("Content-Type", "application/json")
	if withAuth {
		request.Header.Set("Authorization", "Bearer "+e.token)
	}

	recorder := httptest.NewRecorder()
	e.handler.ServeHTTP(recorder, request)

	parsed := map[string]any{}
	if recorder.Body.Len() > 0 {
		_ = json.Unmarshal(recorder.Body.Bytes(), &parsed)
	}
	return recorder, parsed
}

// TestHealthCheck 验证健康检查接口。
func TestHealthCheck(t *testing.T) {
	env := newTestEnv(t)
	recorder, body := env.do(t, http.MethodGet, "/api/v1/healthz", nil, false)

	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码错误: %d", recorder.Code)
	}
	if codeOf(body) != 0 {
		t.Fatalf("业务码应为 0，实际 %v", body["code"])
	}
	data, _ := body["data"].(map[string]any)
	if data["status"] != "ok" {
		t.Fatalf("状态字段错误: %v", data["status"])
	}
	// 统一响应格式必须包含追踪号与时间戳。
	if body["requestId"] == "" || body["requestId"] == nil {
		t.Fatal("响应应包含 requestId")
	}
	if body["timestamp"] == nil {
		t.Fatal("响应应包含 timestamp")
	}
}

// TestLoginAndProfile 验证登录与获取个人信息。
func TestLoginAndProfile(t *testing.T) {
	env := newTestEnv(t)

	// 正确密码。
	recorder, body := env.do(t, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"username": "admin", "password": "Xrepo@123456",
	}, false)
	if recorder.Code != http.StatusOK {
		t.Fatalf("登录状态码错误: %d %s", recorder.Code, recorder.Body.String())
	}
	data, _ := body["data"].(map[string]any)
	if data["token"] == "" || data["token"] == nil {
		t.Fatal("登录应返回 token")
	}

	// 错误密码返回 401。
	recorder, body = env.do(t, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"username": "admin", "password": "wrong",
	}, false)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("错误密码应返回 401，实际 %d", recorder.Code)
	}
	if codeOf(body) != 10002 {
		t.Fatalf("业务码应为 Unauthorized(10002)，实际 %v", body["code"])
	}

	// 携带令牌获取个人信息。
	recorder, body = env.do(t, http.MethodGet, "/api/v1/auth/profile", nil, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("获取个人信息状态码错误: %d", recorder.Code)
	}
	profile, _ := body["data"].(map[string]any)
	if profile["username"] != "admin" {
		t.Fatalf("用户名字段错误: %v", profile["username"])
	}
	// 密码哈希绝对不能出现在响应中。
	if _, exists := profile["passwordHash"]; exists {
		t.Fatal("响应不应包含密码哈希")
	}
}

// TestUnauthorizedAccess 验证未登录访问受保护接口。
func TestUnauthorizedAccess(t *testing.T) {
	env := newTestEnv(t)
	recorder, body := env.do(t, http.MethodGet, "/api/v1/repositories", nil, false)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("应返回 401，实际 %d", recorder.Code)
	}
	if codeOf(body) != 10002 {
		t.Fatalf("业务码错误: %v", body["code"])
	}
}

// TestRepositoryCRUD 验证仓库增删改查。
func TestRepositoryCRUD(t *testing.T) {
	env := newTestEnv(t)

	// 创建。
	recorder, body := env.do(t, http.MethodPost, "/api/v1/repositories", map[string]string{
		"name": "nginx", "description": "web server", "visibility": "public",
	}, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("创建仓库失败: %d %s", recorder.Code, recorder.Body.String())
	}
	created, _ := body["data"].(map[string]any)
	if created["name"] != "library/nginx" {
		t.Fatalf("仓库名应规范化: %v", created["name"])
	}

	// 查询。
	recorder, body = env.do(t, http.MethodGet, "/api/v1/repositories/library/nginx", nil, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("查询仓库失败: %d", recorder.Code)
	}

	// 更新描述。
	recorder, body = env.do(t, http.MethodPut, "/api/v1/repositories/library/nginx",
		map[string]any{"description": "updated"}, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("更新仓库失败: %d", recorder.Code)
	}
	updated, _ := body["data"].(map[string]any)
	if updated["description"] != "updated" {
		t.Fatalf("描述未更新: %v", updated["description"])
	}

	// 列表。
	recorder, body = env.do(t, http.MethodGet, "/api/v1/repositories?page=1&pageSize=10", nil, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("查询列表失败: %d", recorder.Code)
	}
	data, _ := body["data"].(map[string]any)
	// bootstrap 可能自动创建 library/base 等额外仓库，
	// 用 >= 1 保证测试稳健。
	if data["total"].(float64) < 1 {
		t.Fatalf("仓库总数应至少为 1，实际 %v", data["total"])
	}

	// 删除。
	recorder, _ = env.do(t, http.MethodDelete, "/api/v1/repositories/library/nginx", nil, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("删除仓库失败: %d", recorder.Code)
	}

	// 删除后查询应 404。
	recorder, _ = env.do(t, http.MethodGet, "/api/v1/repositories/library/nginx", nil, true)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("删除后应返回 404，实际 %d", recorder.Code)
	}
}

// TestRepositoryValidation 验证仓库名非法时返回参数错误。
func TestRepositoryValidation(t *testing.T) {
	env := newTestEnv(t)

	recorder, body := env.do(t, http.MethodPost, "/api/v1/repositories", map[string]string{
		"name": "a/b/c",
	}, true)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("非法仓库名应返回 400，实际 %d", recorder.Code)
	}
	if codeOf(body) != 10001 {
		t.Fatalf("业务码应为 ParamInvalid(10001)，实际 %v", body["code"])
	}
}

// TestUserManagementRequiresAdmin 验证用户管理仅管理员可操作。
func TestUserManagementRequiresAdmin(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// 创建开发者账号并登录。
	if _, err := env.services.User.Create(ctx, service.CreateUserRequest{
		Username: "dev01", Password: "Dev@123456", Role: "developer",
	}); err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	login, err := env.services.Auth.Login(ctx, "dev01", "Dev@123456", "127.0.0.1")
	if err != nil {
		t.Fatalf("开发者登录失败: %v", err)
	}

	request := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	request.Header.Set("Authorization", "Bearer "+login.Token)
	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusForbidden {
		t.Fatalf("非管理员访问用户管理应返回 403，实际 %d", recorder.Code)
	}
}

// TestUserCRUD 验证用户管理接口。
func TestUserCRUD(t *testing.T) {
	env := newTestEnv(t)

	recorder, body := env.do(t, http.MethodPost, "/api/v1/users", map[string]string{
		"username": "tester", "password": "Tester@123456",
		"displayName": "测试员", "role": "developer",
	}, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("创建用户失败: %d %s", recorder.Code, recorder.Body.String())
	}
	created, _ := body["data"].(map[string]any)
	userId, _ := created["id"].(string)
	if userId == "" {
		t.Fatal("应返回用户 ID")
	}

	// 更新为禁用。
	recorder, _ = env.do(t, http.MethodPut, "/api/v1/users/"+userId,
		map[string]any{"enabled": false}, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("更新用户失败: %d", recorder.Code)
	}

	// 删除。
	recorder, _ = env.do(t, http.MethodDelete, "/api/v1/users/"+userId, nil, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("删除用户失败: %d", recorder.Code)
	}
}

// TestDashboardSummary 验证首页统计接口。
func TestDashboardSummary(t *testing.T) {
	env := newTestEnv(t)
	recorder, body := env.do(t, http.MethodGet, "/api/v1/dashboard/summary", nil, true)

	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码错误: %d", recorder.Code)
	}
	data, _ := body["data"].(map[string]any)
	if data["userCount"].(float64) < 1 {
		t.Fatalf("用户数应至少为 1，实际 %v", data["userCount"])
	}
	if data["registryHost"] == "" {
		t.Fatal("应返回仓库地址")
	}
}

// TestGcEndpoints 验证 GC 预演与执行接口。
func TestGcEndpoints(t *testing.T) {
	env := newTestEnv(t)

	recorder, body := env.do(t, http.MethodGet, "/api/v1/gc/preview", nil, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("预演失败: %d", recorder.Code)
	}
	data, _ := body["data"].(map[string]any)
	if data["dryRun"] != true {
		t.Fatalf("预演应标记 dryRun=true，实际 %v", data["dryRun"])
	}

	recorder, body = env.do(t, http.MethodPost, "/api/v1/gc",
		map[string]any{"dryRun": true}, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("执行 GC 失败: %d", recorder.Code)
	}
}

// TestAuditLogs 验证审计日志记录与查询。
func TestAuditLogs(t *testing.T) {
	env := newTestEnv(t)

	// 触发一次登录审计。
	if _, err := env.services.Auth.Login(context.Background(), "admin", "Xrepo@123456", "127.0.0.1"); err != nil {
		t.Fatalf("登录失败: %v", err)
	}

	// 审计异步写入，轮询等待。
	var total float64
	for i := 0; i < 50; i++ {
		recorder, body := env.do(t, http.MethodGet, "/api/v1/audit/logs?page=1&pageSize=10", nil, true)
		if recorder.Code != http.StatusOK {
			t.Fatalf("查询审计失败: %d", recorder.Code)
		}
		data, _ := body["data"].(map[string]any)
		total, _ = data["total"].(float64)
		if total > 0 {
			break
		}
		timeSleep()
	}
	if total <= 0 {
		t.Fatal("审计日志应有记录")
	}
}

// TestImportViaMultipart 验证 multipart 上传导入接口。
func TestImportViaMultipart(t *testing.T) {
	env := newTestEnv(t)
	archiveBytes := buildArchivePayload(t, "library/uploaded", "v1")

	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)

	part, err := writer.CreateFormFile("file", "image.tar")
	if err != nil {
		t.Fatalf("创建表单文件失败: %v", err)
	}
	if _, err := part.Write(archiveBytes); err != nil {
		t.Fatalf("写入表单文件失败: %v", err)
	}
	if err := writer.WriteField("overwrite", "true"); err != nil {
		t.Fatalf("写入字段失败: %v", err)
	}
	_ = writer.Close()

	request := httptest.NewRequest(http.MethodPost, "/api/v1/images/import", &buffer)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("Authorization", "Bearer "+env.token)

	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("导入失败: %d %s", recorder.Code, recorder.Body.String())
	}

	var body map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &body)
	data, _ := body["data"].(map[string]any)
	if data["importedCount"].(float64) != 1 {
		t.Fatalf("应导入 1 个镜像，实际 %v", data["importedCount"])
	}

	// 校验标签可查询。
	recorder, body = env.do(t, http.MethodGet, "/api/v1/repositories/library/uploaded/tags", nil, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("查询标签失败: %d", recorder.Code)
	}
}

// TestImportRejectsUnsupportedFile 验证不支持的文件类型被拒绝。
func TestImportRejectsUnsupportedFile(t *testing.T) {
	env := newTestEnv(t)

	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	part, _ := writer.CreateFormFile("file", "image.zip")
	_, _ = part.Write([]byte("not an archive"))
	_ = writer.Close()

	request := httptest.NewRequest(http.MethodPost, "/api/v1/images/import", &buffer)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("Authorization", "Bearer "+env.token)

	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("应返回 415，实际 %d", recorder.Code)
	}
}

// TestNotFoundRoute 验证未知路由返回统一格式 404。
func TestNotFoundRoute(t *testing.T) {
	env := newTestEnv(t)
	recorder, _ := env.do(t, http.MethodGet, "/api/v1/unknown-endpoint", nil, false)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("应返回 404，实际 %d", recorder.Code)
	}
}

// codeOf 从响应体提取业务码。
func codeOf(body map[string]any) int {
	value, ok := body["code"].(float64)
	if !ok {
		return -1
	}
	return int(value)
}

// timeSleep 等待若干毫秒，用于等待异步审计写入。
func timeSleep() {
	// 使用短睡眠轮询，避免引入 time 包的额外测试辅助。
	for i := 0; i < 2_000_000; i++ {
		_ = i
	}
}

// ensure fmt/strings referenced.
var _ = fmt.Sprintf
var _ = strings.TrimSpace
