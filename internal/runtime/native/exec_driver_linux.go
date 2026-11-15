//go:build linux

package native

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"os/exec"
	"syscall"
)

// ExecContainer 在容器内执行命令（docker exec 语义）。
//
// 实现路径：父进程打开容器 init 的 pid/net/ipc/uts 四个 namespace fd
// 作为 ExtraFiles 传给子进程，并以 SysProcAttr.Chroot 将子进程根切到
// 容器 rootfs；子进程 setns 四个 namespace、挂载 proc/dev、切用户后
// exec 目标命令（见 exec_linux.go runExecStageSetns）。
func (d *Driver) ExecContainer(ctx context.Context, idOrName string,
	command []string, user, workdir string, env []string) (string, int, error) {
	state, err := d.engine.StateOf(ctx, idOrName)
	if err != nil {
		return "", -1, err
	}
	if state.pid <= 0 {
		return "", -1, fmt.Errorf("容器 %s 未在运行", idOrName)
	}

	// 打开容器各 namespace fd（进程退出后 /proc/<pid>/ns 会消失）。
	nsFiles := make([]*os.File, 0, 4)
	var nsFds execNsFds
	for i, nsName := range []string{"pid", "net", "ipc", "uts"} {
		fdFile, openErr := os.Open(fmt.Sprintf("/proc/%d/ns/%s", state.pid, nsName))
		if openErr != nil {
			for _, f := range nsFiles {
				_ = f.Close()
			}
			return "", -1, fmt.Errorf("打开容器 %s namespace 失败: %w", nsName, openErr)
		}
		switch i {
		case 0:
			nsFds.PidFd = 3 + i
		case 1:
			nsFds.NetFd = 3 + i
		case 2:
			nsFds.IpcFd = 3 + i
		case 3:
			nsFds.UtsFd = 3 + i
		}
		nsFiles = append(nsFiles, fdFile)
	}
	defer func() {
		for _, f := range nsFiles {
			_ = f.Close()
		}
	}()

	spec := execSpec{
		Command: command,
		WorkDir: workdir,
		User:    user,
		Env:     env,
		NsFds:   nsFds,
	}
	specJSON, jsonErr := json.Marshal(spec)
	if jsonErr != nil {
		for _, f := range nsFiles {
			_ = f.Close()
		}
		return "", -1, jsonErr
	}

	// 引擎二进制必须存在于容器 rootfs 内（chroot 后按容器路径查找）：
	// 复制自身到 /tmp/.xrepo-exec，exec 完成后清理。
	execInContainer := "/tmp/.xrepo-exec"
	if err := os.MkdirAll(filepath.Join(state.rootfs, "tmp"), 0o755); err != nil {
		return "", -1, fmt.Errorf("创建容器 tmp 目录失败: %w", err)
	}
	selfData, selfErr := os.ReadFile("/proc/self/exe")
	if selfErr != nil {
		return "", -1, fmt.Errorf("读取引擎二进制失败: %w", selfErr)
	}
	if err := os.WriteFile(filepath.Join(state.rootfs, execInContainer),
		selfData, 0o755); err != nil {
		return "", -1, fmt.Errorf("写入 exec 载体失败: %w", err)
	}

	cmd := exec.Command(execInContainer, execStageArg, string(specJSON))
	cmd.ExtraFiles = nsFiles
	// 独立 mount namespace（隔离 exec 期的 proc/dev 挂载）+ chroot
	// 到容器 rootfs。不加入容器的 mnt ns（多线程 setns mnt 会 EINVAL）。
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: syscall.CLONE_NEWNS,
		Chroot:     state.rootfs,
		Setpgid:    true,
	}

	output, err := cmd.CombinedOutput()
	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return string(output), -1, fmt.Errorf("exec 执行失败: %w", err)
		}
	}
	// 清理载体（尽力而为；写入落在容器可写层）。
	_ = os.Remove(filepath.Join(state.rootfs, execInContainer))
	return string(output), exitCode, nil
}


// 非 Linux 平台的 stub 在 exec_driver_other.go。
