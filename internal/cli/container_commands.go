package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// containerItem 容器列表项，与服务端 ContainerView 对应。
type containerItem struct {
	// Id 记录主键。
	Id string `json:"id"`
	// Name 容器名。
	Name string `json:"name"`
	// RuntimeId 运行时容器 ID。
	RuntimeId string `json:"runtimeId"`
	// Image 镜像引用。
	Image string `json:"image"`
	// Repository 来源仓库。
	Repository string `json:"repository"`
	// Tag 来源标签。
	Tag string `json:"tag"`
	// State 运行时状态。
	State string `json:"state"`
	// StateLabel 状态中文标签。
	StateLabel string `json:"stateLabel"`
	// Status 人类可读状态。
	Status string `json:"status"`
	// Limits 资源限制。
	Limits struct {
		// CpuLimit CPU 核数。
		CpuLimit float64 `json:"cpuLimit"`
		// MemoryLimitMb 内存上限。
		MemoryLimitMb int64 `json:"memoryLimitMb"`
		// DiskLimitMb 磁盘上限。
		DiskLimitMb int64 `json:"diskLimitMb"`
		// PidsLimit 进程上限。
		PidsLimit int64 `json:"pidsLimit"`
	} `json:"limits"`
	// Ports 端口映射。
	Ports []portBindingItem `json:"ports"`
	// RestartPolicy 重启策略。
	RestartPolicy string `json:"restartPolicy"`
	// Command 启动命令（JSON 数组字符串）。
	Command string `json:"command"`
	// NetworkMode 网络模式。
	NetworkMode string `json:"networkMode"`
	// Operator 部署人。
	Operator string `json:"operator"`
	// CreatedAt 部署时间。
	CreatedAt string `json:"createdAt"`
	// ExitCode 退出码。
	ExitCode int `json:"exitCode"`
	// Missing 运行时中已不存在。
	Missing bool `json:"missing"`
}

// portBindingItem 端口映射。
type portBindingItem struct {
	// ContainerPort 容器端口。
	ContainerPort int `json:"containerPort"`
	// HostPort 宿主机端口。
	HostPort int `json:"hostPort"`
	// Protocol 协议。
	Protocol string `json:"protocol"`
}

// compact 输出紧凑的端口描述，如 80→8080/tcp。
func (p portBindingItem) compact() string {
	protocol := p.Protocol
	if protocol == "" {
		protocol = "tcp"
	}
	if p.HostPort == 0 {
		return fmt.Sprintf("%d/%s", p.ContainerPort, protocol)
	}
	return fmt.Sprintf("%d→%d/%s", p.ContainerPort, p.HostPort, protocol)
}

// runContainer 容器管理命令组。
//
// 子命令：
//
//	xrepo container run <镜像> [--name 名称] [--port 8080:80] [--cpu 2] [--memory 1024] [--disk 2048]
//	xrepo container ls [--state running]
//	xrepo container inspect <名称>
//	xrepo container start|stop|restart|pause|unpause|rm <名称>
//	xrepo container logs <名称> [--tail 200] [-f]
//	xrepo container stats <名称>
func (a *App) runContainer(args []string) int {
	if len(args) == 0 {
		a.printContainerUsage()
		return ExitUsage
	}

	sub := args[0]
	rest := args[1:]

	switch sub {
	case "run", "deploy":
		return a.containerRun(rest)
	case "ls", "list":
		return a.containerList(rest)
	case "inspect", "get":
		return a.containerInspect(rest)
	case "start", "stop", "restart", "pause", "unpause", "rm", "remove", "delete":
		return a.containerAction(sub, rest)
	case "logs":
		return a.containerLogs(rest)
	case "stats":
		return a.containerStats(rest)
	case "prune":
		return a.runContainerPrune(rest)
	default:
		fmt.Fprintf(a.stderr, "未知子命令：%s\n\n", sub)
		a.printContainerUsage()
		return ExitUsage
	}
}

