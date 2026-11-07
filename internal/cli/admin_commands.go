package cli

import (
	"fmt"
	"net/http"
	"net/url"
)

// importTaskItem 导入任务列表项。
type importTaskItem struct {
	// Id 任务号。
	Id string `json:"id"`
	// FileName 归档文件名。
	FileName string `json:"fileName"`
	// ArchiveType 归档格式。
	ArchiveType string `json:"archiveType"`
	// Status 状态。
	Status string `json:"status"`
	// Progress 进度百分比。
	Progress int `json:"progress"`
	// TotalImages 镜像总数。
	TotalImages int `json:"totalImages"`
	// DoneImages 已完成镜像数。
	DoneImages int `json:"doneImages"`
	// Message 结果说明。
	Message string `json:"message"`
	// Operator 发起人。
	Operator string `json:"operator"`
	// StartedAt 开始时间。
	StartedAt string `json:"startedAt"`
	// FinishedAt 结束时间。
	FinishedAt string `json:"finishedAt"`
	// CreatedAt 创建时间。
	CreatedAt string `json:"createdAt"`
}

// runTask 导入任务管理。
//
// 子命令：
//
//	xrepo task list [--status success] [--watch]
//	xrepo task get <任务号>
//	xrepo task watch <任务号>
func (a *App) runTask(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(a.stderr, `用法：xrepo task <list|get|watch> [参数]

  list    [--status pending|running|success|failure] [--watch]
  get     <任务号>
  watch   <任务号>          持续轮询直到任务结束`)
		return ExitUsage
	}

	sub := args[0]
	rest := args[1:]

	flags := a.newFlagSet("task "+sub, "导入任务管理")
	status := flags.String("status", "", "按状态过滤：pending / running / success / failure")
	watch := flags.Bool("watch", false, "持续轮询刷新")
	page := flags.Int("page", 1, "页码")
	pageSize := flags.Int("page-size", 20, "每页条数")
	output := flags.String("o", "table", "输出格式：table / json")
	interval := flags.Int("interval", 2, "轮询间隔（秒）")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, rest); !ok {
		return code
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	switch sub {
	case "list", "ls":
		return a.listTasks(client, *status, pagingOptions{Page: *page, PageSize: *pageSize},
			*output, *watch, *interval)

	case "get":
		taskId := ""
		if flags.NArg() > 0 {
			taskId = flags.Arg(0)
		}
		if taskId == "" {
			fmt.Fprintln(a.stderr, "缺少任务号，用法：xrepo task get <任务号>")
			return ExitUsage
		}
		resp, err := client.do(http.MethodGet, "/api/v1/images/import/tasks/"+taskId, nil, "")
		if err != nil {
			fmt.Fprintf(a.stderr, "查询任务失败：%v\n", err)
			return ExitFailure
		}
		if *output == "json" {
			return a.printJsonData(resp)
		}
		task, err := decodeOne[importTaskItem](resp)
		if err != nil {
			fmt.Fprintf(a.stderr, "%v\n", err)
			return ExitFailure
		}
		a.printTaskDetail(task)
		return ExitOk

	case "watch":
		taskId := ""
		if flags.NArg() > 0 {
			taskId = flags.Arg(0)
		}
		if taskId == "" {
			fmt.Fprintln(a.stderr, "缺少任务号，用法：xrepo task watch <任务号>")
			return ExitUsage
		}
		return a.watchTask(client, taskId, *interval)

	default:
		fmt.Fprintf(a.stderr, "未知子命令：%s\n", sub)
		return ExitUsage
	}
}

