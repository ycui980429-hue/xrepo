//go:build linux

package native

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 容器默认路径常量。
const (
	// containerRootfsName 合并挂载点目录名。
	containerRootfsName = "merged"
	// containerLogName 容器日志文件名。
	containerLogName = "container.log"
	// containerExitedName 退出码记录文件名。
	containerExitedName = "exitcode"
)

// startContainer 启动容器进程。
//
// 这是整个引擎的核心，对标 runc 的 start 流程：
//
//  1. fork 子进程，并让它在新的一批 namespace 中执行
//     （CLONE_NEWNS/PID/IPC/UTS/NET 等）；
//  2. 子进程通过 pivot_root 把根目录切到容器 rootfs，
//     脱离宿主机文件系统（这是"容器看不到宿主机文件"的关键）；
//  3. 挂载 /proc、/dev、/dev/pts、/sys 等基础文件系统；
//  4. 设置 hostname、环境变量、工作目录；
//  5. exec 容器内 1 号进程；
//  6. 父进程把 PID 写入 cgroup 完成资源限额。
//
// 实现方式：用 /proc/self/exe 作为 re-exec 入口，让子进程以
// "init 阶段"参数重新执行自己，从而在 Go 运行时初始化后仍能安全地
// 调用 setsid/setns 等系统调用（Go 的多线程模型下不能直接 fork）。
func (e *Engine) startContainer(ctx context.Context, state *containerState) error {
	spec := state.spec

	// 准备日志文件：容器 stdout/stderr 重定向到文件，语义与 docker logs 一致。
	logPath := filepath.Join(e.rootDir, "containers", state.info.Id, containerLogName)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return fmt.Errorf("创建日志文件失败: %w", err)
	}
	state.logFile = logPath

	// 通过 re-exec 进入 init 阶段。
	// 说明：不能用 syscall.ForkExec 直接带 CLONE_NEWPID，因为 Go 运行时
	// 已启动多线程，fork 后只能执行 async-signal-safe 代码。改用
	// exec.Cmd 设置 SysProcAttr 由内核在 exec 时完成 namespace 创建。
	initArgs := append([]string{"__native_init__"}, containerInitArgs(state)...)

	// 确定 re-exec 的目标可执行文件。
	//
	// 为什么不能直接用 /proc/self/exe：单元测试或库使用者可能把引擎链接
	// 进其他程序（如测试二进制），此时 /proc/self/exe 指向测试程序而非
	// xrepo 主程序，init 阶段永远不会被触发，容器会"启动"却什么都不做。
	//
	// 因此优先使用显式配置的 init 程序，其次回退到 /proc/self/exe。
	initProgram := e.initProgram
	if initProgram == "" {
		initProgram = "/proc/self/exe"
	}
	cmd := exec.Command(initProgram, initArgs...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Stdin = nil

	// 环境变量：镜像内置 + 用户覆盖，并补默认 PATH。
	cmd.Env = state.info.Env

	// 关键：SysProcAttr 配置 namespace 隔离。
	// 网络模式：host 共享 VM 的网络栈（端口转发的前提——容器直接绑在
	// VM 地址上）；其余模式创建独立 netns（当前仅回环，veth+bridge 在
	// M2 后续增量，届时 host 模式仍是可选项）。
	var cloneflags uintptr = syscall.CLONE_NEWNS |
		// 新的 PID namespace：容器内 1 号进程看不到宿主机进程。
		syscall.CLONE_NEWPID |
		// 新的 UTS namespace：可独立设置 hostname。
		syscall.CLONE_NEWUTS |
		// 新的 IPC namespace：独立信号量与共享内存。
		syscall.CLONE_NEWIPC
	if spec.NetworkMode != "host" {
		// 新的网络 namespace：独立网络栈。
		cloneflags |= syscall.CLONE_NEWNET
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: cloneflags,
		// 父进程在子进程 exec 后不要在父子间共享文件描述符。
		Setpgid: true,
	}

	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return fmt.Errorf("启动容器进程失败: %w", err)
	}

	state.pid = cmd.Process.Pid
	state.startedAt = time.Now()
	state.info.State = StateRunning
	state.info.Pid = state.pid

	// 容器网络：bridge 模式下建立 veth、分配 IP、配置路由与端口映射。
	// 失败时停止容器并返回明确错误——网络不通却显示"运行中"会误导用户。
	if spec.NetworkMode != "host" && spec.NetworkMode != "none" {
		if err := ensureBridgeNetwork(); err != nil {
			_ = terminateProcess(state.pid)
			_ = logFile.Close()
			return fmt.Errorf("初始化默认网络失败: %w", err)
		}
		containerIp, ipErr := allocateContainerIP(state.info.Id)
		if ipErr != nil {
			_ = terminateProcess(state.pid)
			_ = logFile.Close()
			return ipErr
		}
		if netErr := setupContainerNetwork(state.pid, state.info.Id, containerIp); netErr != nil {
			teardownContainerNetwork(state.info.Id)
			_ = terminateProcess(state.pid)
			_ = logFile.Close()
			return fmt.Errorf("配置容器网络失败: %w", netErr)
		}
		state.info.containerIp = containerIp
		// 端口映射：nftables DNAT。
		for _, binding := range spec.Ports {
			if binding.HostPort <= 0 || binding.ContainerPort <= 0 {
				continue
			}
			if fwdErr := portForward(containerIp, binding.HostPort, binding.ContainerPort); fwdErr != nil {
				state.info.Warning = "端口映射未生效: " + fwdErr.Error()
			}
		}
	}

	// 写入 cgroup 施加资源限制（对标 docker run --cpus/--memory/--pids-limit）。
	cgroupPath, cgErr := applyCgroupLimits(state.pid, state.info.Name, spec.Limits)
	if cgErr != nil {
		// cgroup 失败不终止容器：受限环境（如容器内嵌套）可能没有 cgroup 写权限。
		// 但要明确告知，避免用户以为限额已生效。
		state.info.Warning = "资源限制未生效: " + cgErr.Error()
	}
	state.info.cgroupPath = cgroupPath

	// 启动监控协程：等待进程退出并记录退出码。
	waitCtx, cancel := context.WithCancel(context.Background())
	state.cancel = cancel
	go e.waitProcess(waitCtx, state, cmd, logFile)

	return nil
}

