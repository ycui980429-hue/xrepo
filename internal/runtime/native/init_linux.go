//go:build linux

package native

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// 容器 init 阶段的环境标识。
//
// 原理：引擎以 /proc/self/exe 重新执行自身，用一个特殊首参数进入
// "init 模式"。此时进程已在新 namespace 中（由 exec 时的 Cloneflags
// 保证），可以安全地做 pivot_root 与挂载，然后 exec 容器真正的命令。
//
// 这对应 runc 的 init 进程职责，也是 Docker 容器里 PID 1 的由来。
const initStageArg = "__native_init__"

// IsInitStage 判断当前进程是否应作为容器 init 运行。
//
// main 函数启动时先调用它：若是 init 模式，执行 initContainer 并退出，
// 不进入正常的服务/命令行流程。
func IsInitStage(args []string) bool {
	return len(args) > 1 && args[1] == initStageArg
}

// RunInitStage 执行容器 init 逻辑，正常情况下不会返回（会 exec 替换进程）。
//
// 参数形式：key=value，由 containerInitArgs 生成。
func RunInitStage(args []string) error {
	params := make(map[string]string, 8)
	for _, arg := range args[2:] {
		if idx := strings.Index(arg, "="); idx > 0 {
			params[arg[:idx]] = arg[idx+1:]
		}
	}

	rootfs := params["rootfs"]
	if rootfs == "" {
		return fmt.Errorf("init 阶段缺少 rootfs 参数")
	}

	// 诊断输出：init 各阶段进度写入 stderr（重定向到容器日志），
	// 便于排查容器启动卡住的问题。
	trace := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "[init] "+format+"\n", args...)
	}
	trace("开始初始化 rootfs=%s", rootfs)

	// 1. 设置 hostname（UTS namespace 已隔离，不影响宿主机）。
	if hostname := params["hostname"]; hostname != "" {
		_ = syscall.Sethostname([]byte(hostname))
	}
	trace("设置 hostname 完成")

	// 2. 把挂载传播设为 private：避免容器内的挂载事件传回宿主机。
	//    这是 pivot_root 前的必要步骤，否则 pivot_root 会失败。
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("设置挂载传播失败: %w", err)
	}
	trace("设置挂载传播完成")

	// 3. 绑定挂载 rootfs 到自身：pivot_root 要求新根是一个挂载点。
	if err := syscall.Mount(rootfs, rootfs, "bind", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
		return fmt.Errorf("绑定挂载 rootfs 失败: %w", err)
	}
	trace("绑定挂载 rootfs 完成")

	// 3.5 应用卷挂载：宿主（VM）目录绑定进容器根文件系统。
	// 必须在 pivot_root 之前——挂到 rootfs 挂载子树上的绑定挂载
	// 会随 pivot 进入新根；只读卷通过重挂载收紧。
	if err := applyMounts(rootfs, params["mounts"]); err != nil {
		return err
	}

	// 4. pivot_root：把进程根目录切换到容器 rootfs。
	//    旧根挂到 rootfs/.pivot_old，切换后再卸载，彻底脱离宿主机文件系统。
	pivotDir := filepath.Join(rootfs, ".pivot_old")
	pivotErr := func() error {
		if err := os.MkdirAll(pivotDir, 0o700); err != nil {
			return fmt.Errorf("创建 pivot 目录失败: %w", err)
		}
		return syscall.PivotRoot(rootfs, pivotDir)
	}()
	if pivotErr != nil {
		// pivot_root 在特殊根环境（如 initramfs tmpfs 上的 rootfs）会被
		// 内核以 EINVAL 拒绝：新根与当前根处于同一文件系统。此时退回
		// chroot——隔离弱于 pivot_root（宿主路径理论上可经特殊手段
		// 逃逸），但在一次性 VM 内运行的容器场景中该弱化可以接受。
		if err := chrootInto(rootfs); err != nil {
			return fmt.Errorf("pivot_root 与 chroot 均失败: pivot=%v, chroot=%w", pivotErr, err)
		}
	} else {
		// pivot 成功：切换工作目录到新根并卸载旧根，彻底脱离宿主文件系统。
		if err := os.Chdir("/"); err != nil {
			return fmt.Errorf("切换根目录失败: %w", err)
		}
		_ = syscall.Unmount("/.pivot_old", syscall.MNT_DETACH)
		_ = os.Remove("/.pivot_old")
	}
	trace("根文件系统切换完成")

	// 5. 切换工作目录到新根。
	if err := os.Chdir("/"); err != nil {
		return fmt.Errorf("切换根目录失败: %w", err)
	}

	// 6. 卸载旧根，使宿主机文件系统完全不可见。
	oldRoot := "/.pivot_old"
	_ = syscall.Unmount(oldRoot, syscall.MNT_DETACH)
	_ = os.Remove(oldRoot)

	// 7. 挂载容器必需的虚拟文件系统。
	trace("准备挂载虚拟文件系统")
	if err := mountEssentialFilesystems(); err != nil {
		return err
	}
	trace("虚拟文件系统挂载完成")

	// 8. 进入工作目录。
	if workdir := params["workdir"]; workdir != "" {
		if err := os.MkdirAll(workdir, 0o755); err == nil {
			_ = os.Chdir(workdir)
		}
	}

	// 9. 解析要执行的命令。
	entrypoint := decodeArgs(params["entrypoint"])
	command := decodeArgs(params["cmd"])
	fullCommand := append(append([]string{}, entrypoint...), command...)
	if len(fullCommand) == 0 {
		return fmt.Errorf("镜像未定义启动命令，请通过 command 指定")
	}

	// 9.5 安全基线：裁剪 capabilities + 禁止提权（方案 §5）。
	// 必须在挂载与 pivot 之后（需要 CAP_SYS_ADMIN），exec 之前。
	if err := applySecurityBaseline(); err != nil {
		return err
	}
	trace("安全基线已施加（capabilities 白名单 + no_new_privs）")

	// 10. exec 替换当前进程：容器内 1 号进程即为目标程序。
	//     使用 syscall.Exec 保证 PID 不变（保持 PID 1 语义，
	//     使容器内信号处理与 docker 行为一致）。
	path, err := lookPathInRoot(fullCommand[0])
	if err != nil {
		return fmt.Errorf("找不到可执行文件 %s: %w", fullCommand[0], err)
	}
	trace("准备执行 %s（参数 %v）", path, fullCommand)

	if err := syscall.Exec(path, fullCommand, os.Environ()); err != nil {
		// ENOENT 有两种可能：文件不存在，或动态链接器缺失。
		// 后者在容器场景非常常见（rootfs 里没有 libc），必须区分提示。
		if errors.Is(err, syscall.ENOENT) {
			if isDynamicBinary(path) {
				return fmt.Errorf(
					"执行容器命令失败: %s 是动态链接的，但镜像中缺少动态链接器与依赖库。\n"+
						"请使用包含完整依赖的镜像，或改用静态链接的二进制", path)
			}
			return fmt.Errorf("执行容器命令失败: %s 不存在", path)
		}
		return fmt.Errorf("执行容器命令失败: %w", err)
	}
	trace("exec 成功（不应到达此处）")
	return nil // 不会到达
}

