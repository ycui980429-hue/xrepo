//go:build darwin && cgo

package vm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xrepo/xrepo/internal/netforward"
	"github.com/xrepo/xrepo/internal/pkg/logx"
	"github.com/xrepo/xrepo/internal/runtime"
)

// vmAgentUsername VM 内引擎的管理员账号（initramfs 打包时写入引擎配置）。
const vmAgentUsername = "agent"

// vsockPlaceholderHost vsock 通道下的占位主机名。
//
// HTTP 客户端按 URL 发起请求，但拨号由自定义 DialContext 完成
// （vsock 直连，addr 参数被忽略），主机名只为满足 URL 格式。
const vsockPlaceholderHost = "http://vsock.internal"

// vmDriver 把宿主机的容器操作代理到 VM 内引擎。
//
// 工作方式（与 Docker Desktop 的 sock 代理思路一致，只是通道换成了
// 虚拟机监控器直连）：VM 内运行着与宿主机同一套 xrepo 引擎，
// 宿主机的 Driver 把容器操作转发到 VM 的 HTTP API，
// 镜像则通过宿主机仓库的导出接口流入 VM。
//
// 通道：vsock 优先（虚拟机监控器直连，不依赖 IP——macOS 26+ 的
// vmnet NAT 已不再提供宿主侧组网），IP 直连回退（老版 macOS）。
//
// 鉴权：VM 引擎不走免登录（它必须监听 0.0.0.0 才能被宿主机访问，
// 而免登录模式强制回环地址），因此驱动用 agent 凭证登录一次、
// 缓存 JWT，401 时自动重登。
type vmDriver struct {
	// manager VM 管理器。
	manager *Manager
	// client HTTP 客户端（自定义拨号：vsock 优先，IP 回退）。
	client *http.Client
	// authMu 保护 authToken 的并发登录（多个容器操作可能并行）。
	authMu sync.Mutex
	// authToken 已缓存的 VM 引擎 JWT。
	authToken string
	// imageTransport 从宿主机仓库导出镜像的函数。
	imageTransport imageTransportFunc
	// publishers 宿主侧端口发布状态。
	publishers portPublisher
}

// NewDriver 创建 VM 驱动。
//
// 前置条件：VM 资产已就绪（EnsureAssets）。首次调用容器操作时
// 会自动启动 VM（冷启动约 10~30 秒，之后复用）。
func NewDriver(manager *Manager) runtime.Driver {
	// 拨号策略：vsock 优先，IP 回退。
	//
	// 为什么 vsock 是主通道：macOS 26 起 vmnet NAT 不再提供宿主侧
	// 组网（实测 VM 运行期间宿主机没有任何对应网络接口与路由），
	// IP 直连通道在这些系统上必然失败；vsock 由虚拟机监控器直通，
	// 与 Docker Desktop 的 VM 通道同级可靠。
	dialContext := func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, vsockErr := manager.DialVsock(uint32(manager.AgentPort()))
		if conn != nil {
			return &safeVsockConn{Conn: conn}, nil
		}
		// 诊断输出：vsock 失败原因在排障时极有价值（如对端未监听）。
		fmt.Fprintf(os.Stderr, "xrepo: vsock 拨号失败（回退 IP 通道）: %v\n", vsockErr)
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, addr)
	}

	return &vmDriver{
		manager: manager,
		client: &http.Client{
			Timeout: 0,
			Transport: &http.Transport{
				DialContext:           dialContext,
				ResponseHeaderTimeout: 10 * time.Minute,
				// 禁用连接复用：vz 的 VirtioSocketConnection 在池化
				// 连接跨越 VM 生命周期事件（重启/销毁）时读取会空指针
				// 崩溃（库内缺陷）。每请求一条新连接，用完即关，
				// 代价是每次请求多一次 vsock 握手（本机直连，毫秒级）。
				DisableKeepAlives: true,
			},
		},
	}
}

