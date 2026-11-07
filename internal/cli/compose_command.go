package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
)

// runCompose 多容器编排（方案 §9 compose 子集）。
//
// 用法：
//
//	xrepo compose up [-f docker-compose.yml] [-p 项目名]
//	xrepo compose down -p 项目名
func (a *App) runCompose(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(a.stderr, "用法：xrepo compose up|down [-f 文件] [-p 项目名]")
		return ExitUsage
	}
	sub := args[0]

	flags := a.newFlagSet("compose "+sub, "多容器编排（compose 子集）")
	file := flags.String("f", "docker-compose.yml", "compose 文件路径")
	project := flags.String("p", "", "项目名（容器名前缀），默认取当前目录名")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")
	if code, ok := a.parseFlags(flags, args[1:]); !ok {
		return code
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	projectName := *project
	if projectName == "" {
		wd, _ := os.Getwd()
		projectName = filepath.Base(wd)
	}

	switch sub {
	case "up":
		abs, err := filepath.Abs(*file)
		if err != nil {
			fmt.Fprintf(a.stderr, "路径不合法：%v\n", err)
			return ExitFailure
		}
		if _, statErr := os.Stat(abs); statErr != nil {
			fmt.Fprintf(a.stderr, "compose 文件不存在：%s\n", abs)
			return ExitFailure
		}
		fmt.Fprintf(a.stdout, "正在启动编排（项目 %s，文件 %s）...\n", projectName, abs)
		resp, err := client.doJson(http.MethodPost, "/api/v1/compose/up", map[string]string{
			"file": abs, "project": projectName,
		})
		if err != nil {
			fmt.Fprintf(a.stderr, "启动失败：%v\n", err)
			return ExitFailure
		}
		var data struct {
			Project string `json:"project"`
			Started []struct {
				Service   string `json:"service"`
				Container string `json:"container"`
				State     string `json:"state"`
			} `json:"started"`
		}
		_ = json.Unmarshal(resp.Data, &data)
		for _, svc := range data.Started {
			fmt.Fprintf(a.stdout, "  [启动] %-14s → %s（%s）\n", svc.Service, svc.Container, svc.State)
		}
		fmt.Fprintf(a.stdout, "编排已启动：%d 个服务\n", len(data.Started))
		return ExitOk

	case "down":
		resp, err := client.doJson(http.MethodPost, "/api/v1/compose/down", map[string]string{
			"project": projectName,
		})
		if err != nil {
			fmt.Fprintf(a.stderr, "停止失败：%v\n", err)
			return ExitFailure
		}
		var data struct {
			Removed int `json:"removed"`
		}
		_ = json.Unmarshal(resp.Data, &data)
		fmt.Fprintf(a.stdout, "已删除 %d 个容器（项目 %s）\n", data.Removed, projectName)
		return ExitOk

	default:
		fmt.Fprintf(a.stderr, "未知子命令：%s（支持 up / down）\n", sub)
		return ExitUsage
	}
}
