//go:build !linux

package native

import "fmt"

// runExecStagePlatform 非 Linux 平台不支持 setns。
func runExecStagePlatform(args []string) error {
	return fmt.Errorf("容器内执行需要 Linux 环境")
}
