package cli

// inspect_command.go 顶层 inspect 命令：docker 语义自动识别对象类型。
//
// `xrepo inspect <名字>` 先探测容器（docker inspect 语义：名字命中
// 容器即容器），未命中时回退到仓库/镜像详情，零学习成本。

import (
	"fmt"
	"net/http"
	"net/url"
)

// runInspectCommand 顶层 inspect 命令。
func (a *App) runInspectCommand(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(a.stderr, "用法：xrepo inspect <容器名|镜像引用|仓库名>")
		return ExitUsage
	}

	// 容器探测优先；探测失败（非容器名）时保持原有仓库/镜像行为。
	if a.probeContainer(args[0]) {
		return a.containerInspect(args)
	}
	return a.runRepo(append([]string{"inspect"}, args...))
}

// probeContainer 探测给定名字是否为容器。
func (a *App) probeContainer(name string) bool {
	client, err := a.clientFor(globalOptions{})
	if err != nil {
		return false
	}
	resp, err := client.do(http.MethodGet, "/api/v1/containers/"+url.PathEscape(name), nil, "")
	if err != nil || resp.Code != 0 {
		return false
	}
	return true
}
