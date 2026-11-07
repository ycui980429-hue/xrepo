package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Engine API 版本前缀。
//
// 说明：使用固定版本 v1.43（Docker 20.10+），该版本在麒麟/统信自带的
// docker-ce 20.10 与 podman 4.x 上均可用，避免因服务端版本过低而失败。
const apiPrefix = "/v1.43"

// DefaultEndpoints 默认探测的 socket 路径，按优先级排列。
//
// 覆盖三种常见部署：
//   - Docker 标准路径 /var/run/docker.sock；
//   - Docker Desktop / 用户级安装；
//   - Podman 的兼容 socket（podman-docker 或 podman.socket）。
var DefaultEndpoints = []string{
	"unix:///var/run/docker.sock",
	"unix:///run/podman/podman.sock",
	"unix:///var/run/podman/podman.sock",
}

// hostCandidate 环境变量中的 socket 候选。
const envDockerHost = "DOCKER_HOST"

// DockerDriver 基于 Docker Engine REST API 的驱动实现。
type DockerDriver struct {
	// client HTTP 客户端，底层连接按端点选择 unix socket 或 TCP。
	client *http.Client
	// baseUrl 基础地址，unix socket 时固定为 http://docker。
	baseUrl string
	// endpoint 实际使用的端点。
	endpoint string
	// requestTimeout 单次请求超时。
	requestTimeout time.Duration
	// allowDiskLimit 是否允许下发磁盘配额。
	allowDiskLimit bool
	// info 运行时信息缓存，避免每次请求都探测。
	info *RuntimeInfo
}

// NewDockerDriver 创建 Docker 驱动；端点留空时按默认路径探测。
func NewDockerDriver(options Options) *DockerDriver {
	endpoint := strings.TrimSpace(options.Endpoint)
	if endpoint == "" {
		endpoint = detectEndpoint()
	}

	timeout := options.RequestTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	driver := &DockerDriver{
		requestTimeout: timeout,
		allowDiskLimit: options.AllowDiskLimit,
		endpoint:       endpoint,
	}

	transport := &http.Transport{
		// 容器日志与统计为流式响应，禁用压缩避免解码开销。
		DisableCompression:  true,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
	}

	switch {
	case strings.HasPrefix(endpoint, "unix://"):
		socketPath := strings.TrimPrefix(endpoint, "unix://")
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			dialer := &net.Dialer{Timeout: timeout}
			return dialer.DialContext(ctx, "unix", socketPath)
		}
		driver.baseUrl = "http://docker"
	case strings.HasPrefix(endpoint, "tcp://"):
		driver.baseUrl = "http://" + strings.TrimPrefix(endpoint, "tcp://")
	case strings.HasPrefix(endpoint, "http://"), strings.HasPrefix(endpoint, "https://"):
		driver.baseUrl = strings.TrimSuffix(endpoint, "/")
	default:
		// 裸路径（如 /var/run/docker.sock）按 unix socket 处理。
		socketPath := endpoint
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			dialer := &net.Dialer{Timeout: timeout}
			return dialer.DialContext(ctx, "unix", socketPath)
		}
		driver.baseUrl = "http://docker"
	}

	driver.client = &http.Client{Transport: transport}
	return driver
}

// detectEndpoint 按默认路径与 DOCKER_HOST 探测可用端点。
func detectEndpoint() string {
	if value := strings.TrimSpace(os.Getenv(envDockerHost)); value != "" {
		return value
	}
	for _, candidate := range DefaultEndpoints {
		socketPath := strings.TrimPrefix(candidate, "unix://")
		if info, err := os.Stat(socketPath); err == nil && info.Mode()&os.ModeSocket != 0 {
			return candidate
		}
	}
	// 未探测到真实 socket 时返回首个默认值，让后续调用给出明确的连接错误。
	return DefaultEndpoints[0]
}

// Endpoint 返回当前使用的端点。
func (d *DockerDriver) Endpoint() string {
	return d.endpoint
}

// Name 返回驱动名称。
func (d *DockerDriver) Name() string {
	return "docker"
}

// request 构造并执行 Engine API 请求。
//
// 参数：
//   - method HTTP 方法；
//   - path API 路径（不含版本前缀）；
//   - query 查询参数，可为 nil；
//   - body 请求体，可为 nil；
//   - timeout 覆盖默认超时，0 表示使用默认值。
func (d *DockerDriver) request(ctx context.Context, method, path string, query url.Values,
	body io.Reader, timeout time.Duration) (*http.Response, error) {

	fullUrl := d.baseUrl + apiPrefix + path
	if len(query) > 0 {
		fullUrl += "?" + query.Encode()
	}

	request, err := http.NewRequestWithContext(ctx, method, fullUrl, body)
	if err != nil {
		return nil, fmt.Errorf("构造运行时请求失败: %w", err)
	}
	// unix socket 场景 Host 头无实际意义，但部分代理会校验，显式设置避免异常。
	request.Host = "docker"
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	wait := timeout
	if wait <= 0 {
		wait = d.requestTimeout
	}
	requestCtx, cancel := context.WithTimeout(ctx, wait)
	_ = cancel // 由 http.Client 的响应关闭解除，超时后连接会被回收

	return d.client.Do(request.WithContext(requestCtx))
}

// Ping 探测运行时可用性。
func (d *DockerDriver) Ping(ctx context.Context) error {
	response, err := d.request(ctx, http.MethodGet, "/_ping", nil, nil, 0)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNotAvailable, err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		detail := readErrorBody(response)
		return fmt.Errorf("%w: HTTP %d %s", ErrNotAvailable, response.StatusCode, detail)
	}
	return nil
}