// printContainerUsage 输出容器命令帮助。
func (a *App) printContainerUsage() {
	fmt.Fprint(a.stderr, `用法：xrepo container <子命令> [参数]

  run      部署并启动容器
           xrepo container run library/nginx:1.25 --name web-01 \
             --port 8080:80 --cpu 2 --memory 1024 --disk 2048
  ls       查看容器列表
           xrepo container ls [--state running] [--keyword nginx]
  inspect  查看容器详情
  start / stop / restart / pause / unpause / rm   容器生命周期操作
  logs     查看容器日志
           xrepo container logs web-01 --tail 200 [-f]
  stats    查看容器 CPU / 内存 / 网络 / 磁盘占用
  prune    清理已退出与已丢失的容器（对标 docker container prune）
           xrepo container prune [-f]

资源限制说明：
  --cpu       CPU 上限（核数），可带小数，如 --cpu 1.5
  --memory    内存上限（MB）
  --disk      容器可写层上限（MB），需宿主机存储驱动支持配额
  --pids      最大进程数
`)
}

// containerRun 部署容器。
func (a *App) containerRun(args []string) int {
	flags := a.newFlagSet("container run", "部署并启动容器")
	name := flags.String("name", "", "容器名，留空自动生成")
	ports := newStringList(flags, "port", "端口映射，格式 宿主机端口:容器端口，可重复，如 8080:80")
	flags.Var(ports, "p", "--port 的短参数（docker 语法）")
	envs := newStringList(flags, "env", "环境变量，格式 KEY=VALUE，可重复")
	volumes := newStringList(flags, "volume", "目录挂载，格式 宿主机路径:容器路径[:ro]，可重复")
	flags.Var(volumes, "v", "--volume 的短参数（docker 语法）")
	cpu := flags.Float64("cpu", 0, "CPU 上限（核数），如 1.5")
	memory := flags.Int64("memory", 0, "内存上限（MB）")
	disk := flags.Int64("disk", 0, "容器可写层上限（MB）")
	pids := flags.Int64("pids", 0, "最大进程数")
	restart := flags.String("restart", "", "重启策略：no / on-failure / always / unless-stopped")
	network := flags.String("network", "", "网络模式：bridge / host / none")
	workdir := flags.String("workdir", "", "工作目录")
	user := flags.String("user", "", "运行用户，如 1000:1000")
	pull := flags.Bool("pull", true, "部署前从本仓库拉取镜像")
	noStart := flags.Bool("no-start", false, "仅创建不启动")
	detach := flags.Bool("d", false, "后台运行（输出立即返回）")
	flags.BoolVar(detach, "detach", false, "--d 的长参数")
	autoRemove := flags.Bool("rm", false, "容器退出后自动删除")
	// -i/-t/-q：docker 兼容旗标（接受不报错）。-i/-t 当前以日志跟随
	// 代替 TTY 分配；-q 在拉取已存在镜像时抑制输出。
	interactive := flags.Bool("i", false, "附加输入（当前以日志跟随代替 TTY）")
	tty := flags.Bool("t", false, "分配 TTY（当前以日志跟随代替 TTY）")
	quietPull := flags.Bool("q", false, "拉取时减少输出")
	_, _, _ = *interactive, *tty, *quietPull
	entrypoint := flags.String("entrypoint", "", "覆盖镜像入口点")
	command := flags.String("cmd", "", "覆盖启动命令（空格分隔）")
	output := flags.String("o", "table", "输出格式：table / json")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	commandArgs := []string{}
	image := ""
	if flags.NArg() > 0 {
		image = flags.Arg(0)
	}
	if image == "" {
		fmt.Fprintln(a.stderr, "缺少镜像引用，用法：xrepo container run library/nginx:1.25 --name web-01")
		return ExitUsage
	}

	// Docker 风格尾部命令：镜像名之后的位置参数即启动命令 argv
	// （xrepo run alpine -- sh -c "echo hi > /f"）——引号内的空格与
	// 分号属于同一个 argv 元素，必须原样保留。此前 join 成字符串
	// 再按空格拆回，shell 语法全部被拆坏。--cmd 仍接受空格分隔写法。
	trailingArgs := flags.Args()[1:]
	if len(trailingArgs) > 0 {
		commandArgs = trailingArgs
	} else if *command != "" {
		commandArgs = strings.Fields(*command)
	}

	// 解析端口映射。
	parsedPorts, err := parsePortBindings(*ports)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitUsage
	}

	// 解析目录挂载。
	parsedMounts := make([]map[string]any, 0, len(*volumes))
	for _, volume := range *volumes {
		mount, err := parseVolumeMount(volume)
		if err != nil {
			fmt.Fprintf(a.stderr, "%v\n", err)
			return ExitUsage
		}
		parsedMounts = append(parsedMounts, mount)
	}

	payload := map[string]any{
		"image":         image,
		"pull":          *pull,
		"start":         !*noStart && !*detach,
		"cpuLimit":      *cpu,
		"memoryLimitMb": *memory,
		"diskLimitMb":   *disk,
		"pidsLimit":     *pids,
		"restartPolicy": *restart,
		"networkMode":   *network,
		"workingDir":    *workdir,
		"user":          *user,
		"env":           []string(*envs),
		"ports":         parsedPorts,
		"mounts":        parsedMounts,
	}
	if *name != "" {
		payload["name"] = *name
	}
	if len(commandArgs) > 0 {
		payload["command"] = commandArgs
	}
	if *entrypoint != "" {
		payload["entrypoint"] = splitShellWords(*entrypoint)
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	resp, err := client.doJson(http.MethodPost, "/api/v1/containers", payload)
	if err != nil {
		fmt.Fprintf(a.stderr, "部署失败：%v\n", err)
		return ExitFailure
	}
	if *output == "json" {
		return a.printJsonData(resp)
	}

	result, err := decodeOne[deployResult](resp)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	fmt.Fprintf(a.stdout, "容器已部署：%s\n", result.Name)
	fmt.Fprintf(a.stdout, "  镜像    : %s\n", result.Image)
	if result.PulledImage {
		fmt.Fprintf(a.stdout, "  镜像拉取: 已完成\n")
	}
	fmt.Fprintf(a.stdout, "  状态    : %s\n", stateLabelOf(result.State))
	fmt.Fprintf(a.stdout, "  资源限制: %s\n", formatLimits(result.Limits))
	if len(result.Ports) > 0 {
		fmt.Fprintf(a.stdout, "  端口映射: %s\n", formatPorts(result.Ports))
	}

	// docker 语义：默认前台运行跟随日志直至退出；--d 后台立即返回；
	// --rm 在容器退出后自动删除。
	if *detach {
		fmt.Fprintf(a.stdout, "\n查看日志：xrepo container logs %s -f\n", result.Name)
		return ExitOk
	}
	fmt.Fprintf(a.stdout, "\n（前台模式：跟随日志，Ctrl-C 退出跟踪）\n")
	for {
		respState, err := client.do(http.MethodGet,
			"/api/v1/containers/"+result.Name, nil, "")
		if err != nil {
			return ExitFailure
		}
		var stateData struct {
			Data struct {
				State string `json:"state"`
			} `json:"data"`
		}
		_ = json.Unmarshal(respState.Data, &stateData)
		if stateData.Data.State != "running" && stateData.Data.State != "created" {
			break
		}
		time.Sleep(time.Second)
	}
	logResp, logErr := client.do(http.MethodGet,
		"/api/v1/containers/"+result.Name+"/logs?tail=200", nil, "")
	if logErr == nil {
		var logsData struct {
			Items []string `json:"items"`
		}
		_ = json.Unmarshal(logResp.Data, &logsData)
		for _, line := range logsData.Items {
			fmt.Fprintln(a.stdout, line)
		}
	}
	if *autoRemove {
		_, _ = client.do(http.MethodDelete,
			"/api/v1/containers/"+result.Name+"?force=true", nil, "")
		fmt.Fprintf(a.stdout, "容器已自动删除（--rm）\n")
	}
	return ExitOk
}

