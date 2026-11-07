package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
)

// gcResult 垃圾回收结果。
type gcResult struct {
	// ScannedBlobs 扫描数量。
	ScannedBlobs int `json:"scannedBlobs"`
	// DeletedBlobs 删除数量。
	DeletedBlobs int `json:"deletedBlobs"`
	// FreedBytes 释放字节数。
	FreedBytes int64 `json:"freedBytes"`
	// FailedDigests 失败摘要。
	FailedDigests []string `json:"failedDigests"`
	// DryRun 是否预演。
	DryRun bool `json:"dryRun"`
	// DurationMs 耗时毫秒。
	DurationMs int64 `json:"durationMs"`
	// FinishedAt 完成时间。
	FinishedAt string `json:"finishedAt"`
}

// runGc 触发垃圾回收。
func (a *App) runGc(args []string) int {
	flags := a.newFlagSet("gc", "执行垃圾回收，清理无引用的镜像数据块")
	dryRun := flags.Bool("dry-run", true, "仅预览不删除（默认开启，确认后再执行）")
	retainHours := flags.Int("retain-hours", 0, "未引用数据块保留小时数，0 表示使用服务端配置")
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

	payload := map[string]any{
		"dryRun":      *dryRun,
		"retainHours": *retainHours,
	}
	resp, err := client.doJson(http.MethodPost, "/api/v1/gc", payload)
	if err != nil {
		fmt.Fprintf(a.stderr, "垃圾回收失败：%v\n", err)
		return ExitFailure
	}

	result := &gcResult{}
	if err := decodeData(resp, result); err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	mode := "已清理"
	if result.DryRun {
		mode = "可清理（预演模式，未实际删除）"
	}
	fmt.Fprintf(a.stdout, "%s：扫描 %d 个数据块，清理 %d 个，释放 %s，耗时 %d ms\n",
		mode, result.ScannedBlobs, result.DeletedBlobs, humanBytes(result.FreedBytes), result.DurationMs)
	if len(result.FailedDigests) > 0 {
		fmt.Fprintf(a.stdout, "失败 %d 个：\n", len(result.FailedDigests))
		for _, digest := range result.FailedDigests {
			fmt.Fprintf(a.stdout, "  - %s\n", digest)
		}
	}
	if result.DryRun && result.DeletedBlobs > 0 {
		fmt.Fprintln(a.stdout, "\n确认无误后执行实际回收：xrepo gc --dry-run=false")
	}
	return ExitOk
}

// userItem 用户列表项。
type userItem struct {
	// Id 主键。
	Id string `json:"id"`
	// Username 用户名。
	Username string `json:"username"`
	// DisplayName 显示名。
	DisplayName string `json:"displayName"`
	// Role 角色。
	Role string `json:"role"`
	// Enabled 是否启用。
	Enabled bool `json:"enabled"`
	// LastLoginAt 最近登录时间。
	LastLoginAt string `json:"lastLoginAt"`
	// CreatedAt 创建时间。
	CreatedAt string `json:"createdAt"`
}

