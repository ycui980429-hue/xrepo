// Package runtime 实现容器运行时抽象与 Docker Engine API 客户端。
//
// 设计说明：
//   - 直接对接 Engine REST API（unix socket 或 TCP），不调用 docker CLI，
//     避免 shell 拼接与命令名依赖，同时兼容实现了同一套 API 的 Podman；
//   - 通过 Driver 接口抽象，后续可增加 containerd / CRI 适配而不影响上层；
//   - 资源限制（CPU / 内存 / PID / 可写层）统一在 ContainerSpec 中描述，
//     由驱动负责映射到运行时原生参数。
package runtime

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// 容器状态常量，与 Engine API 的状态字符串保持一致。
const (
	// StateCreated 已创建未启动。
	StateCreated = "created"
	// StateRunning 运行中。
	StateRunning = "running"
	// StatePaused 已暂停。
	StatePaused = "paused"
	// StateRestarting 正在重启。
	StateRestarting = "restarting"
	// StateRemoving 正在删除。
	StateRemoving = "removing"
	// StateExited 已退出。
	StateExited = "exited"
	// StateDead 已失效（无法回收）。
	StateDead = "dead"
)

// 通用错误，供上层用 errors.Is 判断。
var (
	// ErrNotAvailable 运行时不可用（未安装或未启动）。
	ErrNotAvailable = fmt.Errorf("容器运行时不可用")
	// ErrNotFound 容器或镜像不存在。
	ErrNotFound = fmt.Errorf("容器不存在")
	// ErrNameConflict 容器名已被占用。
	ErrNameConflict = fmt.Errorf("容器名已存在")
	// ErrDiskLimitUnsupported 宿主机存储驱动不支持可写层配额。
	ErrDiskLimitUnsupported = fmt.Errorf("当前存储驱动不支持限制容器磁盘")
	// ErrImageNotFound 镜像不存在。
	ErrImageNotFound = fmt.Errorf("镜像不存在")
)

// PortBinding 端口映射。
type PortBinding struct {
	// ContainerPort 容器内端口。
	ContainerPort int `json:"containerPort"`
	// HostPort 宿主机端口；为 0 时由运行时自动分配。
	HostPort int `json:"hostPort"`
	// Protocol 协议：tcp / udp，默认 tcp。
	Protocol string `json:"protocol"`
	// HostIp 绑定的宿主机地址，默认 0.0.0.0。
	HostIp string `json:"hostIp"`
}

// VolumeMount 目录挂载。
type VolumeMount struct {
	// Source 宿主机路径或命名卷名。
	Source string `json:"source"`
	// Target 容器内路径。
	Target string `json:"target"`
	// ReadOnly 是否只读。
	ReadOnly bool `json:"readOnly"`
}

// ResourceLimits 资源限制。
//
// 字段语义：
//   - CpuLimit 以「核数」为单位（1.5 表示 1.5 核），映射到 NanoCpus；
//   - MemoryLimitMb 内存硬上限，映射到 Memory 与 MemorySwap（相等即禁用 swap）；
//   - DiskLimitMb 容器可写层上限，依赖存储驱动支持 pquota；
//   - PidsLimit 最大进程数，防止 fork 炸弹。
type ResourceLimits struct {
	// CpuLimit CPU 上限（核数），0 表示不限制。
	CpuLimit float64 `json:"cpuLimit"`
	// CpuShares CPU 相对权重（默认 0，不设置）。
	CpuShares int64 `json:"cpuShares"`
	// MemoryLimitMb 内存上限（MB），0 表示不限制。
	MemoryLimitMb int64 `json:"memoryLimitMb"`
	// MemoryReservationMb 内存软限制（MB），0 表示不设置。
	MemoryReservationMb int64 `json:"memoryReservationMb"`
	// DiskLimitMb 可写层上限（MB），0 表示不限制。
	DiskLimitMb int64 `json:"diskLimitMb"`
	// PidsLimit 最大进程数，0 表示不设置。
	PidsLimit int64 `json:"pidsLimit"`
}

// IsZero 判断是否未设置任何限制。
func (l ResourceLimits) IsZero() bool {
	return l.CpuLimit == 0 && l.CpuShares == 0 && l.MemoryLimitMb == 0 &&
		l.MemoryReservationMb == 0 && l.DiskLimitMb == 0 && l.PidsLimit == 0
}