// containerInitArgs 构造 init 阶段参数。
//
// 这些参数由子进程（本程序的 init 分支）解析，用于完成 pivot_root
// 与挂载操作后再 exec 真正的容器命令。
func containerInitArgs(state *containerState) []string {
	rootfs := filepath.Join(state.rootfs)
	args := []string{
		"rootfs=" + rootfs,
		"hostname=" + state.info.Name,
	}
	// 入口命令取自 info（Create 阶段已合并镜像默认值与用户覆盖），
	// 不能用 spec——spec 只含用户显式传的部分，镜像的 Cmd/Entrypoint 在 info 里。
	if encoded := encodeArgs(state.info.Cmd); encoded != "" {
		args = append(args, "cmd="+encoded)
	}
	if encoded := encodeArgs(state.info.Entrypoint); encoded != "" {
		args = append(args, "entrypoint="+encoded)
	}
	if state.info.WorkingDir != "" {
		args = append(args, "workdir="+state.info.WorkingDir)
	}
	if state.spec.User != "" {
		args = append(args, "user="+state.spec.User)
	}
	// 卷挂载列表：source:target:mode，分号分隔（逗号留给数组编码）。
	if len(state.spec.Mounts) > 0 {
		parts := make([]string, 0, len(state.spec.Mounts))
		for _, m := range state.spec.Mounts {
			mode := "rw"
			if m.ReadOnly {
				mode = "ro"
			}
			parts = append(parts, m.Source+":"+m.Target+":"+mode)
		}
		args = append(args, "mounts="+strings.Join(parts, ";"))
	}
	return args
}

// waitProcess 等待容器进程退出并更新状态。
func (e *Engine) waitProcess(ctx context.Context, state *containerState, cmd *exec.Cmd, logFile *os.File) {
	err := cmd.Wait()
	_ = logFile.Close()

	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = 1
		}
	}

	e.mu.Lock()
	state.exitCode = exitCode
	state.finishedAt = time.Now()
	state.info.State = StateExited
	state.info.ExitCode = exitCode
	state.info.FinishedAt = state.finishedAt
	e.mu.Unlock()

	// 记录退出码到文件，供进程重启后恢复状态（引擎重启场景）。
	exitPath := filepath.Join(e.rootDir, "containers", state.info.Id, containerExitedName)
	_ = os.WriteFile(exitPath, []byte(strconv.Itoa(exitCode)), 0o640)

	// 清理 cgroup。
	if state.info.cgroupPath != "" {
		removeCgroup(state.info.cgroupPath)
	}

	<-ctx.Done()
}

// encodeArgs 把参数列表编码为可安全传给 init 的字符串。
//
// 使用换行分隔：容器命令参数极少包含换行，且避免引入 base64 依赖。
func encodeArgs(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return strings.Join(args, "\x1f") // ASCII Unit Separator，不会出现在正常参数中
}

// decodeArgs 解析 init 阶段的参数列表。
func decodeArgs(encoded string) []string {
	if encoded == "" {
		return nil
	}
	return strings.Split(encoded, "\x1f")
}
