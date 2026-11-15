package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
)

// globalOptions 命令间共享的通用参数。
type globalOptions struct {
	// Server 服务端地址。
	Server string
	// Username 用户名。
	Username string
	// Password 密码。
	Password string
	// Output 输出格式：table / json。
	Output string
	// ConfigPath 客户端配置文件路径。
	ConfigPath string
}

// clientFor 构造带凭证的 API 客户端。
func (a *App) clientFor(options globalOptions) (*apiClient, error) {
	store := newCredentialStore(options.ConfigPath)

	server := options.Server
	if server == "" {
		current, err := store.Current()
		if err == nil && current != "" {
			server = current
		}
	}
	if server == "" {
		server = "http://127.0.0.1:9090"
	}

	client := newApiClient(server, "")

	// 显式提供账号密码时直接登录，否则使用保存的凭证。
	if options.Username != "" && options.Password != "" {
		if _, err := client.login(options.Username, options.Password); err != nil {
			return nil, err
		}
		return client, nil
	}
	if err := client.ensureToken(store, server); err != nil {
		return nil, err
	}
	return client, nil
}

// runLogin 保存服务端凭证。
func (a *App) runLogin(args []string) int {
	flags := a.newFlagSet("login", "登录并保存凭证")
	server := flags.String("server", "", "服务端地址，如 http://127.0.0.1:9090")
	username := flags.String("username", "admin", "用户名")
	password := flags.String("password", "", "密码（不传则交互输入）")
	flags.StringVar(password, "p", *password, "--password 的短参数（docker login 语法）")
	configPath := flags.String("config", "", "客户端配置文件路径，默认 ~/.xrepo/config.json")

	// docker 语义：位置参数即服务端地址（docker login localhost:8080）。
	if flags.NArg() > 0 && *server == "" {
		*server = normalizeServer(flags.Arg(0))
	}

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	passwd := *password
	if passwd == "" {
		reader := bufio.NewReader(os.Stdin)
		input, err := prompt(reader, "请输入密码: ")
		if err != nil {
			fmt.Fprintf(a.stderr, "读取密码失败：%v\n", err)
			return ExitFailure
		}
		passwd = input
	}

	normalized := normalizeServer(*server)
	client := newApiClient(normalized, "")
	result, err := client.login(*username, passwd)
	if err != nil {
		fmt.Fprintf(a.stderr, "登录失败：%v\n", err)
		return ExitFailure
	}

	store := newCredentialStore(*configPath)
	if err := store.Set(normalized, *username, passwd, result.Token); err != nil {
		fmt.Fprintf(a.stderr, "保存凭证失败：%v\n", err)
		return ExitFailure
	}

	fmt.Fprintf(a.stdout, "登录成功：%s（角色 %s）\n凭证已保存到 %s\n",
		result.User.Username, result.User.Role, store.path)
	return ExitOk
}

// runLogout 清除已保存凭证。
func (a *App) runLogout(args []string) int {
	flags := a.newFlagSet("logout", "清除已保存的登录凭证")
	server := flags.String("server", "", "服务端地址，默认清除当前默认服务端")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	store := newCredentialStore(*configPath)
	target := *server
	if target == "" {
		current, err := store.Current()
		if err != nil {
			fmt.Fprintf(a.stderr, "读取客户端配置失败：%v\n", err)
			return ExitFailure
		}
		target = current
	}
	if target == "" {
		fmt.Fprintln(a.stdout, "当前没有已保存的登录凭证")
		return ExitOk
	}

	if err := store.Remove(target); err != nil {
		fmt.Fprintf(a.stderr, "清除凭证失败：%v\n", err)
		return ExitFailure
	}
	fmt.Fprintf(a.stdout, "已清除 %s 的登录凭证\n", normalizeServer(target))
	return ExitOk
}

// runConfig 查看当前客户端配置。
func (a *App) runConfig(args []string) int {
	flags := a.newFlagSet("config", "查看客户端配置")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	store := newCredentialStore(*configPath)
	data, err := store.load()
	if err != nil {
		fmt.Fprintf(a.stderr, "读取客户端配置失败：%v\n", err)
		return ExitFailure
	}

	fmt.Fprintf(a.stdout, "配置文件: %s\n", store.path)
	if data.Current == "" {
		fmt.Fprintln(a.stdout, "当前服务端: 未设置（默认 http://127.0.0.1:9090）")
	} else {
		fmt.Fprintf(a.stdout, "当前服务端: %s\n", data.Current)
	}

	if len(data.Servers) == 0 {
		fmt.Fprintln(a.stdout, "已保存服务端: 无")
		return ExitOk
	}

	fmt.Fprintln(a.stdout, "已保存服务端:")
	for server, credential := range data.Servers {
		fmt.Fprintf(a.stdout, "  - %s（用户 %s）\n", server, credential.Username)
	}
	return ExitOk
}

// printJsonData 以 JSON 输出响应数据。
func (a *App) printJsonData(resp *apiResponse) int {
	var buffer bytes.Buffer
	if err := json.Indent(&buffer, resp.Data, "", "  "); err != nil {
		fmt.Fprintln(a.stdout, string(resp.Data))
		return ExitOk
	}
	fmt.Fprintln(a.stdout, buffer.String())
	return ExitOk
}