// ContainerSpec 创建容器的完整描述。
type ContainerSpec struct {
	// Name 容器名，需全局唯一。
	Name string `json:"name"`
	// Image 镜像引用，格式为 仓库地址/仓库名:标签。
	Image string `json:"image"`
	// Command 覆盖镜像的启动命令。
	Command []string `json:"command"`
	// Entrypoint 覆盖镜像的入口点。
	Entrypoint []string `json:"entrypoint"`
	// Env 环境变量，格式 KEY=VALUE。
	Env []string `json:"env"`
	// Ports 端口映射。
	Ports []PortBinding `json:"ports"`
	// Mounts 目录挂载。
	Mounts []VolumeMount `json:"mounts"`
	// Limits 资源限制。
	Limits ResourceLimits `json:"limits"`
	// RestartPolicy 重启策略：no / on-failure / always / unless-stopped。
	RestartPolicy string `json:"restartPolicy"`
	// NetworkMode 网络模式：bridge / host / none。
	NetworkMode string `json:"networkMode"`
	// Labels 容器标签，xrepo 用其记录归属与来源镜像。
	Labels map[string]string `json:"labels"`
	// WorkingDir 工作目录。
	WorkingDir string `json:"workingDir"`
	// User 运行用户，如 1000:1000。
	User string `json:"user"`
	// AutoRemove 退出后自动删除。
	AutoRemove bool `json:"autoRemove"`
	// Tty 分配伪终端。
	Tty bool `json:"tty"`
}

// ContainerInfo 容器运行时状态。
type ContainerInfo struct {
	// Id 容器 ID。
	Id string `json:"id"`
	// Name 容器名。
	Name string `json:"name"`
	// Image 镜像引用。
	Image string `json:"image"`
	// ImageId 镜像 ID。
	ImageId string `json:"imageId"`
	// State 状态：created / running / paused / exited / dead。
	State string `json:"state"`
	// Status 人类可读状态，如 "Up 3 minutes"。
	Status string `json:"status"`
	// CreatedAt 创建时间。
	CreatedAt time.Time `json:"createdAt"`
	// StartedAt 启动时间，未启动时为零值。
	StartedAt time.Time `json:"startedAt"`
	// FinishedAt 结束时间，运行中为零值。
	FinishedAt time.Time `json:"finishedAt"`
	// ExitCode 退出码。
	ExitCode int `json:"exitCode"`
	// Error 运行时错误信息。
	Error string `json:"error"`
	// Ports 端口映射。
	Ports []PortBinding `json:"ports"`
	// Limits 生效的资源限制。
	Limits ResourceLimits `json:"limits"`
	// Labels 容器标签。
	Labels map[string]string `json:"labels"`
	// RestartPolicy 重启策略。
	RestartPolicy string `json:"restartPolicy"`
}

// IsRunning 判断容器是否处于运行中状态。
func (c *ContainerInfo) IsRunning() bool {
	return c.State == StateRunning
}

// ImageInfo 镜像信息。
type ImageInfo struct {
	// Id 镜像 ID（sha256:...）。
	Id string `json:"id"`
	// RepoTags 镜像标签列表。
	RepoTags []string `json:"repoTags"`
	// SizeBytes 镜像体积。
	SizeBytes int64 `json:"sizeBytes"`
	// CreatedAt 创建时间。
	CreatedAt time.Time `json:"createdAt"`
	// Architecture 架构。
	Architecture string `json:"architecture"`
	// Os 操作系统。
	Os string `json:"os"`
}

// RuntimeInfo 运行时环境信息。
type RuntimeInfo struct {
	// Driver 驱动类型，如 docker。
	Driver string `json:"driver"`
	// Version 运行时版本。
	Version string `json:"version"`
	// ApiVersion Engine API 版本。
	ApiVersion string `json:"apiVersion"`
	// Os 宿主机系统。
	Os string `json:"os"`
	// Architecture 宿主机架构。
	Architecture string `json:"architecture"`
	// CgroupVersion cgroup 版本：1 / 2。
	CgroupVersion string `json:"cgroupVersion"`
	// CgroupDriver cgroup 驱动：cgroupfs / systemd。
	CgroupDriver string `json:"cgroupDriver"`
	// StorageDriver 存储驱动，如 overlay2。
	StorageDriver string `json:"storageDriver"`
	// StorageBackingFs 后端文件系统，如 xfs、ext4。
	StorageBackingFs string `json:"storageBackingFs"`
	// DiskLimitSupported 是否支持容器可写层配额。
	DiskLimitSupported bool `json:"diskLimitSupported"`
	// DiskLimitHint 不支持时的原因说明与建议。
	DiskLimitHint string `json:"diskLimitHint"`
	// TotalMemoryBytes 宿主机总内存。
	TotalMemoryBytes int64 `json:"totalMemoryBytes"`
	// Ncpu 宿主机 CPU 核数。
	Ncpu int `json:"ncpu"`
	// ContainerCount 容器数量。
	ContainerCount int `json:"containerCount"`
	// RunningCount 运行中容器数量。
	RunningCount int `json:"runningCount"`
}

// LogOptions 日志读取参数。
type LogOptions struct {
	// Tail 返回末尾行数，0 表示全部。
	Tail int
	// Since 起始时间，零值表示从头。
	Since time.Time
	// Timestamps 是否附带时间戳。
	Timestamps bool
}

