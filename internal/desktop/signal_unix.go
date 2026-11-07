//go:build !windows

package desktop

import (
	"syscall"
)

// syscallSignalZero 返回用于探测进程是否存活的信号 0。
func syscallSignalZero() syscall.Signal {
	return syscall.Signal(0)
}