// isDynamicBinary 判断可执行文件是否依赖动态链接器。
//
// 实现：读取 ELF 头，检查是否有 PT_INTERP 段（动态链接器路径）。
// 有该段说明是动态链接，容器 rootfs 缺 libc 时 exec 会返回 ENOENT。
func isDynamicBinary(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()

	header := make([]byte, 64)
	if _, err := io.ReadFull(file, header); err != nil {
		return false
	}

	// 校验 ELF 魔数。
	if header[0] != 0x7f || header[1] != 'E' || header[2] != 'L' || header[3] != 'F' {
		return false
	}

	// ELF64 的 e_phoff 在偏移 32（8 字节），e_phentsize 在 54（2 字节），e_phnum 在 56（2 字节）。
	phoff := binary.LittleEndian.Uint64(header[32:40])
	phentsize := binary.LittleEndian.Uint16(header[54:56])
	phnum := binary.LittleEndian.Uint16(header[56:58])

	if phoff == 0 || phnum == 0 {
		return false
	}

	// 逐个读程序头找 PT_INTERP（类型 3）。
	if _, err := file.Seek(int64(phoff), io.SeekStart); err != nil {
		return false
	}
	phdr := make([]byte, phentsize)
	for i := 0; i < int(phnum); i++ {
		if _, err := io.ReadFull(file, phdr); err != nil {
			return false
		}
		// ELF64 的 p_type 在偏移 0（4 字节）。
		if binary.LittleEndian.Uint32(phdr[0:4]) == 3 {
			return true
		}
	}
	return false
}