// listTasks 输出任务列表，watch 为真时循环刷新。
func (a *App) listTasks(client *apiClient, status string, paging pagingOptions,
	output string, watch bool, interval int) int {

	query := paging.values()
	if status != "" {
		query.Set("status", status)
	}

	for {
		resp, err := client.do(http.MethodGet,
			buildListPath("/api/v1/images/import/tasks", query), nil, "")
		if err != nil {
			fmt.Fprintf(a.stderr, "查询任务失败：%v\n", err)
			return ExitFailure
		}

		if output == "json" {
			return a.printJsonData(resp)
		}

		page, err := decodePage[importTaskItem](resp)
		if err != nil {
			fmt.Fprintf(a.stderr, "%v\n", err)
			return ExitFailure
		}

		t := newTable(a.stdout, "任务号", "文件", "格式", "状态", "进度", "镜像", "发起人", "结束时间")
		for _, item := range page.Items {
			t.addRow(
				shortId(item.Id),
				dashIfEmpty(item.FileName),
				dashIfEmpty(item.ArchiveType),
				taskStatusLabel(item.Status),
				fmt.Sprintf("%d%%", item.Progress),
				fmt.Sprintf("%d/%d", item.DoneImages, item.TotalImages),
				dashIfEmpty(item.Operator),
				formatTimeSafe(item.FinishedAt),
			)
		}
		t.render("暂无导入任务")

		if !watch {
			fmt.Fprintf(a.stdout, "\n共 %d 个任务\n", page.Total)
			return ExitOk
		}
		if !hasUnfinishedTask(page.Items) {
			fmt.Fprintf(a.stdout, "\n全部任务已结束（共 %d 个）\n", page.Total)
			return ExitOk
		}
		fmt.Fprintf(a.stdout, "\n按 Ctrl+C 退出监视…\n\n")
		sleepSeconds(interval)
	}
}

// watchTask 轮询单个任务直到结束。
func (a *App) watchTask(client *apiClient, taskId string, interval int) int {
	for {
		resp, err := client.do(http.MethodGet, "/api/v1/images/import/tasks/"+taskId, nil, "")
		if err != nil {
			fmt.Fprintf(a.stderr, "查询任务失败：%v\n", err)
			return ExitFailure
		}
		task, err := decodeOne[importTaskItem](resp)
		if err != nil {
			fmt.Fprintf(a.stderr, "%v\n", err)
			return ExitFailure
		}

		fmt.Fprintf(a.stdout, "[%d%%] %s  %s\n",
			task.Progress, taskStatusLabel(task.Status), dashIfEmpty(task.Message))

		if task.Status == "success" || task.Status == "failure" {
			a.printTaskDetail(task)
			if task.Status == "failure" {
				return ExitFailure
			}
			return ExitOk
		}
		sleepSeconds(interval)
	}
}

// printTaskDetail 输出任务详情。
func (a *App) printTaskDetail(task *importTaskItem) {
	fmt.Fprintf(a.stdout, "任务详情\n")
	fmt.Fprintf(a.stdout, "  任务号    : %s\n", task.Id)
	fmt.Fprintf(a.stdout, "  归档文件  : %s\n", dashIfEmpty(task.FileName))
	fmt.Fprintf(a.stdout, "  归档格式  : %s\n", dashIfEmpty(task.ArchiveType))
	fmt.Fprintf(a.stdout, "  状态      : %s\n", taskStatusLabel(task.Status))
	fmt.Fprintf(a.stdout, "  进度      : %d%%（%d/%d 个镜像）\n",
		task.Progress, task.DoneImages, task.TotalImages)
	fmt.Fprintf(a.stdout, "  发起人    : %s\n", dashIfEmpty(task.Operator))
	fmt.Fprintf(a.stdout, "  创建时间  : %s\n", formatTimeSafe(task.CreatedAt))
	fmt.Fprintf(a.stdout, "  开始时间  : %s\n", formatTimeSafe(task.StartedAt))
	fmt.Fprintf(a.stdout, "  结束时间  : %s\n", formatTimeSafe(task.FinishedAt))
	if task.Message != "" {
		fmt.Fprintf(a.stdout, "  说明      : %s\n", task.Message)
	}
}

// taskStatusLabel 把任务状态转换为中文标签。
func taskStatusLabel(status string) string {
	switch status {
	case "pending":
		return "等待中"
	case "running":
		return "执行中"
	case "success":
		return "成功"
	case "failure":
		return "失败"
	default:
		return dashIfEmpty(status)
	}
}

// hasUnfinishedTask 判断列表中是否仍有未结束任务。
func hasUnfinishedTask(items []importTaskItem) bool {
	for _, item := range items {
		if item.Status == "pending" || item.Status == "running" {
			return true
		}
	}
	return false
}

