package native

import (
	"strings"
	"time"
)

// ContainerSpec 创建容器的规格。
//
// 字段与 runtime.ContainerSpec 对应，由上层适配器转换后传入，
// 使引擎不依赖 runtime 包（避免循环引用）。
type ContainerSpec struct {
	// Name 容器名。
	Name string
	// Image 镜像引用。
	Image string
	// Command 覆盖镜像 Cmd。
	Command []string
	// Entrypoint 覆盖镜像 Entrypoint。
	Entrypoint []string
	// Env 环境变量。
	Env []string
	// WorkingDir 工作目录。
	WorkingDir string
	// User 运行用户。
	User string
	// Limits 资源限制。
	Limits ResourceLimits
	// Labels 容器标签。
	Labels map[string]string
	// NetworkMode 网络模式：host 共享 VM 网络栈；其他值创建独立 netns。
	NetworkMode string
	// Mounts 目录挂载（宿主路径:容器路径:只读）。
	Mounts []MountSpec
	// Ports 端口映射（bridge 模式下用 nftables DNAT 下发）。
	Ports []PortBinding
}

// PortBinding 端口映射绑定。
type PortBinding struct {
	// ContainerPort 容器内端口。
	ContainerPort int
	// HostPort 宿主机端口。
	HostPort int
	// Protocol 协议（tcp/udp），默认 tcp。
	Protocol string
}

// MountSpec 卷挂载。
type MountSpec struct {
	// Source 宿主（VM）侧路径。
	Source string
	// Target 容器内路径。
	Target string
	// ReadOnly 只读挂载。
	ReadOnly bool
}

// ContainerInfo 容器信息。
type ContainerInfo struct {
	// Id 容器 ID。
	Id string
	// Name 容器名。
	Name string
	// Image 镜像引用。
	Image string
	// State 状态。
	State string
	// Pid 宿主机进程号。
	Pid int
	// ExitCode 退出码。
	ExitCode int
	// CreatedAt 创建时间。
	CreatedAt time.Time
	// StartedAt 启动时间。
	StartedAt time.Time
	// FinishedAt 退出时间。
	FinishedAt time.Time
	// Labels 容器标签。
	Labels map[string]string
	// Env 生效的环境变量。
	Env []string
	// Entrypoint 生效的入口点。
	Entrypoint []string
	// Cmd 生效的命令。
	Cmd []string
	// WorkingDir 工作目录。
	WorkingDir string
	// Warning 非致命告警（如 cgroup 不可用）。
	Warning string
	// cgroupPath 关联的 cgroup 路径，内部使用。
	cgroupPath string
	// containerIp 容器在 bridge 网络上的地址（host/none 模式为空）。
	containerIp string
}

// ResourceLimits 资源限制。
type ResourceLimits struct {
	// CpuLimit CPU 核数。
	CpuLimit float64
	// CpuShares CPU 权重。
	CpuShares int64
	// MemoryLimitMb 内存上限（MB）。
	MemoryLimitMb int64
	// MemoryReservationMb 内存软限制（MB）。
	MemoryReservationMb int64
	// PidsLimit 进程数上限。
	PidsLimit int64
}

// IsZero 判断是否未设置任何限制。
func (l ResourceLimits) IsZero() bool {
	return l.CpuLimit == 0 && l.CpuShares == 0 && l.MemoryLimitMb == 0 &&
		l.MemoryReservationMb == 0 && l.PidsLimit == 0
}

// ContainerStats 容器资源占用。
type ContainerStats struct {
	// CpuPercent CPU 使用率。
	CpuPercent float64
	// MemoryUsageBytes 内存用量。
	MemoryUsageBytes int64
	// MemoryLimitBytes 内存上限。
	MemoryLimitBytes int64
	// MemoryPercent 内存占比。
	MemoryPercent float64
	// Pids 进程数。
	Pids int64
	// NetworkRxBytes 网络接收。
	NetworkRxBytes int64
	// NetworkTxBytes 网络发送。
	NetworkTxBytes int64
	// BlockReadBytes 磁盘读。
	BlockReadBytes int64
	// BlockWriteBytes 磁盘写。
	BlockWriteBytes int64
}

// containerState 引擎内部的容器状态。
type containerState struct {
	// info 对外暴露的信息。
	info *ContainerInfo
	// spec 创建规格。
	spec *ContainerSpec
	// rootfs 合并挂载后的根目录。
	rootfs string
	// upperDir 可写层。
	upperDir string
	// workDir overlayfs work 目录。
	workDir string
	// mergedDir overlayfs 合并挂载点。
	mergedDir string
	// pid 宿主机 PID。
	pid int
	// exitCode 退出码。
	exitCode int
	// startedAt 启动时间。
	startedAt time.Time
	// finishedAt 退出时间。
	finishedAt time.Time
	// logFile 日志路径。
	logFile string
	// cancel 停止监控协程。
	cancel func()
}

// pickEnv 合并镜像与用户环境变量（用户优先）。
func pickEnv(spec *ContainerSpec, meta *ImageMeta) []string {
	env := make(map[string]string, 16)
	env["PATH"] = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	env["HOSTNAME"] = spec.Name
	env["HOME"] = "/root"
	env["TERM"] = "xterm"

	for _, item := range meta.Env {
		if idx := strings.Index(item, "="); idx > 0 {
			env[item[:idx]] = item[idx+1:]
		}
	}
	for _, item := range spec.Env {
		if idx := strings.Index(item, "="); idx > 0 {
			env[item[:idx]] = item[idx+1:]
		}
	}

	result := make([]string, 0, len(env))
	for key, value := range env {
		result = append(result, key+"="+value)
	}
	sortStrings(result)
	return result
}

// pickEntrypoint 选择生效的入口点。
func pickEntrypoint(spec *ContainerSpec, meta *ImageMeta) []string {
	if len(spec.Entrypoint) > 0 {
		return spec.Entrypoint
	}
	return meta.Entrypoint
}

// pickCommand 选择生效的命令。
func pickCommand(spec *ContainerSpec, meta *ImageMeta) []string {
	if len(spec.Command) > 0 {
		return spec.Command
	}
	return meta.Cmd
}

// pickWorkdir 选择工作目录。
func pickWorkdir(spec *ContainerSpec, meta *ImageMeta) string {
	if spec.WorkingDir != "" {
		return spec.WorkingDir
	}
	return meta.WorkingDir
}

// sortStrings 插入排序，元素数量少无需引入 sort 包。
func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j] < items[j-1]; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}
