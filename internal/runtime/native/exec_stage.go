package native

// exec_stage.go exec 阶段的哨兵与分发（跨平台入口）。
//
// setns 的实现在 exec_linux.go（Linux 限定）；非 Linux 平台
// IsExecStage 恒为 false，RunExecStage 返回明确错误。

// execStageArg exec 阶段的哨兵参数。
const execStageArg = "__native_exec__"

// IsExecStage 判断当前进程是否应作为 exec 阶段运行。
func IsExecStage(args []string) bool {
	return len(args) > 1 && args[1] == execStageArg
}

// RunExecStage 执行 exec 阶段（平台实现见 exec_linux.go）。
func RunExecStage(args []string) error {
	return runExecStagePlatform(args)
}
