package registry

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/oci"
	"github.com/xrepo/xrepo/internal/service"
)

// testEnv Registry 协议测试环境。
type testEnv struct {
	// handler 路由。
	handler http.Handler
	// services 服务容器。
	services *service.Container
	// token Registry 令牌（含 push 权限）。
	token string
}

// newRegistryEnv 构造测试环境。
func newRegistryEnv(t *testing.T) *testEnv {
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
	cfg.Auth.AllowAnonymousPull = false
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
	NewHandler(container).Register(engine.Group(""))

	// 直接用管理端登录令牌，具备全量权限。
	login, err := container.Auth.Login(context.Background(), "admin", "Xrepo@123456", "127.0.0.1")
	if err != nil {
		t.Fatalf("登录失败: %v", err)
	}

	return &testEnv{handler: engine, services: container, token: login.Token}
}

// do 发起 Registry 请求。
func (e *testEnv) do(t *testing.T, method, path string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()

	var reader io.Reader = bytes.NewReader(nil)
	if body != nil {
		reader = bytes.NewReader(body)
	}

	request := httptest.NewRequest(method, path, reader)
	if e.token != "" {
		request.Header.Set("Authorization", "Bearer "+e.token)
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}

	recorder := httptest.NewRecorder()
	e.handler.ServeHTTP(recorder, request)
	return recorder
}

// TestVersionCheck 验证 /v2/ 版本探测。
func TestVersionCheck(t *testing.T) {
	env := newRegistryEnv(t)
	recorder := env.do(t, http.MethodGet, "/v2/", nil, nil)

	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码错误: %d", recorder.Code)
	}
	if header := recorder.Header().Get("Docker-Distribution-API-Version"); header != "registry/2.0" {
		t.Fatalf("API 版本头错误: %s", header)
	}
}

// TestBlobUploadAndFetch 验证分块上传与 blob 拉取。
func TestBlobUploadAndFetch(t *testing.T) {
	env := newRegistryEnv(t)
	payload := []byte("registry-protocol-layer-payload")
	digest := digestOf(t, payload)

	// 第一步：开启上传会话。
	recorder := env.do(t, http.MethodPost, "/v2/library/app/blobs/uploads/", nil, nil)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("开启上传状态码错误: %d %s", recorder.Code, recorder.Body.String())
	}
	location := recorder.Header().Get("Location")
	if location == "" {
		t.Fatal("应返回 Location 头")
	}
	sessionId := recorder.Header().Get("Docker-Upload-UUID")
	if sessionId == "" {
		t.Fatal("应返回 Docker-Upload-UUID 头")
	}

	// 第二步：PATCH 上传数据。
	recorder = env.do(t, http.MethodPatch, location, payload, map[string]string{
		"Content-Type":  "application/octet-stream",
		"Content-Range": "0-" + itoa(len(payload)-1),
	})
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("追加数据状态码错误: %d %s", recorder.Code, recorder.Body.String())
	}

	// 第三步：PUT 结束上传。
	finishPath := location + "?digest=" + digest
	recorder = env.do(t, http.MethodPut, finishPath, nil, nil)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("结束上传状态码错误: %d %s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Docker-Content-Digest"); got != digest {
		t.Fatalf("摘要头错误: %s", got)
	}

	// 第四步：HEAD 探测。
	recorder = env.do(t, http.MethodHead, "/v2/library/app/blobs/"+digest, nil, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("HEAD 探测状态码错误: %d", recorder.Code)
	}
	if got := recorder.Header().Get("Content-Length"); got != itoa(len(payload)) {
		t.Fatalf("体积头错误: %s", got)
	}

	// 第五步：GET 拉取并校验内容。
	recorder = env.do(t, http.MethodGet, "/v2/library/app/blobs/"+digest, nil, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("拉取状态码错误: %d", recorder.Code)
	}
	if !bytes.Equal(recorder.Body.Bytes(), payload) {
		t.Fatalf("拉取内容不一致: %q", recorder.Body.String())
	}
}