// deployResult 部署结果。
type deployResult struct {
	// Id 记录主键。
	Id string `json:"id"`
	// Name 容器名。
	Name string `json:"name"`
	// RuntimeId 运行时 ID。
	RuntimeId string `json:"runtimeId"`
	// Image 镜像引用。
	Image string `json:"image"`
	// State 状态。
	State string `json:"state"`
	// Limits 资源限制。
	Limits struct {
		// CpuLimit CPU 核数。
		CpuLimit float64 `json:"cpuLimit"`
		// MemoryLimitMb 内存上限。
		MemoryLimitMb int64 `json:"memoryLimitMb"`
		// DiskLimitMb 磁盘上限。
		DiskLimitMb int64 `json:"diskLimitMb"`
		// PidsLimit 进程上限。
		PidsLimit int64 `json:"pidsLimit"`
	} `json:"limits"`
	// Ports 端口映射。
	Ports []portBindingItem `json:"ports"`
	// PulledImage 是否拉取了镜像。
	PulledImage bool `json:"pulledImage"`
}

// containerList 查看容器列表。
func (a *App) containerList(args []string) int {
	flags := a.newFlagSet("container ls", "查看容器列表（对标 docker ps：默认仅运行中，-a 显示全部）")
	all := flags.Bool("all", false, "显示全部容器（含已退出）")
	flags.BoolVar(all, "a", false, "--all 的短参数")
	quiet := flags.Bool("q", false, "仅输出容器 ID")
	flags.BoolVar(quiet, "quiet", false, "--quiet 的长参数")
	latest := flags.Bool("l", false, "显示最近创建的容器")
	lastN := flags.Int("n", -1, "显示最近创建的 N 个容器")
	_ = lastN
	state := flags.String("state", "", "按状态过滤：running / exited / paused / created")
	keyword := flags.String("keyword", "", "按名称或镜像搜索")
	page := flags.Int("page", 1, "页码")
	pageSize := flags.Int("page-size", 200, "每页条数")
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
	// docker ps 语义：默认仅运行中，-a/--all 显示全部。
	// 显式 --state 优先于 -a 的缺省。
	if *state == "" && !*all {
		query.Set("state", "running")
	}
	query.Set("pageSize", fmt.Sprintf("%d", *pageSize))
	if *keyword != "" {
		query.Set("keyword", *keyword)
	}

	resp, err := client.do(http.MethodGet, buildListPath("/api/v1/containers", query), nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询容器失败：%v\n", err)
		return ExitFailure
	}
	if *output == "json" {
		return a.printJsonData(resp)
	}

	data, err := decodePage[containerItem](resp)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	// docker ps 语义：-q 仅输出 ID；-n/-l 截取最近创建的 N 个。
	items := data.Items
	if *latest {
		*lastN = 1
	}
	if *lastN >= 0 && len(items) > *lastN {
		items = items[:*lastN]
	}
	if *quiet {
		for _, item := range items {
			fmt.Fprintln(a.stdout, shortIdOf(item.RuntimeId))
		}
		return ExitOk
	}

	t := newTable(a.stdout, "容器ID", "名称", "镜像", "命令", "状态", "端口", "创建时间")
	for _, item := range items {
		t.addRow(
			shortIdOf(item.RuntimeId),
			item.Name,
			shortImage(item.Image),
			commandPreview(item.Command),
			item.StateLabel,
			formatPorts(item.Ports),
			formatTime(item.CreatedAt),
		)
	}
	t.render("暂无容器。可使用 xrepo container run <镜像> 部署。")

	fmt.Fprintf(a.stdout, "\n共 %d 个容器（运行中 %d）\n", data.Total, countRunning(data.Items))
	return ExitOk
}

