//go:build windows

package desktop

import "syscall"

// syscallSignalZero Windows 上信号 0 语义不同，返回 0 表示仅探测。
func syscallSignalZero() syscall.Signal {
	return syscall.Signal(0)
}
