//go:build !linux

package native

import (
	"context"
	"fmt"
	"runtime"
)

// 非 Linux 平台的占位实现。
//
// 为什么需要：macOS / Windows 没有 Linux 的 namespace、cgroup、overlayfs
// 与 pivot_root，内核层面就不支持容器。这里不提供"降级"实现，
// 而是明确报错并给出可操作建议——静默失败比报错更难排查。
//
// 这与 Docker Desktop 的做法一致：它在 macOS/Windows 上也是先启动一个
// Linux 虚拟机，再由虚拟机内的守护进程运行同样的内核机制。

// unsupportedError 构造带平台信息的错误。
func unsupportedError(operation string) error {
	return fmt.Errorf(
		"无法%s：当前系统 %s/%s 不支持容器。\n"+
			"容器依赖 Linux 内核的 namespace、cgroup、overlayfs 与 pivot_root，"+
			"这些能力在 macOS/Windows 上不存在。\n"+
			"可选方案：\n"+
			"  1. 在 Linux 机器上运行 xrepo（推荐，含麒麟/统信/openEuler）；\n"+
			"  2. 在 macOS 上通过 Linux 虚拟机运行（与 Docker Desktop 原理相同）；\n"+
			"  3. 镜像仓库功能（导入/导出/分发）不受影响，可继续使用",
		operation, runtime.GOOS, runtime.GOARCH)
}

func (e *Engine) platformCreate(ctx context.Context, spec *ContainerSpec) (*ContainerInfo, error) {
	return nil, unsupportedError("创建容器")
}

func (e *Engine) platformStart(ctx context.Context, id string) error {
	return unsupportedError("启动容器")
}

func (e *Engine) platformStop(ctx context.Context, id string, timeoutSeconds int) error {
	return unsupportedError("停止容器")
}

func (e *Engine) platformKill(ctx context.Context, id string) error {
	return unsupportedError("终止容器")
}

func (e *Engine) platformRemove(ctx context.Context, id string, force bool) error {
	return unsupportedError("删除容器")
}

func (e *Engine) platformInspect(ctx context.Context, id string) (*ContainerInfo, error) {
	return nil, unsupportedError("查询容器")
}

func (e *Engine) platformList(ctx context.Context) ([]*ContainerInfo, error) {
	return nil, unsupportedError("列出容器")
}

func (e *Engine) platformLogs(ctx context.Context, id string, tail int) ([]byte, error) {
	return nil, unsupportedError("读取容器日志")
}

func (e *Engine) platformStats(ctx context.Context, id string) (*ContainerStats, error) {
	return nil, unsupportedError("读取容器资源占用")
}