// shortId 截断任务号用于表格展示（保留前 8 位）。
func shortId(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}

// archiveItem 服务端归档文件信息。
type archiveItem struct {
	// FileName 文件名。
	FileName string `json:"fileName"`
	// SizeBytes 体积。
	SizeBytes int64 `json:"sizeBytes"`
	// ModifiedAt 修改时间。
	ModifiedAt string `json:"modifiedAt"`
}

// runArchive 查看服务端归档目录中的导出文件。
//
// 子命令：
//
//	xrepo archive list
func (a *App) runArchive(args []string) int {
	sub := "list"
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		sub = args[0]
		args = args[1:]
	}

	flags := a.newFlagSet("archive "+sub, "服务端归档管理")
	output := flags.String("o", "table", "输出格式：table / json")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	if sub != "list" && sub != "ls" {
		fmt.Fprintln(a.stderr, "用法：xrepo archive list")
		return ExitUsage
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	resp, err := client.do(http.MethodGet, "/api/v1/images/archives", nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询归档失败：%v\n", err)
		return ExitFailure
	}
	if *output == "json" {
		return a.printJsonData(resp)
	}

	items, err := decodeOne[[]archiveItem](resp)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	t := newTable(a.stdout, "文件名", "体积", "修改时间")
	for _, item := range *items {
		t.addRow(item.FileName, humanBytes(item.SizeBytes), formatTimeSafe(item.ModifiedAt))
	}
	t.render("服务端归档目录为空")

	fmt.Fprintf(a.stdout, "\n提示：导出到服务端使用 xrepo export <镜像> --format oci-layout（不带 -f）\n")
	return ExitOk
}

// auditItem 审计日志项。
type auditItem struct {
	// Id 主键。
	Id int64 `json:"id"`
	// RequestId 追踪号。
	RequestId string `json:"requestId"`
	// Username 操作人。
	Username string `json:"username"`
	// Action 动作。
	Action string `json:"action"`
	// Resource 操作对象。
	Resource string `json:"resource"`
	// Result 结果。
	Result string `json:"result"`
	// Detail 补充说明。
	Detail string `json:"detail"`
	// ClientIp 客户端 IP。
	ClientIp string `json:"clientIp"`
	// CreatedAt 操作时间。
	CreatedAt string `json:"createdAt"`
}

// runAudit 查看操作审计日志。
//
// 用法：
//
//	xrepo audit [--operator admin] [--action image.push] [--keyword nginx] [--page 1]
func (a *App) runAudit(args []string) int {
	flags := a.newFlagSet("audit", "查看操作审计日志")
	// 注意：--username 保留给登录账号，筛选操作人使用 --operator，避免同名冲突。
	filterUser := flags.String("operator", "", "按操作人过滤")
	action := flags.String("action", "", "按动作过滤，如 image.push")
	keyword := flags.String("keyword", "", "按对象或说明关键词过滤")
	page := flags.Int("page", 1, "页码")
	pageSize := flags.Int("page-size", 20, "每页条数")
	output := flags.String("o", "table", "输出格式：table / json")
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

	query := url.Values{}
	query.Set("page", fmt.Sprintf("%d", *page))
	query.Set("pageSize", fmt.Sprintf("%d", *pageSize))
	if *filterUser != "" {
		query.Set("username", *filterUser)
	}
	if *action != "" {
		query.Set("action", *action)
	}
	if *keyword != "" {
		query.Set("keyword", *keyword)
	}

	resp, err := client.do(http.MethodGet, buildListPath("/api/v1/audit/logs", query), nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询审计日志失败：%v\n", err)
		return ExitFailure
	}
	if *output == "json" {
		return a.printJsonData(resp)
	}

	data, err := decodePage[auditItem](resp)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	t := newTable(a.stdout, "时间", "操作人", "动作", "对象", "结果", "来源 IP")
	for _, item := range data.Items {
		t.addRow(
			formatTimeSafe(item.CreatedAt),
			dashIfEmpty(item.Username),
			dashIfEmpty(item.Action),
			truncateText(item.Resource, 40),
			auditResultLabel(item.Result),
			dashIfEmpty(item.ClientIp),
		)
	}
	t.render("暂无审计记录")

	fmt.Fprintf(a.stdout, "\n共 %d 条（第 %d 页，每页 %d）\n", data.Total, data.Page, data.PageSize)
	return ExitOk
}

