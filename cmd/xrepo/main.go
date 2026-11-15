// Command xrepo 是信创离线容器镜像仓库的统一入口。
//
// 同一个二进制同时承担服务端与客户端角色：
//   - xrepo serve 启动仓库服务；
//   - xrepo import/export/push/pull/ls/rm 作为运维与搬运工具。
//
// 这样设计的目的是简化信创离线交付：只需分发一个静态二进制。
package main

import (
	"fmt"
	"os"

	"github.com/xrepo/xrepo/internal/cli"
	"github.com/xrepo/xrepo/internal/runtime/native"
)

func main() {
	// 容器 init 阶段：本进程是被自研引擎以 /proc/self/exe 重新执行的，
	// 此时已在新 namespace 中，职责是 pivot_root 并 exec 容器命令。
	//
	// 必须先于一切初始化判断：init 阶段不能启动服务、不能解析命令行，
	// 否则容器内会跑起一个镜像仓库服务而不是用户的程序。
	if native.IsInitStage(os.Args) {
		if err := native.RunInitStage(os.Args); err != nil {
			fmt.Fprintf(os.Stderr, "容器初始化失败: %v\n", err)
			os.Exit(126)
		}
		return
	}

	// 容器 exec 阶段：re-exec 进入容器各命名空间后执行命令
	// （docker exec 语义），同样必须先于一切初始化。
	if native.IsExecStage(os.Args) {
		if err := native.RunExecStage(os.Args); err != nil {
			fmt.Fprintf(os.Stderr, "容器内执行失败: %v\n", err)
			os.Exit(127)
		}
		return
	}

	os.Exit(cli.New().Run(os.Args[1:]))
}
