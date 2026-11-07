package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/service"
)

// containerTestEnv 带假运行时的 API 测试环境。
type containerTestEnv struct {
	// handler 路由。
	handler http.Handler
	// services 服务容器。
	services *service.Container
	// token 管理员令牌。
	token string
	// engineHost 假运行时地址，用于断言。
	engineHost string
}

// newContainerAPIEnv 构造测试环境。
//
// 说明：本测试使用与本文件同包的假运行时（fakeRuntimeServer），
// 覆盖 API 层的参数解析与错误映射，不重复验证驱动细节。
func newContainerAPIEnv(t *testing.T, runtimeEnabled bool) *containerTestEnv {
	t.Helper()

	server := newFakeRuntimeServer(t)

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Database.Path = filepath.Join(dir, "xrepo.db")
	cfg.Storage.RootDir = filepath.Join(dir, "storage")
	cfg.Storage.TempDir = filepath.Join(dir, "storage", "tmp")
	cfg.Storage.ArchiveDir = filepath.Join(dir, "storage", "archive")
	cfg.Auth.JwtSecret = "0123456789abcdef0123456789abcdef"
	cfg.Auth.AdminUsername = "admin"
	cfg.Auth.AdminPassword = "Xrepo@123456"
	cfg.Server.RegistryHost = "127.0.0.1:9090"
	if runtimeEnabled {
		cfg.Runtime.Driver = "docker"
		cfg.Runtime.Endpoint = server
	} else {
		cfg.Runtime.Driver = "none"
	}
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

	return &containerTestEnv{handler: engine, services: container, token: login.Token, engineHost: server}
}

// do 发起 JSON 请求。
func (e *containerTestEnv) do(t *testing.T, method, path string, body any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()

	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("序列化请求失败: %v", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}

	request := httptest.NewRequest(method, path, reader)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+e.token)

	recorder := httptest.NewRecorder()
	e.handler.ServeHTTP(recorder, request)

	parsed := map[string]any{}
	if recorder.Body.Len() > 0 {
		_ = json.Unmarshal(recorder.Body.Bytes(), &parsed)
	}
	return recorder, parsed
}

// TestRuntimeInfoEndpoint 验证运行时信息接口。
func TestRuntimeInfoEndpoint(t *testing.T) {
	env := newContainerAPIEnv(t, true)
	recorder, body := env.do(t, http.MethodGet, "/api/v1/runtime/info", nil)

	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码错误: %d %s", recorder.Code, recorder.Body.String())
	}
	data, _ := body["data"].(map[string]any)
	if data["enabled"] != true {
		t.Fatalf("应报告运行时已启用: %v", data["enabled"])
	}
	info, _ := data["info"].(map[string]any)
	if info["storageDriver"] != "overlay2" {
		t.Fatalf("存储驱动错误: %v", info["storageDriver"])
	}
	if info["diskLimitSupported"] != true {
		t.Fatalf("overlay2+xfs 应报告支持磁盘限制: %v", info["diskLimitSupported"])
	}
}

// TestRuntimeInfoDisabled 验证未启用运行时的返回。
func TestRuntimeInfoDisabled(t *testing.T) {
	env := newContainerAPIEnv(t, false)
	recorder, body := env.do(t, http.MethodGet, "/api/v1/runtime/info", nil)

	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码错误: %d", recorder.Code)
	}
	data, _ := body["data"].(map[string]any)
	if data["enabled"] != false {
		t.Fatalf("应报告运行时未启用: %v", data["enabled"])
	}
	// 应给出启用指引而不是静默空白。
	info, _ := data["info"].(map[string]any)
	if hint, _ := info["diskLimitHint"].(string); !strings.Contains(hint, "runtime.driver") {
		t.Fatalf("应提示配置项: %v", info["diskLimitHint"])
	}
}

