//go:build darwin && cgo && xrepodesktop

package service

import (
	"fmt"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/runtime"
)

// vmDriverFactory 桌面应用不内置 VM 引擎。
//
// 原因：Wails 与 Virtualization.framework 存在 Objective-C 符号冲突
// （duplicate _OBJC_CLASS_$_AppDelegate），两者不能链接在同一二进制。
// 桌面构建带 xrepodesktop 标签（见 scripts/build-desktop.sh），
// 本文件以桩实现替换 VM 工厂，保证桌面二进制不链接 VZ。
// 容器能力通过以下方式使用：
//   - CLI 独立进程的 xrepo serve（VM 驱动，见 vm_factory_darwin.go）；
//   - 连接远程 Linux 上的 xrepo（native 驱动）。
func vmDriverFactory(cfg *config.Config, export *ExportService, image *ImageService,
	operator string) (func(string) runtime.Driver, error) {
	return nil, fmt.Errorf(
		"桌面应用暂不内置容器引擎（Wails 与 Virtualization.framework 符号冲突）。\n" +
			"容器功能可通过以下方式使用：\n" +
			"  1. 终端运行 xrepo serve（VM 驱动，独立进程避开冲突）；\n" +
			"  2. 连接 Linux 服务器上的 xrepo（native 驱动）")
}

// stopVM 桌面版无 VM。
func stopVM() error {
	return nil
}
