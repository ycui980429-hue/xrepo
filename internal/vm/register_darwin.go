//go:build darwin && cgo

package vm

import (
	"fmt"

	"github.com/xrepo/xrepo/internal/runtime"
)

// 全局 VM 管理器（进程内单例）。
//
// 为什么用单例：一个应用实例对应一个 Linux 虚拟机（与 Docker Desktop 一致），
// 多个 VM 会成倍占用内存且无实际收益。注册表模式让驱动工厂
// （runtime.Options.NativeFactory）能拿到同一个 manager。
var (
	sharedManager *Manager
	sharedErr     error
)

// EnsureManager 获取或创建 VM 管理器。
func EnsureManager(dataDir, hostURL string) (*Manager, error) {
	if sharedManager != nil {
		return sharedManager, nil
	}
	if sharedErr != nil {
		return nil, sharedErr
	}

	manager, err := NewManager(dataDir, hostURL)
	if err != nil {
		sharedErr = err
		return nil, err
	}
	sharedManager = manager
	return manager, nil
}

// RuntimeDriverFactory 返回 VM 驱动工厂。
//
// 参数 rootDir 被忽略：VM 内引擎的工作目录在 VM 内部，
// 宿主机侧只有资产目录。保留参数以匹配 runtime.Options.NativeFactory 签名。
func RuntimeDriverFactory(dataDir, hostURL string) (func(string) runtime.Driver, error) {
	manager, err := EnsureManager(dataDir, hostURL)
	if err != nil {
		return nil, fmt.Errorf("初始化 VM 管理器失败: %w", err)
	}
	return manager.Factory(), nil
}

// StopAll 停止 VM（应用退出时调用）。
func StopAll() error {
	if sharedManager == nil {
		return nil
	}
	return sharedManager.Stop(backgroundContext())
}
