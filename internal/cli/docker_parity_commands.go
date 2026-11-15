package cli

// docker_parity_commands.go Docker CLI 对标命令（方案 §9「零学习成本」）。
//
// 覆盖：exec / top / rename / wait / port / kill / prune / version 对标输出。
// 语义与 docker 完全一致：flags、参数顺序、输出列。

import (
	"time"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// runExec 在运行中的容器内执行命令（docker exec）。
//
// 语义：xrepo exec [-u user] [-w workdir] [-e KEY=VALUE] 容器 命令...
// 输出直接打印，退出码与容器内命令一致。
func (a *App) runExec(args []string) int {
	flags := a.newFlagSet("exec", "在运行中的容器内执行命令（对标 docker exec）")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	// 手动解析：exec 的命令部分含 -c 等 flag 形态的 token，
	// 不能交给 parseFlags（会把 sh -c 的 -c 当成选项）。
	// 约定：全局 flags 在容器名之前，容器名之后全是命令 argv。
	var name string
	var command []string
	var user, workdir string
	envList := []string{}

	i := 0
	for i < len(args) {
		arg := args[i]
		if arg == "--" {
			i++
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			name = arg
			i++
			command = args[i:]
			break
		}
		name := strings.TrimLeft(arg, "-")
		switch name {
		case "u", "user", "w", "workdir", "e", "env":
			if i+1 >= len(args) {
				fmt.Fprintf(a.stderr, "%s 缺少参数\n", arg)
				return ExitUsage
			}
			switch name {
			case "u", "user":
				user = args[i+1]
			case "w", "workdir":
				workdir = args[i+1]
			case "e", "env":
				envList = append(envList, args[i+1])
			}
			i += 2
		case "d", "detach":
			i++ // 布尔 flag。
		case "server", "username", "password", "config":
			if i+1 < len(args) {
				i += 2 // 全局 flag，由 clientFor 消费（这里跳过）。
			} else {
				i++
			}
		default:
			fmt.Fprintf(a.stderr, "未知参数：%s\n", arg)
			return ExitUsage
		}
	}

	if name == "" || len(command) == 0 {
		fmt.Fprintln(a.stderr, "用法：xrepo exec [-u 用户] [-w 目录] [-e KEY=VALUE] 容器 命令 [参数...]")
		return ExitUsage
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	payload := map[string]any{"command": command}
	if user != "" {
		payload["user"] = user
	}
	if workdir != "" {
		payload["workdir"] = workdir
	}
	if len(envList) > 0 {
		payload["env"] = envList
	}

	resp, err := client.doJson(http.MethodPost,
		"/api/v1/containers/"+name+"/exec", payload)
	if err != nil {
		fmt.Fprintf(a.stderr, "exec 失败：%v\n", err)
		return ExitFailure
	}
	var data struct {
		Output   string `json:"output"`
		ExitCode int    `json:"exitCode"`
	}
	_ = json.Unmarshal(resp.Data, &data)
	fmt.Fprint(a.stdout, data.Output)
	if data.ExitCode != 0 {
		return data.ExitCode
	}
	return ExitOk
}

// runTop 展示容器内进程（docker top）。
func (a *App) runTop(args []string) int {
	flags := a.newFlagSet("top", "展示容器内运行的进程（对标 docker top）")
	psArgs := flags.String("ps-args", "", "传给容器内 ps 的参数")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() < 1 {
		fmt.Fprintln(a.stderr, "用法：xrepo top 容器 [ps 参数]")
		return ExitUsage
	}
	name := flags.Arg(0)
	if flags.NArg() > 1 {
		*psArgs = strings.Join(flags.Args()[1:], " ")
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	resp, err := client.doJson(http.MethodPost,
		"/api/v1/containers/"+name+"/top", map[string]string{"command": *psArgs})
	if err != nil {
		fmt.Fprintf(a.stderr, "top 失败：%v\n", err)
		return ExitFailure
	}
	var data struct {
		Output string `json:"output"`
	}
	_ = json.Unmarshal(resp.Data, &data)
	fmt.Fprint(a.stdout, data.Output)
	return ExitOk
}

// runRename 重命名容器（docker rename）。
func (a *App) runRename(args []string) int {
	flags := a.newFlagSet("rename", "重命名容器（对标 docker rename）")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() != 2 {
		fmt.Fprintln(a.stderr, "用法：xrepo rename 旧名称 新名称")
		return ExitUsage
	}
	oldName, newName := flags.Arg(0), flags.Arg(1)

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	if _, err := client.doJson(http.MethodPost,
		"/api/v1/containers/"+oldName+"/rename", map[string]string{"newName": newName}); err != nil {
		fmt.Fprintf(a.stderr, "重命名失败：%v\n", err)
		return ExitFailure
	}
	fmt.Fprintf(a.stdout, "已重命名：%s → %s\n", oldName, newName)
	return ExitOk
}

// runWait 阻塞等待容器退出并输出退出码（docker wait）。
func (a *App) runWait(args []string) int {
	flags := a.newFlagSet("wait", "阻塞等待容器退出并输出退出码（对标 docker wait）")
	interval := flags.Int("interval", 2, "轮询间隔（秒）")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() < 1 {
		fmt.Fprintln(a.stderr, "用法：xrepo wait 容器")
		return ExitUsage
	}
	name := flags.Arg(0)

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	for {
		resp, err := client.do(http.MethodGet, "/api/v1/containers/"+name, nil, "")
		if err != nil {
			fmt.Fprintf(a.stderr, "查询容器失败：%v\n", err)
			return ExitFailure
		}
		var data struct {
			Data struct {
				State    string `json:"state"`
				ExitCode int    `json:"exitCode"`
			} `json:"data"`
		}
		_ = json.Unmarshal(resp.Data, &data)
		if data.Data.State == "exited" || data.Data.State == "missing" {
			fmt.Fprintln(a.stdout, data.Data.ExitCode)
			return ExitOk
		}
		waitForSeconds(*interval)
	}
}

// runPort 列出容器的端口映射（docker port）。
func (a *App) runPort(args []string) int {
	flags := a.newFlagSet("port", "列出容器的端口映射（对标 docker port）")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() < 1 {
		fmt.Fprintln(a.stderr, "用法：xrepo port 容器")
		return ExitUsage
	}
	name := flags.Arg(0)

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	resp, err := client.do(http.MethodGet, "/api/v1/containers/"+name, nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询容器失败：%v\n", err)
		return ExitFailure
	}
	var data struct {
		Data struct {
			Ports []struct {
				HostPort      int    `json:"hostPort"`
				ContainerPort int    `json:"containerPort"`
				Protocol      string `json:"protocol"`
				HostIp        string `json:"hostIp"`
			} `json:"ports"`
		} `json:"data"`
	}
	_ = json.Unmarshal(resp.Data, &data)
	if len(data.Data.Ports) == 0 {
		fmt.Fprintln(a.stdout, "（无端口映射）")
		return ExitOk
	}
	for _, p := range data.Data.Ports {
		ip := p.HostIp
		if ip == "" {
			ip = "0.0.0.0"
		}
		fmt.Fprintf(a.stdout, "%d/%s -> %s:%d\n", p.ContainerPort, p.Protocol, ip, p.HostPort)
	}
	return ExitOk
}

// runContainerPrune 清理已退出容器（docker container prune）。
func (a *App) runContainerPrune(args []string) int {
	flags := a.newFlagSet("container prune", "清理所有已退出的容器（对标 docker container prune）")
	force := flags.Bool("f", false, "跳过确认")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}
	if !*force {
		confirmed, _ := confirmAction("确认删除全部已退出的容器？[y/N]: ")
		if !confirmed {
			fmt.Fprintln(a.stdout, "已取消")
			return ExitOk
		}
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}
	resp, err := client.doJson(http.MethodPost, "/api/v1/containers/prune", map[string]string{})
	if err != nil {
		fmt.Fprintf(a.stderr, "清理失败：%v\n", err)
		return ExitFailure
	}
	var data struct {
		Removed int `json:"removed"`
	}
	_ = json.Unmarshal(resp.Data, &data)
	fmt.Fprintf(a.stdout, "已清理 %d 个容器\n", data.Removed)
	return ExitOk
}

// waitForSeconds 简单延时（wait 轮询用）。
func waitForSeconds(seconds int) {
	time.Sleep(time.Duration(seconds) * time.Second)
}
