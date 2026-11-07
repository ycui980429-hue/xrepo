package runtime

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// createContainerPayload Engine API 创建容器请求体。
//
// 说明：只声明本项目用到的字段，避免与不同 Engine 版本的字段语义冲突。
type createContainerPayload struct {
	Hostname         string            `json:"Hostname,omitempty"`
	User             string            `json:"User,omitempty"`
	AttachStdin      bool              `json:"AttachStdin"`
	AttachStdout     bool              `json:"AttachStdout"`
	AttachStderr     bool              `json:"AttachStderr"`
	Tty              bool              `json:"Tty"`
	Env              []string          `json:"Env,omitempty"`
	Cmd              []string          `json:"Cmd,omitempty"`
	Entrypoint       []string          `json:"Entrypoint,omitempty"`
	Image            string            `json:"Image"`
	WorkingDir       string            `json:"WorkingDir,omitempty"`
	Labels           map[string]string `json:"Labels,omitempty"`
	HostConfig       hostConfigPayload `json:"HostConfig"`
	NetworkingConfig networkingPayload `json:"NetworkingConfig"`
}

// hostConfigPayload 宿主机侧配置，包含全部资源限制。
type hostConfigPayload struct {
	// Binds 目录挂载，格式为 源:目标[:ro]。
	Binds []string `json:"Binds,omitempty"`
	// PortBindings 端口映射。
	PortBindings map[string][]portBindingPayload `json:"PortBindings,omitempty"`
	// RestartPolicy 重启策略。
	RestartPolicy restartPolicyPayload `json:"RestartPolicy"`
	// NetworkMode 网络模式。
	NetworkMode string `json:"NetworkMode,omitempty"`
	// AutoRemove 退出后自动删除。
	AutoRemove bool `json:"AutoRemove,omitempty"`

	// 资源限制。
	// NanoCpus CPU 上限，单位 1e-9 核（1.5 核 = 1500000000）。
	NanoCpus int64 `json:"NanoCpus,omitempty"`
	// CpuShares CPU 相对权重。
	CpuShares int64 `json:"CpuShares,omitempty"`
	// Memory 内存硬上限（字节）。
	Memory int64 `json:"Memory,omitempty"`
	// MemoryReservation 内存软限制（字节）。
	MemoryReservation int64 `json:"MemoryReservation,omitempty"`
	// MemorySwap 内存+交换上限，等于 Memory 时禁用 swap。
	MemorySwap int64 `json:"MemorySwap,omitempty"`
	// PidsLimit 最大进程数。
	PidsLimit *int64 `json:"PidsLimit,omitempty"`
	// StorageOpt 存储选项，可写层配额通过 size 表达。
	StorageOpt map[string]string `json:"StorageOpt,omitempty"`

	// LogConfig 日志驱动配置，限制单容器日志体积避免撑爆磁盘。
	LogConfig logConfigPayload `json:"LogConfig"`
	// SecurityOpt 安全选项。
	SecurityOpt []string `json:"SecurityOpt,omitempty"`
	// ReadonlyRootfs 只读根文件系统。
	ReadonlyRootfs bool `json:"ReadonlyRootfs,omitempty"`
}

// portBindingPayload 端口绑定。
type portBindingPayload struct {
	HostIp   string `json:"HostIp,omitempty"`
	HostPort string `json:"HostPort,omitempty"`
}

// restartPolicyPayload 重启策略。
type restartPolicyPayload struct {
	Name              string `json:"Name"`
	MaximumRetryCount int    `json:"MaximumRetryCount,omitempty"`
}

// logConfigPayload 日志配置。
type logConfigPayload struct {
	Type   string            `json:"Type"`
	Config map[string]string `json:"Config,omitempty"`
}

// networkingPayload 网络配置。
type networkingPayload struct {
	EndpointsConfig map[string]any `json:"EndpointsConfig,omitempty"`
}