// Factory 构造 VM 驱动的工厂函数，签名与 runtime.Options.NativeFactory 一致。
//
// 参数 rootDir 被 VM 包忽略：VM 的引擎工作目录在 VM 内部（tmpfs），
// 宿主机侧只关心资产目录。这里为满足接口签名保留参数。
func (m *Manager) Factory() func(rootDir string) runtime.Driver {
	return func(rootDir string) runtime.Driver {
		return NewDriver(m)
	}
}

// Name 返回驱动名称。
func (d *vmDriver) Name() string {
	return "vm"
}

// ensureRunning 确保 VM 与通道就绪，返回 VM 引擎基地址。
//
// 资产准备（下载内核/打包 initramfs）放在这里而不是初始化时：
// 让「不用容器的用户」完全不产生下载流量，用时才准备。
// VM 就绪后立即登录一次，后续请求直接用缓存的 JWT。
//
// 基地址三种形态：IP 直达（老版 macOS）、vsock 占位地址
// （macOS 26+，拨号由自定义 DialContext 完成）、都不可用时报错。
func (d *vmDriver) ensureRunning(ctx context.Context) (string, error) {
	if !d.manager.Running() {
		assetsReady, err := d.manager.PrepareAssets(ctx)
		if err != nil {
			return "", fmt.Errorf("准备 VM 资产失败: %w", err)
		}
		_ = assetsReady
		if err := d.manager.Start(ctx); err != nil {
			return "", err
		}
	}

	baseURL := d.manager.AgentURL()
	if baseURL == "" && d.manager.HasVsock() {
		// 无宿主可达 IP（macOS 26+）：占位主机名 + vsock 拨号。
		baseURL = fmt.Sprintf("%s:%d", vsockPlaceholderHost, d.manager.AgentPort())
	}
	if baseURL == "" {
		return "", fmt.Errorf("VM 引擎地址未知（既无 IP 也无 vsock 通道），VM 可能未就绪")
	}

	if d.currentToken() == "" {
		if _, err := d.login(ctx, baseURL); err != nil {
			return "", err
		}
	}
	return baseURL, nil
}

// request 向 VM 引擎发起请求。
//
// 自动携带已缓存的 JWT；令牌失效（401）时重新登录并重试一次。
func (d *vmDriver) request(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	url, err := d.ensureRunning(ctx)
	if err != nil {
		return 0, nil, err
	}

	status, content, err := d.authorizedRequest(ctx, method, url+path, body)
	if err != nil {
		// 传输层错误重试一次：vsock 连接可能在 VM 重启窗口建立失败，
		// 新连接通常立即成功。
		if ctx.Err() == nil {
			time.Sleep(500 * time.Millisecond)
			status, content, err = d.authorizedRequest(ctx, method, url+path, body)
		}
		if err != nil {
			return 0, nil, err
		}
	}
	if status != http.StatusUnauthorized {
		return status, content, nil
	}

	// 令牌可能已过期：强制重登后重试一次。
	if _, err := d.login(ctx, url); err != nil {
		return status, content, nil
	}
	return d.authorizedRequest(ctx, method, url+path, body)
}

// authorizedRequest 携带当前令牌发起一次请求。
func (d *vmDriver) authorizedRequest(ctx context.Context, method, fullURL string, body []byte) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Authorization", "Bearer "+d.currentToken())

	response, err := d.client.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("连接 VM 引擎失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	content, err := io.ReadAll(io.LimitReader(response.Body, 32<<20))
	if err != nil {
		return response.StatusCode, nil, err
	}
	return response.StatusCode, content, nil
}