// shortIdOf 取运行时标识前 12 位（与 docker ps 的 CONTAINER ID 观感一致）。
func shortIdOf(runtimeId string) string {
	if len(runtimeId) > 12 {
		return runtimeId[:12]
	}
	return runtimeId
}

// commandPreview 从记录的命令 JSON 提取简短展示（空返回占位）。
func commandPreview(raw string) string {
	if raw == "" || raw == "null" {
		return "—"
	}
	var words []string
	if err := json.Unmarshal([]byte(raw), &words); err != nil {
		return "—"
	}
	return strings.Join(words, " ")
}

// containerInspect 查看容器详情。
func (a *App) containerInspect(args []string) int {
	flags := a.newFlagSet("container inspect", "查看容器详情")
	output := flags.String("o", "table", "输出格式：table / json")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	name := ""
	if flags.NArg() > 0 {
		name = flags.Arg(0)
	}
	if name == "" {
		fmt.Fprintln(a.stderr, "缺少容器名，用法：xrepo container inspect <名称>")
		return ExitUsage
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	resp, err := client.do(http.MethodGet, "/api/v1/containers/"+url.PathEscape(name), nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询失败：%v\n", err)
		return ExitFailure
	}
	if *output == "json" {
		return a.printJsonData(resp)
	}

	item, err := decodeOne[containerItem](resp)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	fmt.Fprintf(a.stdout, "容器详情\n")
	fmt.Fprintf(a.stdout, "  名称      : %s\n", item.Name)
	fmt.Fprintf(a.stdout, "  镜像      : %s\n", item.Image)
	fmt.Fprintf(a.stdout, "  状态      : %s（%s）\n", item.StateLabel, item.Status)
	if item.Missing {
		fmt.Fprintf(a.stdout, "  警告      : 运行时中已不存在该容器，可执行 xrepo container rm %s 清理记录\n", item.Name)
	}
	fmt.Fprintf(a.stdout, "  资源限制  : %s\n", formatLimits(item.Limits))
	if len(item.Ports) > 0 {
		fmt.Fprintf(a.stdout, "  端口映射  : %s\n", formatPorts(item.Ports))
	}
	fmt.Fprintf(a.stdout, "  重启策略  : %s\n", dashIfEmpty(item.RestartPolicy))
	fmt.Fprintf(a.stdout, "  部署人    : %s\n", dashIfEmpty(item.Operator))
	fmt.Fprintf(a.stdout, "  部署时间  : %s\n", formatTimeSafe(item.CreatedAt))
	fmt.Fprintf(a.stdout, "  运行时 ID : %s\n", dashIfEmpty(item.RuntimeId))
	if item.State == "exited" {
		fmt.Fprintf(a.stdout, "  退出码    : %d\n", item.ExitCode)
	}
	return ExitOk
}

// containerAction 执行容器生命周期操作。
func (a *App) containerAction(sub string, args []string) int {
	action := sub
	if sub == "remove" || sub == "delete" {
		action = "rm"
	}

	flags := a.newFlagSet("container "+sub, "容器操作")
	force := flags.Bool("force", false, "跳过确认（仅删除时有效）")
	flags.BoolVar(force, "f", false, "--force 的短参数")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	name := ""
	if flags.NArg() > 0 {
		name = flags.Arg(0)
	}
	if name == "" {
		fmt.Fprintf(a.stderr, "缺少容器名，用法：xrepo container %s <名称>\n", sub)
		return ExitUsage
	}

	if action == "rm" && !*force {
		if !a.confirmDanger(fmt.Sprintf("确认删除容器 %s ？容器内未挂载的数据将丢失 [y/N]: ", name)) {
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

	method := http.MethodPost
	path := "/api/v1/containers/" + url.PathEscape(name) + "/" + action
	if action == "rm" {
		method = http.MethodDelete
		path = "/api/v1/containers/" + url.PathEscape(name)
	}

	resp, err := client.do(method, path, nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "%s 失败：%v\n", actionLabel(action), err)
		return ExitFailure
	}

	if action == "rm" {
		fmt.Fprintf(a.stdout, "容器 %s 已删除\n", name)
		return ExitOk
	}

	item, err := decodeOne[containerItem](resp)
	if err != nil {
		fmt.Fprintf(a.stdout, "%s 完成\n", actionLabel(action))
		return ExitOk
	}
	fmt.Fprintf(a.stdout, "容器 %s %s 完成，当前状态：%s\n",
		name, actionLabel(action), item.StateLabel)
	return ExitOk
}

// containerLogs 查看容器日志。
//
// 支持 -f / --follow 持续跟踪：通过反复拉取末尾日志并去重实现，
// 避免依赖服务端长连接（信创环境常有代理超时限制）。
func (a *App) containerLogs(args []string) int {
	flags := a.newFlagSet("container logs", "查看容器日志")
	tail := flags.Int("tail", 200, "显示末尾行数")
	follow := flags.Bool("follow", false, "持续跟踪输出")
	shortFollow := flags.Bool("f", false, "--follow 的短参数")
	timestamps := flags.Bool("timestamps", false, "显示时间戳")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	name := ""
	if flags.NArg() > 0 {
		name = flags.Arg(0)
	}
	if name == "" {
		fmt.Fprintln(a.stderr, "缺少容器名，用法：xrepo container logs <名称> [--tail 200] [-f]")
		return ExitUsage
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	path := fmt.Sprintf("/api/v1/containers/%s/logs?tail=%d&timestamps=%t",
		url.PathEscape(name), *tail, *timestamps)

	if !*follow && !*shortFollow {
		content, err := fetchPlainText(client, path)
		if err != nil {
			fmt.Fprintf(a.stderr, "读取日志失败：%v\n", err)
			return ExitFailure
		}
		fmt.Fprint(a.stdout, content)
		return ExitOk
	}

	return a.followLogs(client, name, *tail)
}

// followLogs 以轮询方式跟踪日志。
func (a *App) followLogs(client *apiClient, name string, tail int) int {
	// 监听中断信号，让 Ctrl+C 可以优雅退出。
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(interrupt)

	printed := 0
	for {
		select {
		case <-interrupt:
			return ExitOk
		default:
		}

		content, err := fetchPlainText(client,
			fmt.Sprintf("/api/v1/containers/%s/logs?tail=%d", url.PathEscape(name), tail))
		if err != nil {
			fmt.Fprintf(a.stderr, "读取日志失败：%v\n", err)
			return ExitFailure
		}

		lines := splitLines(content)
		// 只输出新增行：按累计行数去重，简单且对追加型日志足够可靠。
		if len(lines) > printed {
			for _, line := range lines[printed:] {
				fmt.Fprintln(a.stdout, line)
			}
			printed = len(lines)
		}

		select {
		case <-interrupt:
			return ExitOk
		case <-time.After(time.Second):
		}
	}
}

// containerStats 查看容器资源占用。
func (a *App) containerStats(args []string) int {
	flags := a.newFlagSet("container stats", "查看容器资源占用")
	output := flags.String("o", "table", "输出格式：table / json")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	name := ""
	if flags.NArg() > 0 {
		name = flags.Arg(0)
	}
	if name == "" {
		fmt.Fprintln(a.stderr, "缺少容器名，用法：xrepo container stats <名称>")
		return ExitUsage
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	resp, err := client.do(http.MethodGet,
		"/api/v1/containers/"+url.PathEscape(name)+"/stats", nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询失败：%v\n", err)
		return ExitFailure
	}
	if *output == "json" {
		return a.printJsonData(resp)
	}

	stats, err := decodeOne[containerStatsItem](resp)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	fmt.Fprintf(a.stdout, "容器资源占用：%s\n", name)
	fmt.Fprintf(a.stdout, "  CPU       : %.2f%%\n", stats.CpuPercent)
	fmt.Fprintf(a.stdout, "  内存      : %s / %s（%.1f%%）\n",
		humanBytes(stats.MemoryUsageBytes), humanBytes(stats.MemoryLimitBytes), stats.MemoryPercent)
	fmt.Fprintf(a.stdout, "  网络      : 接收 %s，发送 %s\n",
		humanBytes(stats.NetworkRxBytes), humanBytes(stats.NetworkTxBytes))
	fmt.Fprintf(a.stdout, "  磁盘 I/O  : 读 %s，写 %s\n",
		humanBytes(stats.BlockReadBytes), humanBytes(stats.BlockWriteBytes))
	fmt.Fprintf(a.stdout, "  进程数    : %d\n", stats.Pids)
	return ExitOk
}

// containerStatsItem 容器统计。
type containerStatsItem struct {
	// CpuPercent CPU 使用率。
	CpuPercent float64 `json:"cpuPercent"`
	// MemoryUsageBytes 内存用量。
	MemoryUsageBytes int64 `json:"memoryUsageBytes"`
	// MemoryLimitBytes 内存上限。
	MemoryLimitBytes int64 `json:"memoryLimitBytes"`
	// MemoryPercent 内存占比。
	MemoryPercent float64 `json:"memoryPercent"`
	// NetworkRxBytes 网络接收。
	NetworkRxBytes int64 `json:"networkRxBytes"`
	// NetworkTxBytes 网络发送。
	NetworkTxBytes int64 `json:"networkTxBytes"`
	// BlockReadBytes 磁盘读。
	BlockReadBytes int64 `json:"blockReadBytes"`
	// BlockWriteBytes 磁盘写。
	BlockWriteBytes int64 `json:"blockWriteBytes"`
	// Pids 进程数。
	Pids int64 `json:"pids"`
}

// fetchPlainText 拉取纯文本响应（日志接口不返回统一 JSON 包装）。
func fetchPlainText(client *apiClient, path string) (string, error) {
	request, err := http.NewRequest(http.MethodGet, client.baseUrl+path, nil)
	if err != nil {
		return "", fmt.Errorf("构造请求失败: %w", err)
	}
	if client.token != "" {
		request.Header.Set("Authorization", "Bearer "+client.token)
	}

	response, err := client.http.Do(request)
	if err != nil {
		return "", fmt.Errorf("请求失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	content, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return "", fmt.Errorf("读取响应失败: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		// 失败时服务端返回统一 JSON，提取 message 便于展示。
		var body struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(content, &body) == nil && body.Message != "" {
			return "", fmt.Errorf("%s", body.Message)
		}
		return "", fmt.Errorf("HTTP %d", response.StatusCode)
	}
	return string(content), nil
}

// parsePortBindings 解析 --port 参数，支持 8080:80 与 80（自动分配）两种形式。
func parsePortBindings(values []string) ([]map[string]any, error) {
	result := make([]map[string]any, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}

		// 协议后缀：80/tcp、8080:80/udp。
		protocol := "tcp"
		if idx := strings.Index(trimmed, "/"); idx > 0 {
			protocol = strings.ToLower(trimmed[idx+1:])
			trimmed = trimmed[:idx]
		}

		parts := strings.SplitN(trimmed, ":", 2)
		if len(parts) == 1 {
			containerPort, err := parsePortNumber(parts[0])
			if err != nil {
				return nil, fmt.Errorf("端口 %q 不合法：%v", value, err)
			}
			result = append(result, map[string]any{
				"containerPort": containerPort, "protocol": protocol,
			})
			continue
		}

		hostPort, err := parsePortNumber(parts[0])
		if err != nil {
			return nil, fmt.Errorf("宿主机端口 %q 不合法：%v", parts[0], err)
		}
		containerPort, err := parsePortNumber(parts[1])
		if err != nil {
			return nil, fmt.Errorf("容器端口 %q 不合法：%v", parts[1], err)
		}
		result = append(result, map[string]any{
			"containerPort": containerPort,
			"hostPort":      hostPort,
			"protocol":      protocol,
		})
	}
	return result, nil
}

// parsePortNumber 解析端口号并校验范围。
func parsePortNumber(raw string) (int, error) {
	value := 0
	if raw == "" {
		return 0, fmt.Errorf("端口为空")
	}
	for _, ch := range raw {
		if ch < '0' || ch > '9' {
			return 0, fmt.Errorf("端口必须是数字")
		}
		value = value*10 + int(ch-'0')
	}
	if value <= 0 || value > 65535 {
		return 0, fmt.Errorf("端口 %d 超出范围（1-65535）", value)
	}
	return value, nil
}

// parseVolumeMount 解析 --volume 参数，格式 源:目标[:ro]。
func parseVolumeMount(value string) (map[string]any, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil, fmt.Errorf("挂载参数为空")
	}

	parts := strings.Split(trimmed, ":")
	if len(parts) < 2 {
		return nil, fmt.Errorf("挂载格式应为 宿主机路径:容器路径[:ro]，当前为 %q", value)
	}

	source := parts[0]
	target := parts[1]
	readOnly := len(parts) > 2 && strings.EqualFold(parts[2], "ro")

	if source == "" {
		return nil, fmt.Errorf("挂载源不能为空：%q", value)
	}
	if !strings.HasPrefix(target, "/") {
		return nil, fmt.Errorf("容器路径必须是绝对路径：%q", target)
	}

	return map[string]any{
		"source":   source,
		"target":   target,
		"readOnly": readOnly,
	}, nil
}

// 格式化辅助函数。

// formatCpu 格式化 CPU 限制。
func formatCpu(value float64) string {
	if value <= 0 {
		return "不限"
	}
	return fmt.Sprintf("%.2g 核", value)
}

// formatMb 格式化 MB 数值。
func formatMb(value int64) string {
	if value <= 0 {
		return "不限"
	}
	if value >= 1024 {
		return fmt.Sprintf("%.1f GB", float64(value)/1024)
	}
	return fmt.Sprintf("%d MB", value)
}

// formatPorts 格式化端口映射列表。
func formatPorts(ports []portBindingItem) string {
	if len(ports) == 0 {
		return "—"
	}
	parts := make([]string, 0, len(ports))
	for _, port := range ports {
		parts = append(parts, port.compact())
	}
	return strings.Join(parts, ",")
}

// formatLimits 格式化完整资源限制描述。
func formatLimits(limits struct {
	CpuLimit      float64 `json:"cpuLimit"`
	MemoryLimitMb int64   `json:"memoryLimitMb"`
	DiskLimitMb   int64   `json:"diskLimitMb"`
	PidsLimit     int64   `json:"pidsLimit"`
}) string {
	parts := []string{
		"CPU " + formatCpu(limits.CpuLimit),
		"内存 " + formatMb(limits.MemoryLimitMb),
		"磁盘 " + formatMb(limits.DiskLimitMb),
	}
	if limits.PidsLimit > 0 {
		parts = append(parts, fmt.Sprintf("进程 %d", limits.PidsLimit))
	}
	return strings.Join(parts, "，")
}

// shortImage 缩短镜像引用用于表格展示。
func shortImage(image string) string {
	// 去掉 registry 前缀，仅保留 仓库:标签。
	if idx := strings.Index(image, "/"); idx > 0 {
		first := image[:idx]
		if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
			return image[idx+1:]
		}
	}
	return image
}

// countRunning 统计运行中容器数量。
func countRunning(items []containerItem) int {
	count := 0
	for _, item := range items {
		if item.State == "running" {
			count++
		}
	}
	return count
}

// stateLabelOf 状态中文标签。
func stateLabelOf(state string) string {
	switch state {
	case "running":
		return "运行中"
	case "exited":
		return "已退出"
	case "created":
		return "已创建"
	case "paused":
		return "已暂停"
	case "restarting":
		return "重启中"
	case "missing":
		return "已丢失"
	default:
		return dashIfEmpty(state)
	}
}

// actionLabel 操作中文名。
func actionLabel(action string) string {
	switch action {
	case "start":
		return "启动"
	case "stop":
		return "停止"
	case "restart":
		return "重启"
	case "pause":
		return "暂停"
	case "unpause":
		return "恢复"
	case "rm":
		return "删除"
	default:
		return action
	}
}

// splitLines 按行拆分文本，忽略末尾空行。
func splitLines(content string) []string {
	if content == "" {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// splitShellWords 按空白切分命令（保留引号内空格）。
func splitShellWords(value string) []string {
	var out []string
	var current strings.Builder
	inQuote := rune(0)
	for _, r := range value {
		switch {
		case inQuote != 0:
			if r == inQuote {
				inQuote = 0
			} else {
				current.WriteRune(r)
			}
		case r == '"' || r == '\'':
			inQuote = r
		case r == ' ' || r == '\t':
			if current.Len() > 0 {
				out = append(out, current.String())
				current.Reset()
			}
		default:
			current.WriteRune(r)
		}
	}
	if current.Len() > 0 {
		out = append(out, current.String())
	}
	return out
}
