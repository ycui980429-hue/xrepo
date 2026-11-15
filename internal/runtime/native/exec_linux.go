//go:build linux

package native

// exec_linux.go 容器内执行命令的 Linux 实现。
//
// 关键约束：setns(mnt) 在多线程 Go 进程里返回 EINVAL（内核限制：
// 加入 mount namespace 要求调用者单线程）。因此这里不用 setns(mnt)，
// 而是：父进程把容器的 pid/net/ipc/uts namespace 以 ExtraFiles 传给
// 子进程，子进程 setns 这四个（均允许多线程调用方），再以 chroot
// 进入容器 rootfs（父进程通过 SysProcAttr.Chroot 在 fork 时完成），
// 挂载自己的 /proc 与 /dev 后 exec 目标命令。
//
// 语义与 docker exec 一致：共享容器的 PID/网络/IPC/UTS 空间，
// 文件系统为容器 rootfs，挂载的 /proc 为本 exec 进程私有。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// runExecStageSetns exec 阶段：join 容器的 pid/net/ipc/uts，挂载
// proc/dev，切换用户与目录后 exec 命令。
func runExecStageSetns(args []string) error {
	if len(args) < 3 {
		return fmt.Errorf("exec 阶段参数不完整")
	}
	var spec execSpec
	if err := json.Unmarshal([]byte(args[2]), &spec); err != nil {
		return fmt.Errorf("解析 exec 参数失败: %w", err)
	}
	if len(spec.Command) == 0 || spec.NsFds.PidFd <= 0 {
		return fmt.Errorf("exec 参数缺失")
	}

	// 1. join 容器的 pid / net / ipc / uts（顺序无严格要求，
	//    mnt 通过父进程的 chroot 处理）。
	for _, step := range []struct {
		name string
		fd   int
		flag uintptr
	}{
		{"pid", spec.NsFds.PidFd, 0x20000000},
		{"net", spec.NsFds.NetFd, 0x40000000},
		{"ipc", spec.NsFds.IpcFd, 0x08000000},
		{"uts", spec.NsFds.UtsFd, 0x04000000},
	} {
		if step.fd <= 0 {
			continue
		}
		// unix.Setns 按目标架构取正确的系统调用号（arm64=268、amd64=308）。
		// 此前硬编码 0x173 在 arm64 上不存在，内核返回 ENOSYS。
		if err := unix.Setns(step.fd, int(step.flag)); err != nil {
			return fmt.Errorf("setns %s 失败: %w", step.name, err)
		}
		_ = syscall.Close(step.fd)
	}

	// 2. 挂载容器运行必需的虚拟文件系统（本 exec 进程私有的实例）。
	if err := mountEssentialFilesystems(); err != nil {
		return fmt.Errorf("挂载 /proc /dev 失败: %w", err)
	}

	// 3. 用户切换（可选）。
	if spec.User != "" {
		uid, gid := parseUser(spec.User)
		if gid > 0 {
			_ = syscall.Setgid(gid)
		}
		if uid > 0 {
			_ = syscall.Setuid(uid)
		}
	}

	if spec.WorkDir != "" {
		_ = os.Chdir(spec.WorkDir)
	}

	env := os.Environ()
	for _, kv := range spec.Env {
		env = append(env, kv)
	}
	argv0, err := lookPathIn(spec.Command[0])
	if err != nil {
		return err
	}
	return syscall.Exec(argv0, spec.Command, env)
}

// lookPathIn 在 PATH 与常见 bin 目录中查找可执行文件。
func lookPathIn(name string) (string, error) {
	if strings.Contains(name, "/") {
		return filepath.Clean(name), nil
	}
	for _, dir := range []string{
		"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin",
	} {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("在 PATH 中找不到 %s", name)
}

// parseUser 解析 "uid[:gid]"（数字优先）。
func parseUser(spec string) (int, int) {
	parts := strings.SplitN(spec, ":", 2)
	uid := atoiOrZero(parts[0])
	gid := uid
	if len(parts) > 1 {
		gid = atoiOrZero(parts[1])
	}
	return uid, gid
}

// atoiOrZero 字符串转数字，失败返回 0。
func atoiOrZero(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}