// CreateContainer 创建容器并返回 ID。
//
// 关键映射逻辑：
//   - CPU：核数 → NanoCpus（1 核 = 1e9）；
//   - 内存：MB → 字节，同时设置 MemorySwap 为相同值以禁用 swap，
//     否则容器可能通过 swap 突破内存限制；
//   - 磁盘：StorageOpt["size"] = "NG"，仅在宿主存储驱动支持时下发；
//   - PID：PidsLimit 直接映射，-1 表示不限制。
func (d *DockerDriver) CreateContainer(ctx context.Context, spec ContainerSpec) (string, error) {
	if err := validateContainerSpec(spec); err != nil {
		return "", err
	}

	payload, err := d.buildCreatePayload(ctx, spec)
	if err != nil {
		return "", err
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("序列化容器配置失败: %w", err)
	}

	query := url.Values{}
	query.Set("name", spec.Name)

	response, err := d.request(ctx, http.MethodPost, "/containers/create", query, bytes.NewReader(body), 0)
	if err != nil {
		if isConnectionError(err) {
			return "", fmt.Errorf("%w: %v", ErrNotAvailable, err)
		}
		return "", fmt.Errorf("创建容器失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusCreated {
		detail := readErrorBody(response)
		// 镜像不存在时给出明确提示，指引用户先拉取镜像。
		if strings.Contains(strings.ToLower(detail), "no such image") {
			return "", fmt.Errorf("%w: %s", ErrImageNotFound, detail)
		}
		return "", apiError(response.StatusCode, detail)
	}

	var result struct {
		Id string `json:"Id"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("解析创建结果失败: %w", err)
	}
	if result.Id == "" {
		return "", fmt.Errorf("运行时未返回容器 ID")
	}
	return result.Id, nil
}

// buildCreatePayload 把 ContainerSpec 映射为 Engine API 请求体。
func (d *DockerDriver) buildCreatePayload(ctx context.Context, spec ContainerSpec) (*createContainerPayload, error) {
	hostConfig := hostConfigPayload{
		RestartPolicy: restartPolicyPayload{Name: orDefaultString(spec.RestartPolicy, "no")},
		NetworkMode:   orDefaultString(spec.NetworkMode, "bridge"),
		AutoRemove:    spec.AutoRemove,
		// 单容器日志上限 50MB × 3 个文件，避免容器刷日志撑满数据盘。
		LogConfig: logConfigPayload{
			Type: "json-file",
			Config: map[string]string{
				"max-size": "50m",
				"max-file": "3",
			},
		},
	}

	// 端口映射。
	if len(spec.Ports) > 0 {
		hostConfig.PortBindings = make(map[string][]portBindingPayload, len(spec.Ports))
		for _, binding := range spec.Ports {
			protocol := strings.ToLower(orDefaultString(binding.Protocol, "tcp"))
			key := fmt.Sprintf("%d/%s", binding.ContainerPort, protocol)
			hostPort := ""
			if binding.HostPort > 0 {
				hostPort = strconv.Itoa(binding.HostPort)
			}
			hostConfig.PortBindings[key] = append(hostConfig.PortBindings[key], portBindingPayload{
				HostIp:   binding.HostIp,
				HostPort: hostPort,
			})
		}
	}

	// 目录挂载。
	if len(spec.Mounts) > 0 {
		hostConfig.Binds = make([]string, 0, len(spec.Mounts))
		for _, mount := range spec.Mounts {
			bind := mount.Source + ":" + mount.Target
			if mount.ReadOnly {
				bind += ":ro"
			}
			hostConfig.Binds = append(hostConfig.Binds, bind)
		}
	}

	// 资源限制。
	if err := d.applyLimits(ctx, &hostConfig, spec.Limits); err != nil {
		return nil, err
	}

	return &createContainerPayload{
		User:       spec.User,
		Tty:        spec.Tty,
		Env:        spec.Env,
		Cmd:        spec.Command,
		Entrypoint: spec.Entrypoint,
		Image:      spec.Image,
		WorkingDir: spec.WorkingDir,
		Labels:     spec.Labels,
		HostConfig: hostConfig,
	}, nil
}

// applyLimits 把资源限制写入 HostConfig。
func (d *DockerDriver) applyLimits(ctx context.Context, hostConfig *hostConfigPayload, limits ResourceLimits) error {
	// CPU：核数 → NanoCpus。
	if limits.CpuLimit > 0 {
		hostConfig.NanoCpus = int64(limits.CpuLimit * 1e9)
	}
	if limits.CpuShares > 0 {
		hostConfig.CpuShares = limits.CpuShares
	}

	// 内存：MB → 字节，MemorySwap 与 Memory 相等以禁用 swap。
	if limits.MemoryLimitMb > 0 {
		bytes := limits.MemoryLimitMb * 1024 * 1024
		hostConfig.Memory = bytes
		hostConfig.MemorySwap = bytes
	}
	if limits.MemoryReservationMb > 0 {
		reservation := limits.MemoryReservationMb * 1024 * 1024
		if hostConfig.Memory > 0 && reservation > hostConfig.Memory {
			return fmt.Errorf("内存软限制（%d MB）不能大于硬限制（%d MB）",
				limits.MemoryReservationMb, limits.MemoryLimitMb)
		}
		hostConfig.MemoryReservation = reservation
	}

	// PID 限制：使用指针以区分「未设置」与「0」。
	if limits.PidsLimit > 0 {
		value := limits.PidsLimit
		hostConfig.PidsLimit = &value
	}

	// 磁盘：可写层配额。
	if limits.DiskLimitMb > 0 {
		supported, hint, err := d.diskLimitCapability(ctx)
		if err != nil {
			return err
		}
		if !supported {
			return fmt.Errorf("%w：%s", ErrDiskLimitUnsupported, hint)
		}
		hostConfig.StorageOpt = map[string]string{
			"size": fmt.Sprintf("%dG", limits.DiskLimitMb/1024),
		}
		// 小于 1G 的配额按 MB 表达，避免被截断为 0。
		if limits.DiskLimitMb < 1024 {
			hostConfig.StorageOpt["size"] = fmt.Sprintf("%dM", limits.DiskLimitMb)
		}
	}
	return nil
}

// diskLimitCapability 查询当前宿主是否支持可写层配额。
// 结果来自 Info 的缓存，避免每次创建容器都探测。
func (d *DockerDriver) diskLimitCapability(ctx context.Context) (bool, string, error) {
	if !d.allowDiskLimit {
		return false, "配置项 runtime.allowDiskLimit 已关闭", nil
	}
	if d.info == nil {
		if _, err := d.Info(ctx); err != nil {
			return false, "", err
		}
	}
	return d.info.DiskLimitSupported, d.info.DiskLimitHint, nil
}

// validateContainerSpec 校验创建参数，尽早拦截明显错误。
func validateContainerSpec(spec ContainerSpec) error {
	if strings.TrimSpace(spec.Name) == "" {
		return fmt.Errorf("容器名不能为空")
	}
	if strings.TrimSpace(spec.Image) == "" {
		return fmt.Errorf("镜像不能为空")
	}
	if spec.Limits.CpuLimit < 0 {
		return fmt.Errorf("CPU 限制不能为负数")
	}
	if spec.Limits.MemoryLimitMb < 0 {
		return fmt.Errorf("内存限制不能为负数")
	}
	if spec.Limits.DiskLimitMb < 0 {
		return fmt.Errorf("磁盘限制不能为负数")
	}
	// 内存下限 6MB：低于该值时容器内的运行时（如 JVM、Go runtime）无法启动。
	if spec.Limits.MemoryLimitMb > 0 && spec.Limits.MemoryLimitMb < 6 {
		return fmt.Errorf("内存限制不能低于 6 MB")
	}
	// 磁盘下限 10MB：低于该值时连基础镜像的临时文件都不够。
	if spec.Limits.DiskLimitMb > 0 && spec.Limits.DiskLimitMb < 10 {
		return fmt.Errorf("磁盘限制不能低于 10 MB")
	}

	seen := make(map[string]bool, len(spec.Ports))
	for _, binding := range spec.Ports {
		if binding.ContainerPort <= 0 || binding.ContainerPort > 65535 {
			return fmt.Errorf("容器端口 %d 超出范围（1-65535）", binding.ContainerPort)
		}
		if binding.HostPort < 0 || binding.HostPort > 65535 {
			return fmt.Errorf("宿主机端口 %d 超出范围（1-65535）", binding.HostPort)
		}
		protocol := strings.ToLower(orDefaultString(binding.Protocol, "tcp"))
		if protocol != "tcp" && protocol != "udp" {
			return fmt.Errorf("端口协议仅支持 tcp 或 udp，当前为 %s", binding.Protocol)
		}
		key := fmt.Sprintf("%d/%s", binding.ContainerPort, protocol)
		if seen[key] {
			return fmt.Errorf("容器端口 %s 重复声明", key)
		}
		seen[key] = true
	}

	for _, mount := range spec.Mounts {
		if strings.TrimSpace(mount.Source) == "" {
			return fmt.Errorf("挂载源不能为空")
		}
		if strings.TrimSpace(mount.Target) == "" {
			return fmt.Errorf("挂载目标不能为空")
		}
		if !strings.HasPrefix(mount.Target, "/") {
			return fmt.Errorf("挂载目标必须是绝对路径: %s", mount.Target)
		}
	}
	return nil
}

// StartContainer 启动容器。
func (d *DockerDriver) StartContainer(ctx context.Context, id string) error {
	return d.simpleAction(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", 0)
}

// StopContainer 停止容器，timeout 为优雅停止等待秒数。
//
// 说明：必须把 t 参数透传给 Engine，否则 Engine 使用默认 10 秒，
// 应用可能来不及 flush 数据就被 SIGKILL。请求超时需要覆盖该等待时间。
func (d *DockerDriver) StopContainer(ctx context.Context, id string, timeout int) error {
	query := url.Values{}
	if timeout > 0 {
		query.Set("t", strconv.Itoa(timeout))
	}
	return d.simpleActionWithQuery(ctx, http.MethodPost,
		"/containers/"+url.PathEscape(id)+"/stop", query, time.Duration(timeout+15)*time.Second)
}

// RestartContainer 重启容器。
func (d *DockerDriver) RestartContainer(ctx context.Context, id string, timeout int) error {
	query := url.Values{}
	if timeout > 0 {
		query.Set("t", strconv.Itoa(timeout))
	}
	return d.simpleActionWithQuery(ctx, http.MethodPost,
		"/containers/"+url.PathEscape(id)+"/restart", query, time.Duration(timeout+15)*time.Second)
}

// PauseContainer 暂停容器。
func (d *DockerDriver) PauseContainer(ctx context.Context, id string) error {
	return d.simpleAction(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/pause", 0)
}

// UnpauseContainer 恢复暂停的容器。
func (d *DockerDriver) UnpauseContainer(ctx context.Context, id string) error {
	return d.simpleAction(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/unpause", 0)
}

// RemoveContainer 删除容器。
func (d *DockerDriver) RemoveContainer(ctx context.Context, id string, force bool) error {
	query := url.Values{}
	if force {
		query.Set("force", "1")
	}
	// 同时清理匿名卷，避免残留数据占用磁盘。
	query.Set("v", "1")
	return d.simpleActionWithQuery(ctx, http.MethodDelete,
		"/containers/"+url.PathEscape(id), query, 0)
}

// simpleAction 发送无查询参数、无响应体的动作请求。
func (d *DockerDriver) simpleAction(ctx context.Context, method, path string, timeout time.Duration) error {
	return d.simpleActionWithQuery(ctx, method, path, nil, timeout)
}

// simpleActionWithQuery 发送动作请求并归一化错误。
func (d *DockerDriver) simpleActionWithQuery(ctx context.Context, method, path string,
	query url.Values, timeout time.Duration) error {

	response, err := d.request(ctx, method, path, query, nil, timeout)
	if err != nil {
		if isConnectionError(err) {
			return fmt.Errorf("%w: %v", ErrNotAvailable, err)
		}
		return fmt.Errorf("运行时请求失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	// Engine 对成功动作返回 204，个别动作返回 304（容器已在目标状态）。
	if response.StatusCode == http.StatusNoContent || response.StatusCode == http.StatusNotModified {
		return nil
	}
	if response.StatusCode == http.StatusOK {
		return nil
	}
	return apiError(response.StatusCode, readErrorBody(response))
}

// PullImage 拉取镜像。
//
// authHeader 为 Registry 的 X-Registry-Auth 值（base64 编码的 JSON），
// 用于从需要认证的仓库拉取。拉取为流式响应，必须读完以确认成功。
func (d *DockerDriver) PullImage(ctx context.Context, image string, authHeader string) (string, error) {
	query := url.Values{}
	query.Set("fromImage", image)

	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		d.baseUrl+apiPrefix+"/images/create?"+query.Encode(), nil)
	if err != nil {
		return "", fmt.Errorf("构造拉取请求失败: %w", err)
	}
	request.Host = "docker"
	if authHeader != "" {
		request.Header.Set("X-Registry-Auth", authHeader)
	}

	response, err := d.client.Do(request)
	if err != nil {
		if isConnectionError(err) {
			return "", fmt.Errorf("%w: %v", ErrNotAvailable, err)
		}
		return "", fmt.Errorf("拉取镜像失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return "", apiError(response.StatusCode, readErrorBody(response))
	}

	// 流式 JSON 中每行都可能携带 error 字段，必须逐行解析。
	decoder := json.NewDecoder(response.Body)
	for {
		var progress struct {
			Status string `json:"status"`
			Error  string `json:"error"`
		}
		if err := decoder.Decode(&progress); err != nil {
			if err == io.EOF {
				break
			}
			return "", fmt.Errorf("读取拉取进度失败: %w", err)
		}
		if progress.Error != "" {
			return "", fmt.Errorf("拉取镜像失败: %s", progress.Error)
		}
	}

	// 拉取完成后查询镜像 ID，便于上层记录。
	info, err := d.InspectImage(ctx, image)
	if err != nil {
		// 拉取已成功但查询失败不应视为失败，返回空 ID 由上层按标签引用。
		return "", nil
	}
	return info.Id, nil
}

// InspectImage 查询镜像信息。
func (d *DockerDriver) InspectImage(ctx context.Context, image string) (*ImageInfo, error) {
	response, err := d.request(ctx, http.MethodGet, "/images/"+url.PathEscape(image)+"/json", nil, nil, 0)
	if err != nil {
		if isConnectionError(err) {
			return nil, fmt.Errorf("%w: %v", ErrNotAvailable, err)
		}
		return nil, fmt.Errorf("查询镜像失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		if response.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s", ErrImageNotFound, image)
		}
		return nil, apiError(response.StatusCode, readErrorBody(response))
	}

	var payload struct {
		Id           string   `json:"Id"`
		RepoTags     []string `json:"RepoTags"`
		Size         int64    `json:"Size"`
		Created      string   `json:"Created"`
		Architecture string   `json:"Architecture"`
		Os           string   `json:"Os"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("解析镜像信息失败: %w", err)
	}

	info := &ImageInfo{
		Id:           payload.Id,
		RepoTags:     payload.RepoTags,
		SizeBytes:    payload.Size,
		Architecture: payload.Architecture,
		Os:           payload.Os,
	}
	if parsed, err := time.Parse(time.RFC3339Nano, payload.Created); err == nil {
		info.CreatedAt = parsed.UTC()
	}
	return info, nil
}

// RemoveImage 删除镜像。
func (d *DockerDriver) RemoveImage(ctx context.Context, image string, force bool) error {
	query := url.Values{}
	if force {
		query.Set("force", "1")
	}
	query.Set("noprune", "0")

	response, err := d.request(ctx, http.MethodDelete, "/images/"+url.PathEscape(image), query, nil, 0)
	if err != nil {
		if isConnectionError(err) {
			return fmt.Errorf("%w: %v", ErrNotAvailable, err)
		}
		return fmt.Errorf("删除镜像失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode == http.StatusOK {
		return nil
	}
	return apiError(response.StatusCode, readErrorBody(response))
}

// InspectContainer 查询容器状态。
func (d *DockerDriver) InspectContainer(ctx context.Context, id string) (*ContainerInfo, error) {
	response, err := d.request(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, nil, 0)
	if err != nil {
		if isConnectionError(err) {
			return nil, fmt.Errorf("%w: %v", ErrNotAvailable, err)
		}
		return nil, fmt.Errorf("查询容器失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		if response.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return nil, apiError(response.StatusCode, readErrorBody(response))
	}

	// Engine 的 inspect 结构层级较深，用内嵌结构只取需要的字段。
	var payload struct {
		Id      string `json:"Id"`
		Name    string `json:"Name"`
		Created string `json:"Created"`
		State   struct {
			Status     string `json:"Status"`
			Running    bool   `json:"Running"`
			Paused     bool   `json:"Paused"`
			Restarting bool   `json:"Restarting"`
			ExitCode   int    `json:"ExitCode"`
			Error      string `json:"Error"`
			StartedAt  string `json:"StartedAt"`
			FinishedAt string `json:"FinishedAt"`
		} `json:"State"`
		Image  string `json:"Image"`
		Config struct {
			Image  string            `json:"Image"`
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
		HostConfig struct {
			RestartPolicy struct {
				Name string `json:"Name"`
			} `json:"RestartPolicy"`
			NanoCpus          int64                           `json:"NanoCpus"`
			CpuShares         int64                           `json:"CpuShares"`
			Memory            int64                           `json:"Memory"`
			MemoryReservation int64                           `json:"MemoryReservation"`
			PidsLimit         *int64                          `json:"PidsLimit"`
			StorageOpt        map[string]string               `json:"StorageOpt"`
			PortBindings      map[string][]portBindingPayload `json:"PortBindings"`
		} `json:"HostConfig"`
		NetworkSettings struct {
			Ports map[string][]portBindingPayload `json:"Ports"`
		} `json:"NetworkSettings"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("解析容器信息失败: %w", err)
	}

	info := &ContainerInfo{
		Id:            payload.Id,
		Name:          strings.TrimPrefix(payload.Name, "/"),
		Image:         payload.Config.Image,
		ImageId:       payload.Image,
		State:         payload.State.Status,
		ExitCode:      payload.State.ExitCode,
		Error:         payload.State.Error,
		Labels:        payload.Config.Labels,
		RestartPolicy: payload.HostConfig.RestartPolicy.Name,
		Limits: ResourceLimits{
			CpuLimit:            float64(payload.HostConfig.NanoCpus) / 1e9,
			CpuShares:           payload.HostConfig.CpuShares,
			MemoryLimitMb:       payload.HostConfig.Memory / (1024 * 1024),
			MemoryReservationMb: payload.HostConfig.MemoryReservation / (1024 * 1024),
			DiskLimitMb:         parseDiskLimitMb(payload.HostConfig.StorageOpt),
		},
	}
	if payload.HostConfig.PidsLimit != nil {
		info.Limits.PidsLimit = *payload.HostConfig.PidsLimit
	}
	if parsed, err := time.Parse(time.RFC3339Nano, payload.Created); err == nil {
		info.CreatedAt = parsed.UTC()
	}
	if parsed, err := time.Parse(time.RFC3339Nano, payload.State.StartedAt); err == nil {
		// Engine 用 0001-01-01 表示未发生，这里转换为零值。
		if parsed.Year() > 1 {
			info.StartedAt = parsed.UTC()
		}
	}
	if parsed, err := time.Parse(time.RFC3339Nano, payload.State.FinishedAt); err == nil {
		if parsed.Year() > 1 {
			info.FinishedAt = parsed.UTC()
		}
	}

	// 端口：优先取 NetworkSettings.Ports（实际生效的映射）。
	info.Ports = extractPorts(payload.NetworkSettings.Ports)
	if len(info.Ports) == 0 {
		info.Ports = extractPorts(payload.HostConfig.PortBindings)
	}
	info.Status = humanStatus(info)
	return info, nil
}

// parseDiskLimitMb 从 StorageOpt 的 size 值解析出 MB。
func parseDiskLimitMb(storageOpt map[string]string) int64 {
	if storageOpt == nil {
		return 0
	}
	size := strings.TrimSpace(storageOpt["size"])
	if size == "" {
		return 0
	}

	unit := size[len(size)-1]
	numberPart := size[:len(size)-1]
	value, err := strconv.ParseInt(numberPart, 10, 64)
	if err != nil {
		return 0
	}

	switch unit {
	case 'G', 'g':
		return value * 1024
	case 'M', 'm':
		return value
	case 'K', 'k':
		return value / 1024
	default:
		// 无单位按字节处理。
		bytes, err := strconv.ParseInt(size, 10, 64)
		if err != nil {
			return 0
		}
		return bytes / (1024 * 1024)
	}
}

// extractPorts 把 Engine 的端口映射结构转换为扁平列表。
func extractPorts(source map[string][]portBindingPayload) []PortBinding {
	if len(source) == 0 {
		return nil
	}

	result := make([]PortBinding, 0, len(source))
	for key, bindings := range source {
		// key 格式为 "80/tcp"。
		parts := strings.SplitN(key, "/", 2)
		containerPort, err := strconv.Atoi(parts[0])
		if err != nil {
			continue
		}
		protocol := "tcp"
		if len(parts) == 2 {
			protocol = parts[1]
		}

		if len(bindings) == 0 {
			// 仅 EXPOSE 未映射时 HostPort 为 0。
			result = append(result, PortBinding{
				ContainerPort: containerPort, Protocol: protocol,
			})
			continue
		}
		for _, binding := range bindings {
			hostPort, _ := strconv.Atoi(binding.HostPort)
			result = append(result, PortBinding{
				ContainerPort: containerPort,
				HostPort:      hostPort,
				Protocol:      protocol,
				HostIp:        binding.HostIp,
			})
		}
	}
	return result
}

// humanStatus 生成人类可读的状态描述。
func humanStatus(info *ContainerInfo) string {
	switch info.State {
	case StateRunning:
		if !info.StartedAt.IsZero() {
			return "运行中（已运行 " + shortDuration(time.Since(info.StartedAt)) + "）"
		}
		return "运行中"
	case StateExited:
		text := fmt.Sprintf("已退出（退出码 %d）", info.ExitCode)
		if !info.FinishedAt.IsZero() {
			text += "，" + shortDuration(time.Since(info.FinishedAt)) + "前"
		}
		return text
	case StatePaused:
		return "已暂停"
	case StateRestarting:
		return "重启中"
	case StateCreated:
		return "已创建（未启动）"
	case StateDead:
		return "已失效"
	default:
		return info.State
	}
}

// shortDuration 生成简短的时长描述。
func shortDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%d 小时", int(d.Hours()))
	}
	return fmt.Sprintf("%d 天", int(d.Hours()/24))
}

// orDefaultString 返回非空值或默认值。
func orDefaultString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// BuildRegistryAuthHeader 构造 X-Registry-Auth 头。
//
// Engine 要求该值为 base64url(JSON)，字段与 Registry 认证规范一致。
func BuildRegistryAuthHeader(username, password, serverAddress string) string {
	if username == "" && password == "" {
		return ""
	}
	payload := map[string]string{
		"username":      username,
		"password":      password,
		"serveraddress": serverAddress,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return base64.URLEncoding.EncodeToString(raw)
}