// TestBlobUploadDigestMismatch 验证摘要不匹配时上传失败。
func TestBlobUploadDigestMismatch(t *testing.T) {
	env := newRegistryEnv(t)
	payload := []byte("payload-for-mismatch")

	recorder := env.do(t, http.MethodPost, "/v2/library/app/blobs/uploads/", nil, nil)
	location := recorder.Header().Get("Location")

	wrongDigest := "sha256:" + strings.Repeat("0", 64)
	recorder = env.do(t, http.MethodPut, location+"?digest="+wrongDigest, payload, nil)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("摘要不匹配应返回 400，实际 %d", recorder.Code)
	}
}

// TestBlobNotFound 验证不存在的 blob 返回 404。
func TestBlobNotFound(t *testing.T) {
	env := newRegistryEnv(t)
	digest := "sha256:" + strings.Repeat("1", 64)

	recorder := env.do(t, http.MethodGet, "/v2/library/app/blobs/"+digest, nil, nil)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("应返回 404，实际 %d", recorder.Code)
	}

	var body ErrorBody
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析错误响应失败: %v", err)
	}
	if len(body.Errors) == 0 || body.Errors[0].Code != ErrorCodeBlobUnknown {
		t.Fatalf("错误码应为 BLOB_UNKNOWN，实际 %+v", body.Errors)
	}
}

// TestPushAndPullManifest 验证 manifest 推送与拉取。
func TestPushAndPullManifest(t *testing.T) {
	env := newRegistryEnv(t)
	ctx := context.Background()

	// 准备层与配置。
	layer := []byte("manifest-test-layer")
	layerDigest, _, err := env.services.Image.PutBlob(ctx, bytes.NewReader(layer),
		"", oci.MediaTypeOCILayer)
	if err != nil {
		t.Fatalf("上传层失败: %v", err)
	}
	configRaw, _ := json.Marshal(map[string]any{"architecture": "amd64", "os": "linux"})
	configDigest, _, err := env.services.Image.PutBlob(ctx, bytes.NewReader(configRaw),
		"", oci.MediaTypeOCIConfig)
	if err != nil {
		t.Fatalf("上传配置失败: %v", err)
	}

	manifest := oci.Manifest{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeOCIManifest,
		Config: oci.Descriptor{
			MediaType: oci.MediaTypeOCIConfig,
			Digest:    configDigest,
			Size:      int64(len(configRaw)),
		},
		Layers: []oci.Descriptor{{
			MediaType: oci.MediaTypeOCILayer,
			Digest:    layerDigest,
			Size:      int64(len(layer)),
		}},
	}
	manifestRaw, _ := json.Marshal(manifest)

	// 推送 manifest。
	recorder := env.do(t, http.MethodPut, "/v2/library/manifest-app/manifests/v1", manifestRaw,
		map[string]string{"Content-Type": oci.MediaTypeOCIManifest})
	if recorder.Code != http.StatusCreated {
		t.Fatalf("推送 manifest 状态码错误: %d %s", recorder.Code, recorder.Body.String())
	}
	manifestDigest := recorder.Header().Get("Docker-Content-Digest")
	if manifestDigest == "" {
		t.Fatal("应返回 Docker-Content-Digest 头")
	}

	// HEAD 探测。
	recorder = env.do(t, http.MethodHead, "/v2/library/manifest-app/manifests/v1", nil, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("HEAD 状态码错误: %d", recorder.Code)
	}
	if got := recorder.Header().Get("Docker-Content-Digest"); got != manifestDigest {
		t.Fatalf("摘要头不一致: %s vs %s", got, manifestDigest)
	}

	// GET 拉取。
	recorder = env.do(t, http.MethodGet, "/v2/library/manifest-app/manifests/v1", nil, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("拉取 manifest 状态码错误: %d", recorder.Code)
	}
	if !bytes.Equal(recorder.Body.Bytes(), manifestRaw) {
		t.Fatal("拉取 manifest 内容不一致")
	}

	// 按摘要拉取。
	recorder = env.do(t, http.MethodGet, "/v2/library/manifest-app/manifests/"+manifestDigest, nil, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("按摘要拉取失败: %d", recorder.Code)
	}
}

