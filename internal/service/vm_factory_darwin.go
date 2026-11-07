//go:build darwin && cgo

package service

import (
	"fmt"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/runtime"
)

// vmDriverFactory macOS 桌面版不含 VM 引擎。
//
// 原因：Wails 与 Virtualization.framework 存在 Objective-C 符号冲突
// （duplicate _OBJC_CLASS_$_AppDelegate），两者不能链接在同一二进制。
// 容器能力通过以下方式使用：
//   - CLI 连接远程 Linux 上的 xrepo（native 驱动，无需 Docker）；
//   - 独立的 xrepo vm start 子进程（避免符号冲突）。
func vmDriverFactory(cfg *config.Config) (func(string) runtime.Driver, error) {
	return nil, fmt.Errorf(
		"macOS 桌面版暂不内置容器引擎（Wails 与 Virtualization.framework 存在符号冲突）。\n" +
			"容器功能可通过以下方式使用：\n" +
			"  1. 在 Linux 服务器上运行 xrepo serve（native 驱动，无需 Docker）；\n" +
			"  2. 使用 CLI 的 vm 驱动（独立进程，避开符号冲突）")
}

// stopVM 桌面版无 VM。
func stopVM() error {
	return nil
}
