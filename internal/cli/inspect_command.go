package cli

import (
	"fmt"
)

// runInspectCommand 顶层 inspect 命令：查看单个仓库详情。
//
// 与 `xrepo repo inspect` 等价，提供更短的输入方式。
func (a *App) runInspectCommand(args []string) int {
	return a.runRepo(append([]string{"inspect"}, args...))
}

// 保证 fmt 在无其他引用时仍可用。
var _ = fmt.Sprintf