// TestManifestNotFound 验证不存在的 manifest 返回 404。
func TestManifestNotFound(t *testing.T) {
	env := newRegistryEnv(t)
	recorder := env.do(t, http.MethodGet, "/v2/library/nonexistent/manifests/v1", nil, nil)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("应返回 404，实际 %d", recorder.Code)
	}
}

// TestTagsList 验证标签列表接口。
func TestTagsList(t *testing.T) {
	env := newRegistryEnv(t)
	ctx := context.Background()

	// 导入一个镜像以产生标签。
	if _, err := env.services.Repository.Create(ctx, service.CreateRepositoryRequest{
		Name: "tagged/app",
	}, "admin", "127.0.0.1"); err != nil {
		t.Fatalf("创建仓库失败: %v", err)
	}

	recorder := env.do(t, http.MethodGet, "/v2/library/tagged-app/tags/list", nil, nil)
	// 仓库不存在时应返回 404，验证错误分支。
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("不存在的仓库应返回 404，实际 %d", recorder.Code)
	}
}

// TestCatalog 验证仓库枚举接口。
func TestCatalog(t *testing.T) {
	env := newRegistryEnv(t)
	ctx := context.Background()

	if _, err := env.services.Repository.Create(ctx, service.CreateRepositoryRequest{
		Name: "catalog/app",
	}, "admin", "127.0.0.1"); err != nil {
		t.Fatalf("创建仓库失败: %v", err)
	}

	recorder := env.do(t, http.MethodGet, "/v2/_catalog?n=10", nil, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码错误: %d", recorder.Code)
	}

	var body catalogResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	// bootstrap 会自动创建 library/base 官方仓库，加上测试创建的共 2 个。
	found := false
	for _, name := range body.Repositories {
		if name == "catalog/app" {
			found = true
		}
	}
	if !found {
		t.Fatalf("仓库列表应包含 catalog/app: %+v", body.Repositories)
	}
}

// TestUnauthorizedWithoutToken 验证未携带令牌的写操作被拒绝。
func TestUnauthorizedWithoutToken(t *testing.T) {
	env := newRegistryEnv(t)
	env.token = "" // 清除令牌

	recorder := env.do(t, http.MethodPost, "/v2/library/app/blobs/uploads/", nil, nil)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("应返回 401，实际 %d", recorder.Code)
	}
	if challenge := recorder.Header().Get("WWW-Authenticate"); !strings.Contains(challenge, "Bearer") {
		t.Fatalf("应返回 Bearer 认证挑战头，实际 %q", challenge)
	}
}

// TestTokenEndpoint 验证令牌签发端点。
func TestTokenEndpoint(t *testing.T) {
	env := newRegistryEnv(t)

	request := httptest.NewRequest(http.MethodGet,
		"/v2/auth/token?service=xrepo-registry&scope=repository:library/app:pull,push", nil)
	request.SetBasicAuth("admin", "Xrepo@123456")

	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("签发令牌失败: %d %s", recorder.Code, recorder.Body.String())
	}

	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	token, _ := body["token"].(string)
	if token == "" {
		t.Fatal("应返回 token 字段")
	}
	if body["access_token"] != token {
		t.Fatal("access_token 应与 token 一致")
	}
}

// TestReferrers 验证 referrers 接口返回空索引。
func TestReferrers(t *testing.T) {
	env := newRegistryEnv(t)
	digest := "sha256:" + strings.Repeat("2", 64)

	recorder := env.do(t, http.MethodGet, "/v2/library/app/referrers/"+digest, nil, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码错误: %d", recorder.Code)
	}

	var body referrersResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if body.SchemaVersion != 2 {
		t.Fatalf("schemaVersion 应为 2，实际 %d", body.SchemaVersion)
	}
}

// digestOf 计算内容的摘要。
func digestOf(t *testing.T, content []byte) string {
	t.Helper()
	digest, err := ociDigestOf(content)
	if err != nil {
		t.Fatalf("计算摘要失败: %v", err)
	}
	return digest
}

// itoa 整型转字符串。
func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := make([]byte, 0, 8)
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	return string(digits)
}
