//go:build linux

package native

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// pauseSignal 暂停容器用的信号。
const pauseSignal = syscall.SIGSTOP

// resumeSignal 恢复容器用的信号。
const resumeSignal = syscall.SIGCONT

// signalProcess 向进程发送信号。
func signalProcess(pid int, signal syscall.Signal) error {
	if pid <= 0 {
		return fmt.Errorf("容器未在运行")
	}
	if err := syscall.Kill(pid, signal); err != nil {
		return fmt.Errorf("发送信号失败: %w", err)
	}
	return nil
}

// ensureDirWritable 检查目录可写。
func ensureDirWritable(dir string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	probe := dir + "/.write-probe"
	if err := os.WriteFile(probe, []byte("ok"), 0o600); err != nil {
		return err
	}
	return os.Remove(probe)
}

// runtimeArch 返回 CPU 架构。
func runtimeArch() string {
	return runtime.GOARCH
}

// cgroupVersion 返回 cgroup 版本字符串。
func cgroupVersion() string {
	if isCgroupV2() {
		return "2"
	}
	return "1"
}

// runtimeNumCPU 返回可用 CPU 核数。
func runtimeNumCPU() int {
	return runtime.NumCPU()
}

// totalMemoryBytes 读取系统总内存。
func totalMemoryBytes() int64 {
	content, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(content), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		value, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		return value * 1024 // kB → 字节
	}
	return 0
}

// detectBackingFs 探测指定目录所在文件系统类型。
//
// 用途：overlayfs 的配额能力依赖底层文件系统（xfs 支持项目配额，ext4 不支持），
// 与 Docker 的 diskLimitSupported 判定同源。
func detectBackingFs(path string) string {
	content, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return ""
	}

	// 找到挂载点最长的匹配项（最具体的挂载）。
	bestFs := ""
	bestLen := 0
	for _, line := range strings.Split(string(content), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		mountPoint := fields[1]
		if !strings.HasPrefix(path, mountPoint) {
			continue
		}
		if len(mountPoint) > bestLen {
			bestLen = len(mountPoint)
			bestFs = fields[2]
		}
	}
	return bestFs
}
