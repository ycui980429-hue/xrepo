//go:build !linux

package native

import (
	"errors"
	"os"
	"runtime"
)

// 占位的信号常量（非 Linux 平台不会被实际使用）。
const (
	pauseSignal  = 0
	resumeSignal = 0
)

// signalProcess 在非 Linux 平台返回不支持错误。
func signalProcess(pid int, signal int) error {
	return unsupportedError("发送信号")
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

// cgroupVersion 返回空串（非 Linux 无 cgroup）。
func cgroupVersion() string {
	return ""
}

// detectBackingFs 返回空串（非 Linux 无 /proc/mounts）。
func detectBackingFs(path string) string {
	return ""
}

var _ = errors.Is

// runtimeNumCPU 返回可用 CPU 核数。
func runtimeNumCPU() int {
	return runtime.NumCPU()
}

// totalMemoryBytes 非 Linux 平台返回 0（无 /proc/meminfo）。
func totalMemoryBytes() int64 {
	return 0
}