// TestDeployContainerEndpoint 验证部署接口与资源限制透传。
func TestDeployContainerEndpoint(t *testing.T) {
	env := newContainerAPIEnv(t, true)

	recorder, body := env.do(t, http.MethodPost, "/api/v1/containers", map[string]any{
		"name":          "api-web",
		"image":         "library/nginx:1.25",
		"cpuLimit":      2,
		"memoryLimitMb": 1024,
		"diskLimitMb":   2048,
		"pidsLimit":     150,
		"ports": []map[string]any{
			{"containerPort": 80, "hostPort": 8080, "protocol": "tcp"},
		},
		"env":           []string{"TZ=Asia/Shanghai"},
		"restartPolicy": "unless-stopped",
		"start":         true,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("部署失败: %d %s", recorder.Code, recorder.Body.String())
	}

	data, _ := body["data"].(map[string]any)
	if data["state"] != "running" {
		t.Fatalf("部署后应运行中: %v", data["state"])
	}
	limits, _ := data["limits"].(map[string]any)
	if limits["cpuLimit"].(float64) != 2 {
		t.Fatalf("CPU 限制未透传: %v", limits["cpuLimit"])
	}
	if limits["memoryLimitMb"].(float64) != 1024 {
		t.Fatalf("内存限制未透传: %v", limits["memoryLimitMb"])
	}
	if limits["diskLimitMb"].(float64) != 2048 {
		t.Fatalf("磁盘限制未透传: %v", limits["diskLimitMb"])
	}
}

// TestDeployContainerValidationErrors 验证参数错误映射为 400。
func TestDeployContainerValidationErrors(t *testing.T) {
	env := newContainerAPIEnv(t, true)

	cases := []struct {
		name string
		body map[string]any
	}{
		{name: "缺少镜像", body: map[string]any{"name": "c1"}},
		{name: "非法容器名", body: map[string]any{"name": "a", "image": "nginx:1"}},
		{name: "内存过低", body: map[string]any{
			"name": "c2", "image": "nginx:1", "memoryLimitMb": 4,
		}},
		{name: "端口越界", body: map[string]any{
			"name": "c3", "image": "nginx:1",
			"ports": []map[string]any{{"containerPort": 99999}},
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder, body := env.do(t, http.MethodPost, "/api/v1/containers", tc.body)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("应返回 400，实际 %d: %s", recorder.Code, recorder.Body.String())
			}
			if code, _ := body["code"].(float64); code != 10001 {
				t.Fatalf("业务码应为 ParamInvalid：%v", body["code"])
			}
		})
	}
}

// TestDeployContainerWithoutRuntime 验证未启用运行时返回 403 与指引。
func TestDeployContainerWithoutRuntime(t *testing.T) {
	env := newContainerAPIEnv(t, false)

	recorder, body := env.do(t, http.MethodPost, "/api/v1/containers", map[string]any{
		"name": "c1", "image": "library/nginx:1.25",
	})
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("应返回 403，实际 %d", recorder.Code)
	}
	message, _ := body["message"].(string)
	if !strings.Contains(message, "runtime.driver") {
		t.Fatalf("应提示配置项: %s", message)
	}
}

// TestContainerLifecycleEndpoints 验证启停删接口。
func TestContainerLifecycleEndpoints(t *testing.T) {
	env := newContainerAPIEnv(t, true)

	if recorder, _ := env.do(t, http.MethodPost, "/api/v1/containers", map[string]any{
		"name": "life", "image": "library/nginx:1.25", "start": true,
	}); recorder.Code != http.StatusOK {
		t.Fatalf("部署失败: %d", recorder.Code)
	}

	// 停止。
	recorder, body := env.do(t, http.MethodPost, "/api/v1/containers/life/stop", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("停止失败: %d %s", recorder.Code, recorder.Body.String())
	}
	data, _ := body["data"].(map[string]any)
	if data["state"] != "exited" {
		t.Fatalf("停止后状态错误: %v", data["state"])
	}

	// 启动。
	recorder, body = env.do(t, http.MethodPost, "/api/v1/containers/life/start", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("启动失败: %d", recorder.Code)
	}
	data, _ = body["data"].(map[string]any)
	if data["state"] != "running" {
		t.Fatalf("启动后状态错误: %v", data["state"])
	}

	// 重启、暂停、恢复。
	for _, action := range []string{"restart", "pause", "unpause"} {
		if recorder, _ := env.do(t, http.MethodPost,
			"/api/v1/containers/life/"+action, nil); recorder.Code != http.StatusOK {
			t.Fatalf("%s 失败: %d", action, recorder.Code)
		}
	}

	// 删除。
	recorder, _ = env.do(t, http.MethodDelete, "/api/v1/containers/life", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("删除失败: %d", recorder.Code)
	}

	// 删除后查询应 404。
	recorder, _ = env.do(t, http.MethodGet, "/api/v1/containers/life", nil)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("删除后应返回 404，实际 %d", recorder.Code)
	}
}

// TestListContainersEndpoint 验证列表与分页。
func TestListContainersEndpoint(t *testing.T) {
	env := newContainerAPIEnv(t, true)

	for _, name := range []string{"list-1", "list-2"} {
		if recorder, _ := env.do(t, http.MethodPost, "/api/v1/containers", map[string]any{
			"name": name, "image": "library/nginx:1.25", "start": true,
		}); recorder.Code != http.StatusOK {
			t.Fatalf("部署 %s 失败: %d", name, recorder.Code)
		}
	}

	recorder, body := env.do(t, http.MethodGet, "/api/v1/containers?page=1&pageSize=10", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("列表失败: %d", recorder.Code)
	}
	data, _ := body["data"].(map[string]any)
	if data["total"].(float64) != 2 {
		t.Fatalf("总数错误: %v", data["total"])
	}
	items, _ := data["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("列表长度错误: %d", len(items))
	}

	// 按状态过滤。
	recorder, body = env.do(t, http.MethodGet, "/api/v1/containers?state=running", nil)
	data, _ = body["data"].(map[string]any)
	if data["total"].(float64) != 2 {
		t.Fatalf("运行中数量错误: %v", data["total"])
	}
}

