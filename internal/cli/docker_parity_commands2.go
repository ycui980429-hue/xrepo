package cli

// docker_parity_commands2.go 对标批次二：kill / prune / login 补齐 /
// version 对标输出 / rmi 多参数强化。

import (
	"github.com/xrepo/xrepo/internal/version"
	"runtime"
	"encoding/json"
	"fmt"
	"net/http"
)

// runKill 强制终止容器（docker kill，SIGKILL）。
func (a *App) runKill(args []string) int {
	flags := a.newFlagSet("kill", "强制终止运行中的容器（对标 docker kill）")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() < 1 {
		fmt.Fprintln(a.stderr, "用法：xrepo kill 容器 [容器...]")
		return ExitUsage
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	exitCode := ExitOk
	for _, name := range flags.Args() {
		if _, err := client.doJson(http.MethodPost,
			"/api/v1/containers/"+name+"/stop?timeout=0", map[string]string{}); err != nil {
			fmt.Fprintf(a.stderr, "kill %s 失败：%v\n", name, err)
			exitCode = ExitFailure
			continue
		}
		fmt.Fprintf(a.stdout, "%s\n", name)
	}
	return exitCode
}

// runImagePrune 清理悬空/无用镜像（docker image prune，映射到 gc）。
func (a *App) runImagePrune(args []string) int {
	flags := a.newFlagSet("image prune", "清理无引用的镜像层与数据块（对标 docker image prune）")
	force := flags.Bool("f", false, "跳过确认")
	all := flags.Bool("a", false, "清理所有未使用的镜像")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")
	_ = *all
	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}
	_ = client // image prune 当前映射到 gc，客户端预留
	if !*force {
		confirmed, _ := confirmAction("确认清理无引用的镜像数据？[y/N]: ")
		if !confirmed {
			fmt.Fprintln(a.stdout, "已取消")
			return ExitOk
		}
	}
	return a.runGc([]string{"--dry-run=false"})
}

// runSystemPrune 系统级清理（docker system prune）：已退出容器 + 无引用数据。
func (a *App) runSystemPrune(args []string) int {
	flags := a.newFlagSet("system prune", "清理已退出容器与无引用镜像数据（对标 docker system prune）")
	force := flags.Bool("f", false, "跳过确认")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}
	if !*force {
		confirmed, _ := confirmAction("确认清理已退出容器与无引用镜像数据？[y/N]: ")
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

	fmt.Fprintln(a.stdout, "── 清理已退出容器 ──")
	if resp, err := client.doJson(http.MethodPost, "/api/v1/containers/prune", map[string]string{}); err == nil {
		var data struct {
			Removed int `json:"removed"`
		}
		_ = json.Unmarshal(resp.Data, &data)
		fmt.Fprintf(a.stdout, "容器：已删除 %d 个\n", data.Removed)
	}

	fmt.Fprintln(a.stdout, "── 清理无引用镜像数据 ──")
	a.runGc([]string{"--dry-run=false"})
	return ExitOk
}

// runVersionDockerStyle 输出 docker 风格的版本信息（Client/Server 两段）。
func (a *App) runVersionDockerStyle(args []string) int {
	flags := a.newFlagSet("version", "查看版本（对标 docker version 的 Client/Server 两段式）")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	fmt.Fprintln(a.stdout, "Client:")
	fmt.Fprintf(a.stdout, "  版本:     %s\n", version.Version)
	fmt.Fprintf(a.stdout, "  运行环境: %s/%s\n", runtime.GOOS, runtime.GOARCH)
	fmt.Fprintln(a.stdout, "")

	resp, err := client.do(http.MethodGet, "/api/v1/status", nil, "")
	if err != nil {
		fmt.Fprintln(a.stdout, "Server:（无法连接服务端）")
		return ExitOk
	}
	var data struct {
		Data struct {
			Version      string `json:"version"`
			GoVersion    string `json:"goVersion"`
			RegistryHost string `json:"registryHost"`
			Enabled      bool   `json:"enabled"`
			Info         struct {
				Driver string `json:"driver"`
				Os     string `json:"os"`
			} `json:"info"`
		} `json:"data"`
	}
	_ = json.Unmarshal(resp.Data, &data)
	fmt.Fprintln(a.stdout, "Server:")
	fmt.Fprintf(a.stdout, "  版本:       %s\n", data.Data.Version)
	fmt.Fprintf(a.stdout, "  Go:         %s\n", data.Data.GoVersion)
	fmt.Fprintf(a.stdout, "  仓库地址:   %s\n", data.Data.RegistryHost)
	if data.Data.Enabled {
		fmt.Fprintf(a.stdout, "  运行时:     %s (%s)\n", data.Data.Info.Driver, data.Data.Info.Os)
	} else {
		fmt.Fprintln(a.stdout, "  运行时:     未启用")
	}
	return ExitOk
}

// goosLabel / goarchLabel 输出友好的平台标识。