// Driver 容器运行时驱动接口。
//
// 所有方法都应在请求超时内完成；长耗时操作（拉取镜像）由调用方传入更长的上下文。
type Driver interface {
	// Name 返回驱动名称。
	Name() string
	// Ping 探测运行时可用性。
	Ping(ctx context.Context) error
	// Info 返回运行时环境信息。
	Info(ctx context.Context) (*RuntimeInfo, error)

	// PullImage 拉取镜像并返回镜像 ID。
	PullImage(ctx context.Context, image string, authHeader string) (string, error)
	// InspectImage 查询镜像信息。
	InspectImage(ctx context.Context, image string) (*ImageInfo, error)
	// RemoveImage 删除镜像。
	RemoveImage(ctx context.Context, image string, force bool) error

	// CreateContainer 创建容器，返回容器 ID。
	CreateContainer(ctx context.Context, spec ContainerSpec) (string, error)
	// StartContainer 启动容器。
	StartContainer(ctx context.Context, id string) error
	// StopContainer 停止容器，timeout 为优雅停止等待秒数。
	StopContainer(ctx context.Context, id string, timeout int) error
	// RestartContainer 重启容器，timeout 为优雅停止等待秒数。
	RestartContainer(ctx context.Context, id string, timeout int) error
	// PauseContainer 暂停容器。
	PauseContainer(ctx context.Context, id string) error
	// UnpauseContainer 恢复暂停的容器。
	UnpauseContainer(ctx context.Context, id string) error
	// RemoveContainer 删除容器，force 为真时强制删除运行中容器。
	RemoveContainer(ctx context.Context, id string, force bool) error
	// InspectContainer 查询容器状态。
	InspectContainer(ctx context.Context, id string) (*ContainerInfo, error)
	// ListContainers 列出容器，all 为真时包含已停止容器。
	ListContainers(ctx context.Context, all bool) ([]*ContainerInfo, error)
	// ContainerLogs 读取容器日志。
	ContainerLogs(ctx context.Context, id string, options LogOptions) ([]byte, error)
	// Stats 读取容器一次性资源占用快照。
	Stats(ctx context.Context, id string) (*ContainerStats, error)
}

// ContainerStats 容器资源占用快照。
type ContainerStats struct {
	// CpuPercent CPU 使用率（百分比）。
	CpuPercent float64 `json:"cpuPercent"`
	// MemoryUsageBytes 内存使用量。
	MemoryUsageBytes int64 `json:"memoryUsageBytes"`
	// MemoryLimitBytes 内存上限。
	MemoryLimitBytes int64 `json:"memoryLimitBytes"`
	// MemoryPercent 内存使用率（百分比）。
	MemoryPercent float64 `json:"memoryPercent"`
	// NetworkRxBytes 累计接收字节数。
	NetworkRxBytes int64 `json:"networkRxBytes"`
	// NetworkTxBytes 累计发送字节数。
	NetworkTxBytes int64 `json:"networkTxBytes"`
	// BlockReadBytes 累计磁盘读取字节数。
	BlockReadBytes int64 `json:"blockReadBytes"`
	// BlockWriteBytes 累计磁盘写入字节数。
	BlockWriteBytes int64 `json:"blockWriteBytes"`
	// Pids 进程数。
	Pids int64 `json:"pids"`
}

// Options 驱动创建参数。
type Options struct {
	// Endpoint 运行时端点，留空表示自动探测。
	Endpoint string
	// RequestTimeout 单次请求超时。
	RequestTimeout time.Duration
	// AllowDiskLimit 是否允许下发磁盘配额。
	AllowDiskLimit bool
	// NativeRootDir 自研引擎的工作目录。
	NativeRootDir string
	// NativeFactory 自研引擎构造器，由上层注入以避免循环依赖。
	//
	// 参数为工作目录，返回实现了 Driver 接口的实例。
	NativeFactory func(rootDir string) Driver
}

// NewDriver 按名称创建驱动，返回 nil 表示禁用运行时能力。
//
// native 驱动需要镜像解析器（由上层注入），因此通过 Options.Resolver 传递。
func NewDriver(name string, options Options) (Driver, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "none":
		return nil, nil
	case "docker", "podman":
		return NewDockerDriver(options), nil
	case "native", "vm":
		// native：Linux 本机引擎；vm：macOS 内嵌虚拟机内的同一引擎。
		// 两者都通过工厂注入，避免 runtime 包反向依赖具体实现。
		if options.NativeFactory == nil {
			return nil, fmt.Errorf("驱动 %s 需要注入引擎工厂", name)
		}
		return options.NativeFactory(options.NativeRootDir), nil
	default:
		return nil, fmt.Errorf("不支持的运行时驱动: %s", name)
	}
}
