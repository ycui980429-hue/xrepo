//go:build !linux

package native

// IsInitStage 在非 Linux 平台始终返回 false。
//
// 说明：容器 init 阶段只在 Linux 上存在（依赖 pivot_root 等系统调用）。
// 非 Linux 平台不会进入该分支，这里提供同签名实现以保证编译一致。
func IsInitStage(args []string) bool {
	return false
}

// RunInitStage 在非 Linux 平台返回不支持错误。
func RunInitStage(args []string) error {
	return unsupportedError("初始化容器")
}
