//go:build linux

package native

// exec 阶段的 Linux 实现：转发到 exec_linux.go 的 setns 逻辑。
func runExecStagePlatform(args []string) error {
	return runExecStageSetns(args)
}
