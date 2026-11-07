//go:build !linux

package native

// applySecurityBaseline 非 Linux 平台无 capability 模型，空实现。
func applySecurityBaseline() error { return nil }
