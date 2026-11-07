//go:build !linux

package netforward

// MuxPort 复用通道端口（非 Linux 无实际监听，常量保持一致）。
const MuxPort = 9100

// StartMux 非 Linux 平台为空操作（vsock 仅 VM 内引擎使用）。
func StartMux() error { return nil }

// RegisterForward 非 Linux 平台为空操作。
func RegisterForward(targetPort int, target string) error { return nil }

// UnregisterForward 非 Linux 平台为空操作。
func UnregisterForward(targetPort int) {}
