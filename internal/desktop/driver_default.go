//go:build darwin

package desktop

// defaultRuntimeDriver 返回当前平台的默认容器运行时驱动。
//
// macOS 桌面版默认 none：Wails 与 Virtualization.framework 存在
// Objective-C 符号冲突，不能链接在同一二进制中。
// 容器能力通过以下方式使用：
//   - CLI 连接远程 Linux 上的 xrepo（native 驱动）；
//   - CLI 的 vm 驱动（独立进程，避免符号冲突）；
//   - 或宿主机 Docker（如果已安装）。
func defaultRuntimeDriver() string {
	return "none"
}