// login 登录 VM 内引擎，返回并缓存 JWT。
//
// 凭证为 agent / AgentToken()：与 initramfs 打包时写入引擎配置的
// 管理员密码同源（见 buildInitramfs），两端一致才能换取令牌。
func (d *vmDriver) login(ctx context.Context, baseURL string) (string, error) {
	d.authMu.Lock()
	defer d.authMu.Unlock()

	payload, err := json.Marshal(map[string]string{
		"username": vmAgentUsername,
		"password": d.manager.AgentToken(),
	})
	if err != nil {
		return "", err
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		baseURL+"/api/v1/auth/login", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/json")

	response, err := d.client.Do(request)
	if err != nil {
		return "", fmt.Errorf("登录 VM 引擎失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	content, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("登录 VM 引擎返回 HTTP %d: %s", response.StatusCode, string(content))
	}

	var body struct {
		Code int `json:"code"`
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(content, &body); err != nil {
		return "", fmt.Errorf("解析登录响应失败: %w", err)
	}
	if body.Code != 0 || body.Data.Token == "" {
		return "", fmt.Errorf("登录 VM 引擎被拒绝: %s", string(content))
	}

	d.authToken = body.Data.Token
	return d.authToken, nil
}

// currentToken 返回已缓存的令牌（未登录时为空，由调用方触发登录）。
func (d *vmDriver) currentToken() string {
	d.authMu.Lock()
	defer d.authMu.Unlock()
	return d.authToken
}

// ExecContainer 把 exec 请求转发给 VM 内引擎（docker exec 语义）。
func (d *vmDriver) ExecContainer(ctx context.Context, idOrName string,
	command []string, user, workdir string, env []string) (string, int, error) {
	payload := map[string]any{
		"command": command, "user": user, "workdir": workdir, "env": env,
	}
	status, content, err := d.request(ctx, http.MethodPost,
		"/api/v1/containers/"+idOrName+"/exec", mustJSON(payload))
	if err != nil {
		return "", -1, fmt.Errorf("exec 请求失败: %w", err)
	}
	if status != http.StatusOK {
		return "", -1, fmt.Errorf("exec 返回 HTTP %d: %s", status, string(content))
	}
	var data struct {
		Data struct {
			Output   string `json:"output"`
			ExitCode int    `json:"exitCode"`
		} `json:"data"`
	}
	if err := json.Unmarshal(content, &data); err != nil {
		return "", -1, err
	}
	return data.Data.Output, data.Data.ExitCode, nil
}

// RenameContainer 把重命名请求转发给 VM 内引擎。
func (d *vmDriver) RenameContainer(ctx context.Context, idOrName, newName string) error {
	status, content, err := d.request(ctx, http.MethodPost,
		"/api/v1/containers/"+idOrName+"/rename", mustJSON(map[string]string{"newName": newName}))
	if err != nil {
		return fmt.Errorf("rename 请求失败: %w", err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("rename 返回 HTTP %d: %s", status, string(content))
	}
	return nil
}

// Ping 探测 VM 容器能力。
//
// 语义：macOS 上自研引擎跑在 Linux 虚拟机里（与 Docker Desktop 同构），
// 宿主机不是 Linux 是预期行为。这里检查的是「能否启动 VM」而非
// 「宿主机是否为 Linux」——之前的实现错误地复用了 native 引擎的
// 平台检查，导致 macOS 上永远报「不支持」。
func (d *vmDriver) Ping(ctx context.Context) error {
	// 资产目录存在即可（首次部署容器时自动下载）。
	assetsDir := AssetsDir(d.manager.dataDir)
	if err := os.MkdirAll(assetsDir, 0o750); err != nil {
		return fmt.Errorf("VM 资产目录不可写: %w", err)
	}

	// VM 已运行时探测引擎连通性。
	if d.manager.Running() {
		_, _, err := d.request(ctx, http.MethodGet, "/api/v1/healthz", nil)
		if err != nil {
			return fmt.Errorf("VM 引擎不可达: %w", err)
		}
	}
	// VM 未运行时不主动启动（避免 Ping 耗时 30 秒），返回 nil 表示「可启动」。
	return nil
}

// Info 返回 VM 引擎环境信息。
func (d *vmDriver) Info(ctx context.Context) (*runtime.RuntimeInfo, error) {
	status, content, err := d.request(ctx, http.MethodGet, "/api/v1/runtime/info", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("VM 引擎返回 HTTP %d", status)
	}

	var body struct {
		Data struct {
			Enabled bool                `json:"enabled"`
			Info    runtime.RuntimeInfo `json:"info"`
		} `json:"data"`
	}
	if err := json.Unmarshal(content, &body); err != nil {
		return nil, err
	}
	info := body.Data.Info
	info.Driver = "vm(" + info.Driver + ")"
	return &info, nil
}

// PullImage 在 VM 内确保镜像存在。
//
// 实现：从宿主机仓库导出镜像 tar，再推送到 VM 引擎的导入接口。
// 两次 HTTP 流式传输，不需要落盘（小镜像快，大镜像也只占内存管道缓冲）。
func (d *vmDriver) PullImage(ctx context.Context, image string, authHeader string) (string, error) {
	vmURL, err := d.ensureRunning(ctx)
	if err != nil {
		return "", err
	}

	// 第一步：从宿主机仓库导出。
	repository, tag := splitImageRef(image)
	hostCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()

	// 宿主机导出接口需要令牌；VM 通道由 manager 持有宿主机侧凭证。
	// 这里通过回调拿宿主机导出流——由上层注入（见 SetImageTransport）。
	if d.imageTransport == nil {
		return "", fmt.Errorf("镜像传输未配置")
	}
	archiveData, err := d.imageTransport(hostCtx, repository, tag)
	if err != nil {
		return "", fmt.Errorf("从宿主机导出镜像失败: %w", err)
	}

	// 第二步：导入到 VM。
	//
	// 归档是单向流，401 重试需要重新导出一次（导出是幂等读操作）。
	importURL := vmURL + "/api/v1/images/import?overwrite=true"
	status, importResp, err := d.postStream(ctx, importURL, archiveData)
	if err == errUnauthorized {
		// 令牌过期：重新导出镜像流再试一次。
		if _, loginErr := d.login(ctx, vmURL); loginErr != nil {
			return "", loginErr
		}
		archiveData, err = d.imageTransport(hostCtx, repository, tag)
		if err != nil {
			return "", fmt.Errorf("从宿主机导出镜像失败: %w", err)
		}
		status, importResp, err = d.postStream(ctx, importURL, archiveData)
	}
	if err != nil {
		return "", fmt.Errorf("推送到 VM 失败: %w", err)
	}
	defer func() { _ = importResp.Close() }()

	if status != http.StatusOK {
		content, _ := io.ReadAll(io.LimitReader(importResp, 1<<20))
		return "", fmt.Errorf("VM 导入返回 HTTP %d: %s", status, string(content))
	}

	// 返回镜像 ID（以镜像引用的摘要作占位标识）。
	vmCtx, vmCancel := context.WithTimeout(ctx, 5*time.Minute)
	defer vmCancel()
	_, _, _ = d.request(vmCtx, http.MethodGet,
		"/api/v1/repositories/"+repository+"/tags", nil)
	imageSum := sha256.Sum256([]byte(image))
	return "sha256:" + hex.EncodeToString(imageSum[:16]), nil
}

// errUnauthorized 首次导入返回 401 的信号（触发重登重试）。
var errUnauthorized = errors.New("unauthorized")

// postStream 以 multipart 表单发送流式归档（用于镜像导入）。
//
// 服务端的导入接口按标准文件上传处理（字段名 file），因此这里
// 用 multipart 包装流式内容，边读边写、不落盘。
//
// 返回 401 时以 errUnauthorized 信号交还调用方决定如何重试
// （流的消费方不同，重试策略不同）。
func (d *vmDriver) postStream(ctx context.Context, url string, stream io.ReadCloser) (int, io.ReadCloser, error) {
	defer func() { _ = stream.Close() }()

	// 管道桥接：读端作为请求体，写端由 goroutine 写入 multipart。
	pipeReader, pipeWriter := io.Pipe()
	multipartWriter := multipart.NewWriter(pipeWriter)
	go func() {
		part, err := multipartWriter.CreateFormFile("file", "image.tar")
		if err == nil {
			_, err = io.Copy(part, stream)
		}
		closeErr := multipartWriter.Close()
		if err != nil {
			_ = pipeWriter.CloseWithError(err)
			return
		}
		_ = pipeWriter.CloseWithError(closeErr)
	}()

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, pipeReader)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", multipartWriter.FormDataContentType())
	request.Header.Set("Authorization", "Bearer "+d.currentToken())

	response, err := d.client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	if response.StatusCode == http.StatusUnauthorized {
		_ = response.Body.Close()
		return response.StatusCode, nil, errUnauthorized
	}
	return response.StatusCode, response.Body, nil
}

// splitImageRef 拆分镜像引用。
func splitImageRef(image string) (string, string) {
	trimmed := image
	if idx := strings.Index(trimmed, "@"); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	if idx := strings.Index(trimmed, "/"); idx > 0 {
		first := trimmed[:idx]
		if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
			trimmed = trimmed[idx+1:]
		}
	}
	lastSlash := strings.LastIndex(trimmed, "/")
	lastColon := strings.LastIndex(trimmed, ":")
	if lastColon > lastSlash && lastColon >= 0 {
		return trimmed[:lastColon], trimmed[lastColon+1:]
	}
	return trimmed, "latest"
}

// 其余方法直接转发到 VM 引擎的标准接口。

// imageTransportFunc 从宿主机仓库导出镜像的函数类型。
type imageTransportFunc = func(ctx context.Context, repository, tag string) (io.ReadCloser, error)

// SetImageTransport 注入镜像传输函数。
//
// 由 service 层实现：调用宿主机导出接口拿到归档流。
// 注入而非直接依赖，避免 vm 包与 service 包循环引用。
func (d *vmDriver) SetImageTransport(fn imageTransportFunc) {
	d.imageTransport = fn
}

// InspectImage 查询 VM 内镜像信息。
func (d *vmDriver) InspectImage(ctx context.Context, image string) (*runtime.ImageInfo, error) {
	repository, tag := splitImageRef(image)
	status, content, err := d.request(ctx, http.MethodGet,
		"/api/v1/repositories/"+repository+"/tags?page=1&pageSize=100", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("VM 引擎返回 HTTP %d", status)
	}

	var body struct {
		Data struct {
			Items []struct {
				Name   string `json:"name"`
				Digest string `json:"digest"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(content, &body); err != nil {
		return nil, err
	}
	for _, item := range body.Data.Items {
		if item.Name == tag {
			return &runtime.ImageInfo{
				RepoTags: []string{image},
				Id:       item.Digest,
			}, nil
		}
	}
	return nil, fmt.Errorf("VM 内不存在镜像 %s", image)
}

// RemoveImage 删除 VM 内镜像标签。
func (d *vmDriver) RemoveImage(ctx context.Context, image string, force bool) error {
	repository, tag := splitImageRef(image)
	status, content, err := d.request(ctx, http.MethodDelete,
		"/api/v1/repositories/"+repository+"/tags/"+tag, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("VM 引擎返回 HTTP %d: %s", status, string(content))
	}
	return nil
}

// CreateContainer 在 VM 内创建容器。
// CreateContainer 在 VM 内创建容器。
//
// 返回值约定为容器名：VM 引擎的全部操作接口按名字寻址（:name），
// 名字全局唯一，作为宿主机侧的 RuntimeId 句柄稳定可用——
// 此前返回 VM 的内部 UUID，导致后续 start/stop 按 UUID 找不到容器。
func (d *vmDriver) CreateContainer(ctx context.Context, spec runtime.ContainerSpec) (string, error) {
	// 卷挂载改写：宿主机目录对 VM 不可见，先同步目录到 VM 引擎，
	// 再把挂载源替换为 VM 内绝对路径。VM 侧路径（引擎自身可访问）
	// 与命名卷原样透传。
	mounts := make([]runtime.VolumeMount, len(spec.Mounts))
	copy(mounts, spec.Mounts)
	for i, mount := range mounts {
		if !filepath.IsAbs(mount.Source) {
			logx.Warn("卷跳过（非绝对路径）", "source", mount.Source)
			continue
		}
		if _, statErr := os.Stat(mount.Source); statErr != nil {
			// 宿主机不存在：按 VM 侧路径处理（同步目录、引擎数据路径等）。
			logx.Warn("卷跳过（宿主路径不存在）", "source", mount.Source, "err", statErr.Error())
			continue
		}
		vmPath, syncErr := d.UploadDir(ctx, mount.Source)
		if syncErr != nil {
			return "", fmt.Errorf("同步卷目录 %s 失败: %w", mount.Source, syncErr)
		}
		logx.Info("卷目录已同步到 VM", "source", mount.Source, "vmPath", vmPath)
		mounts[i].Source = vmPath
	}

	// 网络模式：bridge/default 在 VM 内改写为 host——veth+bridge 网络
	// 是 M2 后续增量，当前 VM 内「host 网络」即容器直接绑在 VM 网络栈上，
	// 配合 vsock 端口转发通道，宿主可以直接访问发布的端口。
	networkMode := spec.NetworkMode
	if networkMode != "host" && networkMode != "none" {
		networkMode = "host"
	}

	ports := make([]map[string]any, 0, len(spec.Ports))
	for _, p := range spec.Ports {
		ports = append(ports, map[string]any{
			"containerPort": p.ContainerPort,
			"hostPort":      p.HostPort,
			"protocol":      p.Protocol,
		})
	}

	payload, err := json.Marshal(map[string]any{
		"name":          spec.Name,
		"image":         spec.Image,
		"command":       spec.Command,
		"entrypoint":    spec.Entrypoint,
		"env":           spec.Env,
		"cpuLimit":      spec.Limits.CpuLimit,
		"memoryLimitMb": spec.Limits.MemoryLimitMb,
		"pidsLimit":     spec.Limits.PidsLimit,
		"restartPolicy": spec.RestartPolicy,
		"networkMode":   networkMode,
		"workingDir":    spec.WorkingDir,
		"user":          spec.User,
		"mounts":        mounts,
		"ports":         ports,
		"pull":          false,
		"start":         false,
	})
	if err != nil {
		return "", err
	}

	logx.Warn("VM deploy payload", "payload", func() string {
		if len(payload) > 500 {
			return string(payload[:500])
		}
		return string(payload)
	}())
	status, content, err := d.request(ctx, http.MethodPost, "/api/v1/containers", payload)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("VM 创建容器返回 HTTP %d: %s", status, string(content))
	}

	var body struct {
		Data struct {
			Id string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(content, &body); err != nil {
		return "", err
	}
	if body.Data.Id == "" {
		return "", fmt.Errorf("VM 未返回容器 ID")
	}
	return spec.Name, nil
}

// StartContainer 在 VM 内启动容器。
func (d *vmDriver) StartContainer(ctx context.Context, id string) error {
	return d.containerAction(ctx, id, "start")
}

// StopContainer 在 VM 内停止容器。
func (d *vmDriver) StopContainer(ctx context.Context, id string, timeout int) error {
	// 超时由 VM 引擎处理，这里给足等待时间。
	return d.containerAction(ctx, id, "stop")
}

// RestartContainer 在 VM 内重启容器。
func (d *vmDriver) RestartContainer(ctx context.Context, id string, timeout int) error {
	return d.containerAction(ctx, id, "restart")
}

// PauseContainer 暂停容器。
func (d *vmDriver) PauseContainer(ctx context.Context, id string) error {
	return d.containerAction(ctx, id, "pause")
}

// UnpauseContainer 恢复容器。
func (d *vmDriver) UnpauseContainer(ctx context.Context, id string) error {
	return d.containerAction(ctx, id, "unpause")
}

// RemoveContainer 删除 VM 内容器。
func (d *vmDriver) RemoveContainer(ctx context.Context, id string, force bool) error {
	status, content, err := d.request(ctx, http.MethodDelete,
		"/api/v1/containers/"+id, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK && status != http.StatusNotFound {
		return fmt.Errorf("VM 删除容器返回 HTTP %d: %s", status, string(content))
	}
	return nil
}

// InspectContainer 查询 VM 内容器信息。
func (d *vmDriver) InspectContainer(ctx context.Context, id string) (*runtime.ContainerInfo, error) {
	status, content, err := d.request(ctx, http.MethodGet,
		"/api/v1/containers/"+id, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("VM 引擎返回 HTTP %d: %s", status, string(content))
	}

	var body struct {
		Data runtime.ContainerInfo `json:"data"`
	}
	if err := json.Unmarshal(content, &body); err != nil {
		return nil, err
	}
	return &body.Data, nil
}

// ListContainers 列出 VM 内容器。
func (d *vmDriver) ListContainers(ctx context.Context, all bool) ([]*runtime.ContainerInfo, error) {
	path := "/api/v1/containers?page=1&pageSize=100"
	if all {
		path += "&state="
	}
	status, content, err := d.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("VM 引擎返回 HTTP %d", status)
	}

	var body struct {
		Data struct {
			Items []*runtime.ContainerInfo `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(content, &body); err != nil {
		return nil, err
	}
	if !all {
		running := make([]*runtime.ContainerInfo, 0, len(body.Data.Items))
		for _, item := range body.Data.Items {
			if item.State == "running" {
				running = append(running, item)
			}
		}
		return running, nil
	}
	return body.Data.Items, nil
}

// ContainerLogs 读取 VM 内容器日志。
func (d *vmDriver) ContainerLogs(ctx context.Context, id string, options runtime.LogOptions) ([]byte, error) {
	status, content, err := d.request(ctx, http.MethodGet,
		fmt.Sprintf("/api/v1/containers/%s/logs?tail=%d", id, options.Tail), nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("VM 引擎返回 HTTP %d", status)
	}
	return content, nil
}

// Stats 读取 VM 内容器资源占用。
func (d *vmDriver) Stats(ctx context.Context, id string) (*runtime.ContainerStats, error) {
	status, content, err := d.request(ctx, http.MethodGet,
		"/api/v1/containers/"+id+"/stats", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("VM 引擎返回 HTTP %d", status)
	}

	var body struct {
		Data runtime.ContainerStats `json:"data"`
	}
	if err := json.Unmarshal(content, &body); err != nil {
		return nil, err
	}
	return &body.Data, nil
}

// containerAction 执行容器生命周期操作。
func (d *vmDriver) containerAction(ctx context.Context, id, action string) error {
	status, content, err := d.request(ctx, http.MethodPost,
		"/api/v1/containers/"+id+"/"+action, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("VM %s 返回 HTTP %d: %s", action, status, string(content))
	}
	return nil
}

// portPublisher 宿主侧已发布的端口监听。
type portPublisher struct {
	// mu 保护 listeners。
	mu sync.Mutex
	// listeners 宿主端口 → 监听器。
	listeners map[int]net.Listener
}

// PublishPort 发布端口：宿主 TCP 监听 → vsock 复用通道 → VM 内转发到容器。
//
// 通道构成（三段）：
//  1. 宿主在本机监听 hostPort；
//  2. 每条连接经 vsock 直连通道送入 VM 的复用端口（MuxPort），
//     连接头 2 字节大端携带目标端口；
//  3. 引擎校验规则表后转发到 127.0.0.1:containerPort
//     （host 网络模式下容器绑在 VM 网络栈上）。
//
// 对用户的效果与 docker -p 一致：curl 127.0.0.1:hostPort 即达容器。
func (d *vmDriver) PublishPort(hostPort, containerPort int) error {
	// 第一步：在 VM 引擎登记转发规则（不绑定新端口，热更新零风险）。
	status, content, err := d.request(context.Background(), http.MethodPost,
		"/api/v1/net/forward", []byte(fmt.Sprintf(
			`{"listenPort":%d,"target":"127.0.0.1:%d"}`, containerPort, containerPort)))
	if err != nil {
		return fmt.Errorf("登记 VM 端口转发失败: %w", err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("登记 VM 端口转发返回 HTTP %d: %s", status, string(content))
	}

	// 第二步：宿主侧监听并经复用通道送入。
	d.publishers.mu.Lock()
	if d.publishers.listeners == nil {
		d.publishers.listeners = map[int]net.Listener{}
	}
	if _, exists := d.publishers.listeners[hostPort]; exists {
		d.publishers.mu.Unlock()
		return nil // 已发布，幂等。
	}
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", hostPort))
	if err != nil {
		d.publishers.mu.Unlock()
		return fmt.Errorf("宿主监听端口 %d 失败: %w", hostPort, err)
	}
	d.publishers.listeners[hostPort] = listener
	d.publishers.mu.Unlock()

	go d.acceptForward(listener, containerPort)
	return nil
}

// UnpublishPort 撤销端口发布（容器删除时释放）。
func (d *vmDriver) UnpublishPort(hostPort int) {
	d.publishers.mu.Lock()
	listener, ok := d.publishers.listeners[hostPort]
	if ok {
		delete(d.publishers.listeners, hostPort)
	}
	d.publishers.mu.Unlock()
	if ok {
		_ = listener.Close()
	}
	// 注销规则：此处拿不到容器端口（接口只传 hostPort），残留规则
	// 无副作用（mux 表仅一行，同名容器重部署会覆盖登记）；
	// 真正的清理依赖 Deploy 覆盖登记与进程生命周期。
}

// acceptForward 接受宿主连接并经复用通道送入 VM。
//
// mux 协议：先写 2 字节大端目标端口，随后双向拷贝。
func (d *vmDriver) acceptForward(listener net.Listener, targetPort int) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return // 监听已关闭。
		}
		go func() {
			defer func() { _ = conn.Close() }()
			upstream, err := d.manager.DialVsock(netforward.MuxPort)
			if err != nil {
				fmt.Fprintf(os.Stderr, "[vm-driver] vsock %d 拨号失败: %v\n", netforward.MuxPort, err)
				return
			}
			defer func() { _ = upstream.Close() }()
			// 连接头：2 字节大端目标端口。
			var header [2]byte
			binary.BigEndian.PutUint16(header[:], uint16(targetPort))
			if _, err := upstream.Write(header[:]); err != nil {
				return
			}
			done := make(chan struct{}, 2)
			go func() { _, _ = io.Copy(upstream, conn); done <- struct{}{} }()
			go func() { _, _ = io.Copy(conn, upstream); done <- struct{}{} }()
			<-done
		}()
	}
}

// mustJSON 序列化为 JSON 字节（出错时返回空对象，请求会带默认值）。
func mustJSON(payload any) []byte {
	data, err := json.Marshal(payload)
	if err != nil {
		return []byte("{}")
	}
	return data
}

// safeVsockConn 给 vz 的 vsock 连接加一层 panic 防护。
//
// 背景：Code-Hex/vz v3.8.0 的 VirtioSocketConnection 在底层 socket
// 已失效（VM 关闭、设备回收）时，Close/Read 会解引用 nil 指针直接
// panic，进而带走整个服务端进程——实测触发场景是 HTTP 连接池回收
// 一个跨 VM 生命周期事件的连接。
//
// Transport 已设 DisableKeepAlives，但连接的失败清理路径仍会 Close，
// 因此在此处把 panic 收敛为错误返回：连接已失效时关闭失败本身无害，
// 崩溃则是服务中断。
type safeVsockConn struct {
	net.Conn
}

// Close 关闭连接，吞掉底层库的 nil 解引用 panic。
func (c *safeVsockConn) Close() (err error) {
	defer func() {
		if recover() != nil {
			err = nil // 连接已随 VM 失效，无需上报。
		}
	}()
	return c.Conn.Close()
}

// Read 读取数据。底层库 panic 意味着连接已失效（VM 关闭/设备回收），
// 必须转成显式错误而不是 EOF——伪装 EOF 会把中途截断的请求体当成
// 「正常读完」，服务端解包半截数据还返回 200（实测踩坑：14MB 卷目录
// 上传被截成 2 个目录条目，文件全部丢失且静默成功）。
func (c *safeVsockConn) Read(p []byte) (n int, err error) {
	defer func() {
		if recover() != nil {
			n, err = 0, net.ErrClosed
		}
	}()
	return c.Conn.Read(p)
}
