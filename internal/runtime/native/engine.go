// Package native 实现自研容器引擎。
//
// # 为什么自研而不是调用 Docker
//
// Docker 的容器并不是「虚拟化」，而是 Linux 内核能力的组合：
//
//	namespaces  —— 隔离 PID / 网络 / 挂载 / UTS / IPC / 用户
//	cgroups     —— 限制 CPU / 内存 / 进程数
//	overlayfs   —— 把只读镜像层叠成可写根文件系统
//	pivot_root  —— 把进程根目录切到容器根，脱离宿主机文件系统
//	seccomp/capabilities —— 收敛可用的系统调用
//
// 这五件事都可以直接调用 Linux 系统调用完成，不需要 docker daemon。
// 本包就是把这条链路实现出来，使 xrepo 能独立运行容器。
//
// # 与 Docker Desktop 的对应关系
//
//	Docker Desktop(macOS)  = Linux 虚拟机 + 虚拟机内的 dockerd + containerd + runc
//	本引擎                 =                                （替代 dockerd/containerd）
//
// 本引擎对应 Docker 生态中 runc/containerd 的位置：接收 OCI 规范化的
// 镜像与配置，产出运行中的容器进程。上层（xrepo）负责镜像存储与 API。
//
// # 平台限制（必须明确）
//
// macOS / Windows 内核没有 Linux 的 namespace 与 cgroup，**无法**运行本引擎。
// 这是内核事实，不是实现取舍：Docker Desktop 在 macOS 上也是先起一个
// Linux 虚拟机，再由虚拟机里的守护进程跑这套机制。
// 因此本引擎的编译产物只对 linux/amd64 与 linux/arm64 有效；
// 在其他平台调用会返回 ErrUnsupported，并提示改用 Linux。
package native

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
)

// ErrUnsupported 当前平台不支持自研引擎。
var ErrUnsupported = errors.New(
	"当前系统内核不支持容器（缺少 Linux namespace/cgroup）。" +
		"容器必须在 Linux 上运行；macOS/Windows 需借助 Linux 虚拟机")

// 容器状态常量，语义与 Docker 对齐便于上层复用。
const (
	// StateCreated 已创建未启动。
	StateCreated = "created"
	// StateRunning 运行中。
	StateRunning = "running"
	// StatePaused 已暂停（冻结进程）。
	StatePaused = "paused"
	// StateExited 已退出。
	StateExited = "exited"
)

// Engine 自研容器引擎。
//
// 生命周期：Init 准备根目录 → Create 解包镜像并生成根文件系统
// → Start 用 namespace 启动进程 → Stop/Remove 清理。
type Engine struct {
	// rootDir 引擎工作根目录（存放容器根文件系统、配置、日志）。
	rootDir string
	// resolver 镜像解析器，由上层注入。
	resolver ImageResolver
	// initProgram 容器 init 阶段的可执行文件路径。
	//
	// 留空时使用 /proc/self/exe（适用于 xrepo 主程序自身）。
	// 测试或嵌入式使用时需显式指定，否则 init 阶段不会被触发。
	initProgram string
	// mu 保护 containers 映射。
	mu sync.RWMutex
	// containers 内存中的容器表，键为容器 ID。
	containers map[string]*containerState
}

// New 创建引擎实例。
//
// rootDir 应位于有足够空间的磁盘上，用于存放每个容器的 rootfs
// （overlayfs 的 upper/work 目录）。单个容器会占用与镜像层相当的空间。
func New(rootDir string, resolver ImageResolver) *Engine {
	return &Engine{
		rootDir:    rootDir,
		resolver:   resolver,
		containers: make(map[string]*containerState),
	}
}

// Supported 判断当前平台是否支持自研引擎。
//
// 仅 Linux 内核提供 namespace、cgroup、overlayfs 与 pivot_root。
func Supported() bool {
	return runtime.GOOS == "linux"
}

// CheckSupport 检查平台支持，并给出可操作的提示。
func CheckSupport() error {
	if Supported() {
		return nil
	}
	return fmt.Errorf("%w（当前系统：%s/%s）", ErrUnsupported, runtime.GOOS, runtime.GOARCH)
}

// Name 返回驱动名称。
func (e *Engine) Name() string {
	return "native"
}

// SetInitProgram 设置容器 init 阶段的可执行文件。
//
// 使用场景：引擎被链接进非 xrepo 主程序时（测试、嵌入式集成），
// 必须显式指定包含 init 分支的可执行文件路径。
func (e *Engine) SetInitProgram(path string) {
	e.initProgram = path
}

// RootDir 返回引擎工作目录。
func (e *Engine) RootDir() string {
	return e.rootDir
}

// RenameContainer 重命名容器（docker rename 语义）。
//
// 运行中的容器也可改名（与 docker 一致）；引擎内表与容器 hostname
// 保持原名——hostname 变更会影响运行中进程的感知，docker 同样只在
// 重建时更新。
func (e *Engine) RenameContainer(ctx context.Context, idOrName, newName string) error {
	if newName == "" {
		return fmt.Errorf("新名称不能为空")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var target *containerState
	for _, state := range e.containers {
		if state.info.Id == idOrName || state.info.Name == idOrName {
			target = state
			break
		}
	}
	if target == nil {
		return fmt.Errorf("容器 %s 不存在", idOrName)
	}
	for _, state := range e.containers {
		if state.info.Id != target.info.Id && state.info.Name == newName {
			return fmt.Errorf("容器名 %s 已存在", newName)
		}
	}
	target.info.Name = newName
	return nil
}


// StateOf 按名称或 ID 返回容器内部状态（exec 等精细操作用）。
//
// stateOf 的实现在 lifecycle.go（Linux 限定）；非 Linux 平台
// 容器功能不可用，此方法返回明确错误。
func (e *Engine) StateOf(ctx context.Context, idOrName string) (*containerState, error) {
	return e.stateOfPlatform(ctx, idOrName)
}