// TestContainerLogsEndpoint 验证日志以纯文本返回。
func TestContainerLogsEndpoint(t *testing.T) {
	env := newContainerAPIEnv(t, true)

	if recorder, _ := env.do(t, http.MethodPost, "/api/v1/containers", map[string]any{
		"name": "log-ct", "image": "library/nginx:1.25", "start": true,
	}); recorder.Code != http.StatusOK {
		t.Fatalf("部署失败: %d", recorder.Code)
	}

	recorder, _ := env.do(t, http.MethodGet, "/api/v1/containers/log-ct/logs?tail=50", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("日志查询失败: %d %s", recorder.Code, recorder.Body.String())
	}
	// 应直接返回文本，便于 grep。
	if contentType := recorder.Header().Get("Content-Type"); !strings.Contains(contentType, "text/plain") {
		t.Fatalf("日志应返回纯文本: %s", contentType)
	}
	if !strings.Contains(recorder.Body.String(), "ready to accept connections") {
		t.Fatalf("日志内容错误: %q", recorder.Body.String())
	}
}

// TestContainerStatsEndpoint 验证资源占用接口。
func TestContainerStatsEndpoint(t *testing.T) {
	env := newContainerAPIEnv(t, true)

	if recorder, _ := env.do(t, http.MethodPost, "/api/v1/containers", map[string]any{
		"name": "stats-ct", "image": "library/nginx:1.25", "start": true,
	}); recorder.Code != http.StatusOK {
		t.Fatalf("部署失败: %d", recorder.Code)
	}

	recorder, body := env.do(t, http.MethodGet, "/api/v1/containers/stats-ct/stats", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("统计查询失败: %d", recorder.Code)
	}
	data, _ := body["data"].(map[string]any)
	if data["cpuPercent"].(float64) < 39.9 {
		t.Fatalf("CPU 使用率错误: %v", data["cpuPercent"])
	}
	if data["memoryUsageBytes"].(float64) != 94371840 {
		t.Fatalf("内存用量错误: %v", data["memoryUsageBytes"])
	}
}

// TestContainerNotFound 验证不存在的容器返回 404。
func TestContainerNotFound(t *testing.T) {
	env := newContainerAPIEnv(t, true)

	recorder, body := env.do(t, http.MethodGet, "/api/v1/containers/nonexistent", nil)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("应返回 404，实际 %d", recorder.Code)
	}
	if code, _ := body["code"].(float64); code != 10004 {
		t.Fatalf("业务码应为 NotFound: %v", body["code"])
	}
}

// TestLocalNoAuthGrantsAdmin 验证免登录模式下无需令牌即获得管理员身份。
func TestLocalNoAuthGrantsAdmin(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Database.Path = filepath.Join(dir, "xrepo.db")
	cfg.Storage.RootDir = filepath.Join(dir, "storage")
	cfg.Storage.TempDir = filepath.Join(dir, "storage", "tmp")
	cfg.Storage.ArchiveDir = filepath.Join(dir, "storage", "archive")
	cfg.Auth.JwtSecret = "0123456789abcdef0123456789abcdef"
	cfg.Auth.AdminUsername = "admin"
	cfg.Auth.AdminPassword = "Xrepo@123456"
	// 免登录要求监听回环地址。
	cfg.Server.Host = "127.0.0.1"
	cfg.Auth.LocalNoAuth = true
	cfg.Runtime.Driver = "none"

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
	NewHandler(container).Register(engine.Group("/api/v1"))

	// 不带任何 Authorization 头访问受保护接口。
	request := httptest.NewRequest(http.MethodGet, "/api/v1/auth/profile", nil)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("免登录模式应直接返回身份，实际 %d: %s", recorder.Code, recorder.Body.String())
	}

	var body map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &body)
	data, _ := body["data"].(map[string]any)
	if data["username"] != "admin" {
		t.Fatalf("应返回本机管理员身份: %v", data["username"])
	}
	if data["role"] != "admin" {
		t.Fatalf("应以管理员身份访问: %v", data["role"])
	}

	// 管理接口也应可访问（验证角色注入生效）。
	request = httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("免登录模式应可访问管理接口，实际 %d", recorder.Code)
	}
}

// TestLocalNoAuthDisabledRequiresToken 验证关闭免登录时仍要求令牌。
func TestLocalNoAuthDisabledRequiresToken(t *testing.T) {
	env := newTestEnv(t)

	request := httptest.NewRequest(http.MethodGet, "/api/v1/auth/profile", nil)
	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("未开启免登录时应要求令牌，实际 %d", recorder.Code)
	}
}