// Info 返回运行时环境信息，含磁盘配额支持能力探测。
func (d *DockerDriver) Info(ctx context.Context) (*RuntimeInfo, error) {
	response, err := d.request(ctx, http.MethodGet, "/info", nil, nil, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotAvailable, err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: HTTP %d", ErrNotAvailable, response.StatusCode)
	}

	// 只解析需要的字段，避免绑定完整的 Engine Info 结构。
	var payload struct {
		ServerVersion     string     `json:"ServerVersion"`
		ApiVersion        string     `json:"ApiVersion"`
		OperatingSystem   string     `json:"OperatingSystem"`
		Architecture      string     `json:"Architecture"`
		Ncpu              int        `json:"NCPU"`
		MemTotal          int64      `json:"MemTotal"`
		Driver            string     `json:"Driver"`
		CgroupVersion     string     `json:"CgroupVersion"`
		CgroupDriver      string     `json:"CgroupDriver"`
		DockerRootDir     string     `json:"DockerRootDir"`
		Containers        int        `json:"Containers"`
		ContainersRunning int        `json:"ContainersRunning"`
		DriverStatus      [][]string `json:"DriverStatus"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("解析运行时信息失败: %w", err)
	}

	info := &RuntimeInfo{
		Driver:           d.Name(),
		Version:          payload.ServerVersion,
		ApiVersion:       payload.ApiVersion,
		Os:               payload.OperatingSystem,
		Architecture:     payload.Architecture,
		CgroupVersion:    payload.CgroupVersion,
		CgroupDriver:     payload.CgroupDriver,
		StorageDriver:    payload.Driver,
		Ncpu:             payload.Ncpu,
		TotalMemoryBytes: payload.MemTotal,
		ContainerCount:   payload.Containers,
		RunningCount:     payload.ContainersRunning,
	}

	// DriverStatus 是键值对数组，overlay2 会报告 Backing Filesystem。
	for _, pair := range payload.DriverStatus {
		if len(pair) == 2 && pair[0] == "Backing Filesystem" {
			info.StorageBackingFs = pair[1]
		}
	}

	info.DiskLimitSupported, info.DiskLimitHint = detectDiskLimitSupport(
		payload.Driver, info.StorageBackingFs, d.allowDiskLimit)

	d.info = info
	return info, nil
}

// detectDiskLimitSupport 判断存储驱动是否支持容器可写层配额。
//
// 规则（与 Docker 官方文档一致）：
//   - overlay2 + xfs：需挂载选项含 pquota；
//   - devicemapper：需 direct-lvm 模式（无法从 API 判断，保守视为支持）；
//   - btrfs / zfs：使用子卷配额，支持；
//   - overlay2 + ext4、vfs：不支持。
func detectDiskLimitSupport(storageDriver, backingFs string, allowed bool) (bool, string) {
	if !allowed {
		return false, "配置项 runtime.allowDiskLimit 已关闭"
	}

	switch storageDriver {
	case "overlay2":
		switch strings.ToLower(backingFs) {
		case "xfs":
			return true, ""
		case "":
			return false, "无法确认 overlay2 的后端文件系统，请在宿主机确认 xfs 且挂载含 pquota"
		default:
			return false, fmt.Sprintf(
				"overlay2 后端为 %s，不支持配额；需改用 xfs（挂载选项 prjquota/pquota）", backingFs)
		}
	case "btrfs", "zfs", "devicemapper":
		return true, ""
	case "vfs":
		return false, "vfs 存储驱动不支持配额，建议改用 overlay2 + xfs"
	case "":
		return false, "未获取到存储驱动信息，无法判断是否支持配额"
	default:
		return false, fmt.Sprintf("存储驱动 %s 不支持容器可写层配额", storageDriver)
	}
}

// readErrorBody 读取错误响应体，限制体积避免异常情况下占用过多内存。
func readErrorBody(response *http.Response) string {
	content, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	if err != nil {
		return ""
	}
	// Engine API 错误格式为 {"message":"..."}，优先提取 message。
	var payload struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(content, &payload); err == nil && payload.Message != "" {
		return payload.Message
	}
	return strings.TrimSpace(string(content))
}

// apiError 归一化 Engine API 错误。
//
// 说明：Engine 用 HTTP 状态码表达语义，这里映射为驱动层错误，
// 使上层无需理解 404/409 的差异。
func apiError(status int, detail string) error {
	switch status {
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrNotFound, detail)
	case http.StatusConflict:
		return fmt.Errorf("%w: %s", ErrNameConflict, detail)
	case http.StatusNotImplemented:
		return fmt.Errorf("%w: 运行时未实现该能力（%s）", ErrDiskLimitUnsupported, detail)
	case http.StatusBadRequest:
		// 400 常见于存储驱动不支持配额，按提示语区分。
		if strings.Contains(strings.ToLower(detail), "quota") ||
			strings.Contains(detail, "storage-opt") {
			return fmt.Errorf("%w: %s", ErrDiskLimitUnsupported, detail)
		}
		return fmt.Errorf("运行时拒绝了请求: %s", detail)
	default:
		return fmt.Errorf("运行时返回 HTTP %d: %s", status, detail)
	}
}

// isConnectionError 判断是否为连接类错误，用于给出「运行时不可用」的明确提示。
func isConnectionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "connect") || strings.Contains(text, "no such file") ||
		strings.Contains(text, "connection refused") || strings.Contains(text, "dial unix")
}
