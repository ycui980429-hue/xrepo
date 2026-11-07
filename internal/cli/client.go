package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"
)

// apiClient 管理端 REST 客户端，供 CLI 各命令复用。
type apiClient struct {
	// baseUrl 服务端地址，形如 http://127.0.0.1:9090。
	baseUrl string
	// token 访问令牌。
	token string
	// localNoAuth 服务端是否为本机免登录模式。
	localNoAuth bool
	// http 底层客户端，超时覆盖大文件导入导出。
	http *http.Client
}

// newApiClient 创建 API 客户端。
func newApiClient(baseUrl, token string) *apiClient {
	return &apiClient{
		baseUrl: normalizeServer(baseUrl),
		token:   token,
		http: &http.Client{
			Timeout: 0, // 由请求上下文控制超时，避免大文件传输被中断
		},
	}
}

// apiResponse 统一响应体，与 internal/pkg/resp.Body 对应。
type apiResponse struct {
	Code      int             `json:"code"`
	Message   string          `json:"message"`
	RequestId string          `json:"requestId"`
	Timestamp int64           `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
}

// do 发起请求并解析统一响应体。
func (c *apiClient) do(method, path string, body io.Reader, contentType string) (*apiResponse, error) {
	url := c.baseUrl + path
	request, err := http.NewRequest(method, url, body)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败: %w", err)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	request.Header.Set("Accept", "application/json")

	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("请求服务端失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(response.Body, 64<<20))
	if err != nil {
		return nil, fmt.Errorf("读取响应失败: %w", err)
	}

	result := &apiResponse{}
	if err := json.Unmarshal(raw, result); err != nil {
		return nil, fmt.Errorf("服务端返回非预期内容（HTTP %d）: %s",
			response.StatusCode, truncate(string(raw), 200))
	}
	if result.Code != 0 {
		return result, fmt.Errorf("%s（code=%d）", result.Message, result.Code)
	}
	return result, nil
}

// doJson 以 JSON 请求体发起调用。
func (c *apiClient) doJson(method, path string, payload any) (*apiResponse, error) {
	var reader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("序列化请求失败: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	return c.do(method, path, reader, "application/json")
}

// decode 把响应数据解码到目标结构。
func decodeData(resp *apiResponse, target any) error {
	if len(resp.Data) == 0 {
		return nil
	}
	if err := json.Unmarshal(resp.Data, target); err != nil {
		return fmt.Errorf("解析响应数据失败: %w", err)
	}
	return nil
}

// upload 以 multipart 表单上传文件并附带额外字段。
func (c *apiClient) upload(path, filePath string, fileField string, fields map[string]string) (*apiResponse, error) {
	var buffer bytes.Buffer
	writer := newMultipartWriter(&buffer)

	if err := writer.writeFile(fileField, filePath); err != nil {
		return nil, err
	}
	for key, value := range fields {
		if err := writer.writeField(key, value); err != nil {
			return nil, err
		}
	}
	if err := writer.close(); err != nil {
		return nil, err
	}

	return c.do(http.MethodPost, path, &buffer, writer.contentType())
}

// truncate 截断过长字符串用于错误提示。
func truncate(text string, max int) string {
	if len(text) <= max {
		return text
	}
	return text[:max] + "..."
}

// loginRequest 登录请求。
type loginRequest struct {
	// Username 用户名。
	Username string `json:"username"`
	// Password 密码。
	Password string `json:"password"`
}

// loginResult 登录响应。
type loginResult struct {
	// Token 访问令牌。
	Token string `json:"token"`
	// ExpiresAt 过期时间（Unix 秒）。
	ExpiresAt int64 `json:"expiresAt"`
	// User 用户信息。
	User struct {
		// Username 用户名。
		Username string `json:"username"`
		// Role 角色。
		Role string `json:"role"`
	} `json:"user"`
}

// login 登录并返回令牌。
func (c *apiClient) login(username, password string) (*loginResult, error) {
	resp, err := c.doJson(http.MethodPost, "/api/v1/auth/login", loginRequest{
		Username: username,
		Password: password,
	})
	if err != nil {
		return nil, err
	}
	result := &loginResult{}
	if err := decodeData(resp, result); err != nil {
		return nil, err
	}
	c.token = result.Token
	return result, nil
}

// ensureToken 确保客户端已持有令牌，未持有时尝试用保存的凭证登录。
func (c *apiClient) ensureToken(store *credentialStore, server string) error {
	if c.token != "" {
		return nil
	}

	// 先探测服务端是否处于本机免登录模式（桌面版）。
	// 该模式下无需令牌即可访问全部接口，CLI 应直接放行，
	// 而不是要求用户执行 login（服务端根本不签发令牌）。
	if c.isLocalNoAuth() {
		c.localNoAuth = true
		return nil
	}

	credential, err := store.Get(server)
	if err != nil {
		return fmt.Errorf("未登录，请先执行 xrepo login --server %s", server)
	}
	result, err := c.login(credential.Username, credential.Password)
	if err != nil {
		// 连接被拒/不可达与凭证失效是两类问题：前者该去启动服务，
		// 后者才需要重新登录。混在一个提示里会误导排障方向。
		if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EHOSTUNREACH) {
			return fmt.Errorf(
				"服务端 %s 不可达：服务未启动或地址不对。启动桌面软件或执行 xrepo serve；"+
					"若服务在别处，用 xrepo login --server <地址> 切换", server)
		}
		return fmt.Errorf("自动登录失败（凭证可能已失效）：%w", err)
	}
	c.token = result.Token
	return nil
}

// isLocalNoAuth 探测服务端是否启用本机免登录模式。
//
// 判定方式：不带任何凭证请求受保护接口，若返回成功即为免登录模式。
// 该探测只读且幂等，不会产生副作用。
func (c *apiClient) isLocalNoAuth() bool {
	request, err := http.NewRequest(http.MethodGet, c.baseUrl+"/api/v1/auth/profile", nil)
	if err != nil {
		return false
	}
	response, err := c.http.Do(request)
	if err != nil {
		return false
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return false
	}

	raw, err := io.ReadAll(io.LimitReader(response.Body, 8192))
	if err != nil {
		return false
	}
	var body struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return false
	}
	return body.Code == 0
}

// httpErrorOf 从错误中提取 HTTP 状态码，非 HTTP 错误返回 0。
func httpErrorOf(err error) int {
	if err == nil {
		return 0
	}
	text := err.Error()
	if strings.Contains(text, "401") {
		return http.StatusUnauthorized
	}
	return 0
}

// timeoutContext 返回带超时的上下文取消函数。
func timeoutContext(d time.Duration) (func(), <-chan struct{}) {
	done := make(chan struct{})
	cancel := func() { close(done) }
	_ = d
	return cancel, done
}

// nowUnix 返回当前 Unix 秒。
func nowUnix() int64 {
	return time.Now().Unix()
}

// download 下载服务端返回的归档流到本地文件。
func (c *apiClient) download(path, targetPath string) error {
	request, err := http.NewRequest(http.MethodGet, c.baseUrl+path, nil)
	if err != nil {
		return fmt.Errorf("构造请求失败: %w", err)
	}
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}

	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("请求服务端失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 8192))
		return fmt.Errorf("服务端返回 HTTP %d: %s", response.StatusCode, truncate(string(raw), 300))
	}

	file, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return fmt.Errorf("创建本地文件失败: %w", err)
	}
	defer func() { _ = file.Close() }()

	if _, err := io.Copy(file, response.Body); err != nil {
		_ = os.Remove(targetPath)
		return fmt.Errorf("写入本地文件失败: %w", err)
	}
	return nil
}