// runUser 用户管理。
//
// 子命令：
//
//	xrepo user create --username dev01 --password xxx --role developer
//	xrepo user list
//	xrepo user passwd --username dev01 --password newpass
//	xrepo user disable --username dev01
func (a *App) runUser(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(a.stderr, "用法: xrepo user <create|list|passwd|enable|disable|delete> [参数]")
		return ExitUsage
	}

	sub := args[0]
	rest := args[1:]

	flags := a.newFlagSet("user "+sub, "用户管理")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	role := flags.String("role", "developer", "角色：admin / developer / reader")
	displayName := flags.String("display-name", "", "显示名")
	userId := flags.String("id", "", "用户 ID")
	server := flags.String("server", "", "服务端地址")
	loginUser := flags.String("login-user", "", "操作人用户名")
	loginPassword := flags.String("login-password", "", "操作人密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, rest); !ok {
		return code
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *loginUser, Password: *loginPassword, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	switch sub {
	case "create":
		if *username == "" || *password == "" {
			fmt.Fprintln(a.stderr, "缺少参数 --username 或 --password")
			return ExitUsage
		}
		resp, err := client.doJson(http.MethodPost, "/api/v1/users", map[string]string{
			"username":    *username,
			"password":    *password,
			"role":        *role,
			"displayName": *displayName,
		})
		if err != nil {
			fmt.Fprintf(a.stderr, "创建用户失败：%v\n", err)
			return ExitFailure
		}
		item := &userItem{}
		_ = decodeData(resp, item)
		fmt.Fprintf(a.stdout, "用户已创建：%s（角色 %s，ID %s）\n", item.Username, item.Role, item.Id)
		return ExitOk

	case "list", "ls":
		resp, err := client.do("GET", "/api/v1/users?page=1&pageSize=100", nil, "")
		if err != nil {
			fmt.Fprintf(a.stderr, "查询用户失败：%v\n", err)
			return ExitFailure
		}
		data := &pageData[userItem]{}
		if err := decodeData(resp, data); err != nil {
			fmt.Fprintf(a.stderr, "%v\n", err)
			return ExitFailure
		}
		writer := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(writer, "用户名\t显示名\t角色\t状态\t最近登录")
		for _, item := range data.Items {
			status := "启用"
			if !item.Enabled {
				status = "禁用"
			}
			fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n",
				item.Username, item.DisplayName, roleNameLabel(item.Role), status,
				formatTimeSafe(item.LastLoginAt))
		}
		_ = writer.Flush()
		return ExitOk

	case "passwd", "password":
		if *userId == "" && *username == "" {
			fmt.Fprintln(a.stderr, "缺少参数 --username 或 --id")
			return ExitUsage
		}
		if *password == "" {
			fmt.Fprintln(a.stderr, "缺少参数 --password")
			return ExitUsage
		}
		targetId, err := a.resolveUserId(client, *userId, *username)
		if err != nil {
			fmt.Fprintf(a.stderr, "%v\n", err)
			return ExitFailure
		}
		if _, err := client.doJson(http.MethodPut, "/api/v1/users/"+targetId,
			map[string]string{"password": *password}); err != nil {
			fmt.Fprintf(a.stderr, "重置密码失败：%v\n", err)
			return ExitFailure
		}
		fmt.Fprintf(a.stdout, "用户 %s 密码已重置\n", *username)
		return ExitOk

	case "enable", "disable":
		targetId, err := a.resolveUserId(client, *userId, *username)
		if err != nil {
			fmt.Fprintf(a.stderr, "%v\n", err)
			return ExitFailure
		}
		enabled := sub == "enable"
		if _, err := client.doJson(http.MethodPut, "/api/v1/users/"+targetId,
			map[string]bool{"enabled": enabled}); err != nil {
			fmt.Fprintf(a.stderr, "更新用户失败：%v\n", err)
			return ExitFailure
		}
		fmt.Fprintf(a.stdout, "用户状态已更新为：%s\n", map[bool]string{true: "启用", false: "禁用"}[enabled])
		return ExitOk

	case "delete", "rm":
		targetId, err := a.resolveUserId(client, *userId, *username)
		if err != nil {
			fmt.Fprintf(a.stderr, "%v\n", err)
			return ExitFailure
		}
		if _, err := client.do(http.MethodDelete, "/api/v1/users/"+targetId, nil, ""); err != nil {
			fmt.Fprintf(a.stderr, "删除用户失败：%v\n", err)
			return ExitFailure
		}
		fmt.Fprintln(a.stdout, "用户已删除")
		return ExitOk

	default:
		fmt.Fprintf(a.stderr, "未知子命令: %s\n", sub)
		return ExitUsage
	}
}

// resolveUserId 通过用户名解析用户 ID。
func (a *App) resolveUserId(client *apiClient, userId, username string) (string, error) {
	if userId != "" {
		return userId, nil
	}
	resp, err := client.do("GET",
		"/api/v1/users?page=1&pageSize=100&keyword="+url.QueryEscape(username), nil, "")
	if err != nil {
		return "", fmt.Errorf("查询用户失败: %w", err)
	}
	data := &pageData[userItem]{}
	if err := decodeData(resp, data); err != nil {
		return "", err
	}
	for _, item := range data.Items {
		if item.Username == username {
			return item.Id, nil
		}
	}
	return "", fmt.Errorf("用户 %s 不存在", username)
}

// tokenResult 令牌签发结果。
type tokenResult struct {
	// Token 令牌。
	Token string `json:"token"`
	// ExpiresIn 有效秒数。
	ExpiresIn int `json:"expiresIn"`
}

// runToken 签发访问令牌，便于脚本与 CI 场景使用。
func (a *App) runToken(args []string) int {
	flags := a.newFlagSet("token", "签发访问令牌")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	server := flags.String("server", "", "服务端地址")
	scope := flags.String("scope", "", "权限范围，如 repository:library/nginx:pull,push")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}
	if *username == "" || *password == "" {
		fmt.Fprintln(a.stderr, "缺少参数 --username 或 --password")
		return ExitUsage
	}

	client := newApiClient(normalizeServer(*server), "")

	query := url.Values{}
	query.Set("service", "xrepo-registry")
	query.Set("account", *username)
	if *scope != "" {
		query.Add("scope", *scope)
	}

	request, err := http.NewRequest(http.MethodGet, client.baseUrl+"/v2/auth/token?"+query.Encode(), nil)
	if err != nil {
		fmt.Fprintf(a.stderr, "构造请求失败：%v\n", err)
		return ExitFailure
	}
	request.SetBasicAuth(*username, *password)

	response, err := client.http.Do(request)
	if err != nil {
		fmt.Fprintf(a.stderr, "请求失败：%v\n", err)
		return ExitFailure
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		fmt.Fprintf(a.stderr, "签发失败（HTTP %d）\n", response.StatusCode)
		return ExitFailure
	}

	result := &tokenResult{}
	// 令牌端点按 Registry 规范返回裸结构，不含统一响应包装。
	if err := json.NewDecoder(response.Body).Decode(result); err != nil {
		fmt.Fprintf(a.stderr, "解析令牌响应失败：%v\n", err)
		return ExitFailure
	}

	fmt.Fprintln(a.stdout, result.Token)
	_ = configPath
	return ExitOk
}

// ensure os referenced.
var _ = os.Getenv
var _ = strings.TrimSpace