// mountEssentialFilesystems 挂载容器内必需的虚拟文件系统。
//
// 说明：这些不是真实磁盘内容，而是内核视图，必须显式挂载：
//   - /proc  ：进程信息（ps、top 依赖）
//   - /dev   ：设备节点（tmpfs + 绑定几个必要的）
//   - /dev/pts：伪终端
//   - /sys   ：内核对象（只读）
func mountEssentialFilesystems() error {
	// /proc
	if err := os.MkdirAll("/proc", 0o555); err == nil {
		if err := syscall.Mount("proc", "/proc", "proc", 0, ""); err != nil {
			return fmt.Errorf("挂载 /proc 失败: %w", err)
		}
	}

	// /dev 作为 tmpfs，再绑定必要设备。
	if err := os.MkdirAll("/dev", 0o755); err == nil {
		if err := syscall.Mount("tmpfs", "/dev", "tmpfs",
			syscall.MS_NOSUID|syscall.MS_STRICTATIME, "mode=755,size=65536k"); err != nil {
			return fmt.Errorf("挂载 /dev 失败: %w", err)
		}

		// 设备节点创建与绑定挂载期间临时清零 umask：
		// 否则 0o666 会被默认 umask 022 剥成 0o644，非 root 进程
		// 无法使用 /dev/null 等（nginx worker 即因此异常）。
		oldUmask := syscall.Umask(0)
		defer syscall.Umask(oldUmask)

		// 绑定挂载宿主机的基础设备节点。
		devices := []string{"null", "zero", "full", "random", "urandom", "tty", "console"}
		for _, device := range devices {
			source := "/dev/" + device
			target := "/dev/" + device
			// 挂载点必须先存在（tmpfs 是空的）。
			if _, err := os.Stat(target); os.IsNotExist(err) {
				if createErr := syscall.Mknod(target, syscall.S_IFCHR|0o666, deviceNumber(device)); createErr != nil {
					continue
				}
			}
			// 源节点若带 0644 等受限模式（引擎侧 init 的 umask 遗留），
			// 绑定挂载后原样透传给容器，先归一到 docker 语义的 0666。
			_ = os.Chmod(source, 0o666)
			_ = syscall.Mount(source, target, "", syscall.MS_BIND, "")
		}

		// stdio 语义链接（与 docker 一致）：镜像内的 /var/log/nginx/access.log
		// 等符号链接指向 /dev/stdout，缺失时 nginx 等服务日志链路断裂。
		_ = os.Symlink("/proc/self/fd", "/dev/fd")
		_ = os.Symlink("/proc/self/fd/0", "/dev/stdin")
		_ = os.Symlink("/proc/self/fd/1", "/dev/stdout")
		_ = os.Symlink("/proc/self/fd/2", "/dev/stderr")

		// /dev/pts
		if err := os.MkdirAll("/dev/pts", 0o755); err == nil {
			_ = syscall.Mount("devpts", "/dev/pts", "devpts", 0,
				"newinstance,ptmxmode=0666,mode=0620")
		}

		// /dev/shm
		if err := os.MkdirAll("/dev/shm", 0o1777); err == nil {
			_ = syscall.Mount("shm", "/dev/shm", "tmpfs",
				syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_STRICTATIME, "mode=1777,size=65536k")
		}
	}

	// /sys 只读挂载。
	if err := os.MkdirAll("/sys", 0o555); err == nil {
		_ = syscall.Mount("sysfs", "/sys", "sysfs",
			syscall.MS_RDONLY|syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "")
	}
	return nil
}