// auditResultLabel 审计结果中文标签。
func auditResultLabel(result string) string {
	switch result {
	case "success":
		return "成功"
	case "failure":
		return "失败"
	default:
		return dashIfEmpty(result)
	}
}

// truncateText 截断过长文本，超出部分以省略号表示。
func truncateText(text string, max int) string {
	if text == "" {
		return "—"
	}
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max]) + "…"
}

// runWhoami 查看当前登录身份。
func (a *App) runWhoami(args []string) int {
	flags := a.newFlagSet("whoami", "查看当前登录身份")
	output := flags.String("o", "table", "输出格式：table / json")
	server := flags.String("server", "", "服务端地址")
	configPath := flags.String("config", "", "客户端配置文件路径")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")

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

	resp, err := client.do(http.MethodGet, "/api/v1/auth/profile", nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "获取身份失败：%v\n", err)
		return ExitFailure
	}
	if *output == "json" {
		return a.printJsonData(resp)
	}

	profile, err := decodeOne[userProfile](resp)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	fmt.Fprintf(a.stdout, "当前身份\n")
	fmt.Fprintf(a.stdout, "  服务端    : %s\n", client.baseUrl)
	fmt.Fprintf(a.stdout, "  用户名    : %s\n", profile.Username)
	fmt.Fprintf(a.stdout, "  显示名    : %s\n", dashIfEmpty(profile.DisplayName))
	fmt.Fprintf(a.stdout, "  角色      : %s\n", roleNameLabel(profile.Role))
	fmt.Fprintf(a.stdout, "  状态      : %s\n", enabledLabel(profile.Enabled))
	fmt.Fprintf(a.stdout, "  最近登录  : %s\n", formatTimeSafe(profile.LastLoginAt))
	return ExitOk
}

// userProfile 当前用户信息。
type userProfile struct {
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

// roleNameLabel 角色中文标签。
func roleNameLabel(role string) string {
	switch role {
	case "admin":
		return "管理员"
	case "developer":
		return "开发者"
	case "reader":
		return "只读用户"
	default:
		return dashIfEmpty(role)
	}
}

// enabledLabel 启用状态中文标签。
func enabledLabel(enabled bool) string {
	if enabled {
		return "启用"
	}
	return "禁用"
}

// runPasswd 修改当前登录账号的密码。
//
// 用法：
//
//	xrepo passwd --old <旧密码> --new <新密码>
//	xrepo passwd            # 交互式输入
func (a *App) runPasswd(args []string) int {
	flags := a.newFlagSet("passwd", "修改当前账号密码")
	oldPassword := flags.String("old", "", "原密码（不传则交互输入）")
	newPassword := flags.String("new", "", "新密码（不传则交互输入）")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码（用于登录，非原密码）")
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

	oldPass := *oldPassword
	newPass := *newPassword
	if oldPass == "" || newPass == "" {
		reader := newInputReader()
		if oldPass == "" {
			value, promptErr := prompt(reader, "请输入原密码：")
			if promptErr != nil {
				fmt.Fprintf(a.stderr, "读取原密码失败：%v\n", promptErr)
				return ExitFailure
			}
			oldPass = value
		}
		if newPass == "" {
			value, promptErr := prompt(reader, "请输入新密码（至少 8 位）：")
			if promptErr != nil {
				fmt.Fprintf(a.stderr, "读取新密码失败：%v\n", promptErr)
				return ExitFailure
			}
			newPass = value
		}
	}

	_, err = client.doJson(http.MethodPut, "/api/v1/auth/password", map[string]string{
		"oldPassword": oldPass,
		"newPassword": newPass,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "修改密码失败：%v\n", err)
		return ExitFailure
	}
	fmt.Fprintln(a.stdout, "密码修改成功，请使用新密码重新登录。")
	return ExitOk
}