// deviceNumber 返回常见字符设备的主次设备号。
func deviceNumber(device string) int {
	switch device {
	case "null":
		return int((1 << 8) | 3)
	case "zero":
		return int((1 << 8) | 5)
	case "full":
		return int((1 << 8) | 7)
	case "random":
		return int((1 << 8) | 8)
	case "urandom":
		return int((1 << 8) | 9)
	case "tty":
		return int((5 << 8) | 0)
	case "console":
		return int((5 << 8) | 1)
	default:
		return int((1 << 8) | 3)
	}
}

// lookPathInRoot 在容器根文件系统内查找可执行文件。
//
// 说明：此时进程已 pivot_root，直接用 PATH 环境变量查找即可，
// 但若命令是绝对路径则直接返回。
func lookPathInRoot(name string) (string, error) {
	if strings.Contains(name, "/") {
		if info, err := os.Stat(name); err == nil && !info.IsDir() {
			return name, nil
		}
		return "", fmt.Errorf("文件不存在或不可执行")
	}

	pathEnv := os.Getenv("PATH")
	if pathEnv == "" {
		pathEnv = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	}

	for _, dir := range strings.Split(pathEnv, ":") {
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		// 检查可执行位。
		if info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("在 PATH 中未找到 %s", name)
}

// chrootInto 把进程根目录切换到 rootfs（pivot_root 的降级路径）。
//
// rootfs 在此之前已完成绑定挂载（自身即挂载点），chdir 进入后
// 以 "." 为新根做 chroot 即可，避免路径拼接歧义。
func chrootInto(rootfs string) error {
	if err := os.Chdir(rootfs); err != nil {
		return fmt.Errorf("进入新根失败: %w", err)
	}
	if err := syscall.Chroot("."); err != nil {
		return fmt.Errorf("chroot 失败（需要 CAP_SYS_ADMIN）: %w", err)
	}
	return os.Chdir("/")
}

// applyMounts 把宿主（VM）目录绑定挂载进容器根文件系统。
//
// mounts 格式：source:target:mode;source:target:mode（mode 为 ro/rw）。
// 前置条件：rootfs 已完成绑定挂载（第 3 步），本函数的挂载都落在
// rootfs 挂载子树上，pivot_root 后随新根一起生效。
func applyMounts(rootfs, mountsParam string) error {
	if mountsParam == "" {
		return nil
	}
	for _, part := range strings.Split(mountsParam, ";") {
		fields := strings.Split(part, ":")
		if len(fields) < 2 {
			continue
		}
		source, target := fields[0], fields[1]
		readOnly := len(fields) >= 3 && fields[2] == "ro"

		// 源目录缺则自动创建：与 docker -v 的宿主目录语义一致
		//（VM 场景的「宿主」是虚拟机文件系统，用户无法预先 mkdir）。
		if err := os.MkdirAll(source, 0o755); err != nil {
			return fmt.Errorf("创建卷源目录失败 %s: %w", source, err)
		}
		// 目录链权限兜底：容器内进程常以非 root 运行（如 nginx 的
		// worker 用户），目录链上任一 0750/0700 都会表现为 403/拒绝
		// 而不是「文件不存在」，极难排查（实测踩坑）。
		_ = os.Chmod(source, 0o755)
		// 挂载点：镜像内可能已存在（如 nginx 的 html 目录），缺则创建。
		if err := os.MkdirAll(filepath.Join(rootfs, target), 0o755); err != nil {
			return fmt.Errorf("创建挂载点失败 %s: %w", target, err)
		}
		if err := syscall.Mount(source, filepath.Join(rootfs, target),
			"bind", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
			return fmt.Errorf("绑定挂载 %s → %s 失败: %w", source, target, err)
		}
		if readOnly {
			// 只读卷：bind 后重挂收紧为只读（一步 MS_BIND|MS_RDONLY 不生效）。
			_ = syscall.Mount("", filepath.Join(rootfs, target), "",
				syscall.MS_BIND|syscall.MS_RDONLY|syscall.MS_REC|syscall.MS_REMOUNT, "")
		}
	}
	return nil
}
