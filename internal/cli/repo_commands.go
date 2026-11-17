package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// repositoryDetail 仓库详情，字段与服务端 model.Repository 对应。
type repositoryDetail struct {
	// Id 主键。
	Id string `json:"id"`
	// Name 仓库全名。
	Name string `json:"name"`
	// Namespace 命名空间。
	Namespace string `json:"namespace"`
	// Description 描述。
	Description string `json:"description"`
	// Visibility 可见性。
	Visibility string `json:"visibility"`
	// PullCount 拉取次数。
	PullCount int64 `json:"pullCount"`
	// TagsCount 标签数量。
	TagsCount int `json:"tagsCount"`
	// SizeBytes 占用空间。
	SizeBytes int64 `json:"sizeBytes"`
	// CreatedBy 创建人。
	CreatedBy string `json:"createdBy"`
	// CreatedAt 创建时间。
	CreatedAt string `json:"createdAt"`
	// UpdatedAt 更新时间。
	UpdatedAt string `json:"updatedAt"`
}

// runRepo 仓库管理命令组。
//
// 子命令：
//
//	xrepo repo create --name nginx --desc "Web 服务" --visibility private
//	xrepo repo update library/nginx --desc "新描述" --visibility public
//	xrepo repo inspect library/nginx
func (a *App) runRepo(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(a.stderr, `用法：xrepo repo <create|update|inspect|list|tags|delete> [参数]

  create   --name <仓库名> [--desc 描述] [--visibility private|public]
  update   <仓库名> [--desc 描述] [--visibility private|public]
  inspect  <仓库名>            查看仓库详情（含 CLI 使用示例）
  list     [关键词]            列出全部仓库（对标 docker search 的本仓库版）
  tags     <仓库名>            列出仓库下的全部标签
  delete   <仓库名> [-f]       删除仓库（强制要求先清空标签）`)
		return ExitUsage
	}

	sub := args[0]
	rest := args[1:]

	flags := a.newFlagSet("repo "+sub, "仓库管理")
	name := flags.String("name", "", "仓库名")
	desc := flags.String("desc", "", "仓库描述")
	visibility := flags.String("visibility", "", "可见性：private / public")
	force := flags.Bool("f", false, "跳过确认（delete 子命令）")
	flags.BoolVar(force, "force", false, "--f 的长参数")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	output := flags.String("o", "table", "输出格式：table / json")
	page := flags.Int("page", 1, "页码（list 子命令）")
	pageSize := flags.Int("page-size", 50, "每页条数（list 子命令）")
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
	case "create":
		target := *name
		if target == "" && flags.NArg() > 0 {
			target = flags.Arg(0)
		}
		if target == "" {
			fmt.Fprintln(a.stderr, "缺少仓库名，用法：xrepo repo create --name <仓库名>")
			return ExitUsage
		}

		payload := map[string]string{
			"name":        target,
			"description": *desc,
			"visibility":  *visibility,
		}
		resp, err := client.doJson(http.MethodPost, "/api/v1/repositories", payload)
		if err != nil {
			fmt.Fprintf(a.stderr, "创建仓库失败：%v\n", err)
			return ExitFailure
		}
		if *output == "json" {
			return a.printJsonData(resp)
		}
		repo, err := decodeOne[repositoryDetail](resp)
		if err != nil {
			fmt.Fprintf(a.stderr, "%v\n", err)
			return ExitFailure
		}
		fmt.Fprintf(a.stdout, "仓库已创建：%s（可见性 %s）\n", repo.Name, repo.Visibility)
		return ExitOk

	case "update":
		target := *name
		if target == "" && flags.NArg() > 0 {
			target = flags.Arg(0)
		}
		if target == "" {
			fmt.Fprintln(a.stderr, "缺少仓库名，用法：xrepo repo update <仓库名> --desc ...")
			return ExitUsage
		}
		if *desc == "" && *visibility == "" {
			fmt.Fprintln(a.stderr, "至少需要指定 --desc 或 --visibility")
			return ExitUsage
		}

		// 描述允许显式清空，因此用指针区分「未传」与「传空字符串」。
		payload := map[string]any{}
		if *desc != "" {
			payload["description"] = *desc
		}
		if *visibility != "" {
			payload["visibility"] = *visibility
		}

		resp, err := client.doJson(http.MethodPut, "/api/v1/repositories/"+target, payload)
		if err != nil {
			fmt.Fprintf(a.stderr, "更新仓库失败：%v\n", err)
			return ExitFailure
		}
		if *output == "json" {
			return a.printJsonData(resp)
		}
		fmt.Fprintf(a.stdout, "仓库 %s 已更新\n", target)
		return ExitOk

	case "inspect":
		target := *name
		if target == "" && flags.NArg() > 0 {
			target = flags.Arg(0)
		}
		if target == "" {
			fmt.Fprintln(a.stderr, "缺少仓库名，用法：xrepo repo inspect <仓库名>")
			return ExitUsage
		}
		return a.inspectRepository(client, target, *output)

	case "list", "ls":
		keyword := ""
		if flags.NArg() > 0 {
			keyword = flags.Arg(0)
		}
		return a.listRepositories(client, keyword, *page, *pageSize, *output)

	case "tags":
		target := *name
		if target == "" && flags.NArg() > 0 {
			target = flags.Arg(0)
		}
		if target == "" {
			fmt.Fprintln(a.stderr, "缺少仓库名，用法：xrepo repo tags <仓库名>")
			return ExitUsage
		}
		return a.listRepositoryTags(client, target, *output)

	case "delete", "rm":
		target := *name
		if target == "" && flags.NArg() > 0 {
			target = flags.Arg(0)
		}
		if target == "" {
			fmt.Fprintln(a.stderr, "缺少仓库名，用法：xrepo repo delete <仓库名> [-f]")
			return ExitUsage
		}
		return a.deleteRepository(client, target, *force)

	default:
		fmt.Fprintf(a.stderr, "未知子命令：%s\n", sub)
		return ExitUsage
	}
}

// listRepositoryTags 列出仓库下的全部标签（对标 docker image ls <repo>）。
func (a *App) listRepositoryTags(client *apiClient, repository, output string) int {
	resp, err := client.do(http.MethodGet,
		"/api/v1/repositories/"+url.PathEscape(repository)+"/tags?page=1&pageSize=200", nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询标签失败：%v\n", err)
		return ExitFailure
	}
	if output == "json" {
		return a.printJsonData(resp)
	}

	page, err := decodePage[tagItem](resp)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	t := newTable(a.stdout, "TAG", "PLATFORM", "SIZE", "DIGEST", "PUSHED_BY", "UPDATED")
	for _, item := range page.Items {
		t.addRow(
			item.Name,
			dashIfEmpty(item.Platform),
			humanBytes(item.SizeBytes),
			shortDigest(item.Digest),
			dashIfEmpty(item.PushedBy),
			formatTimeSafe(item.UpdatedAt),
		)
	}
	t.render("暂无标签")

	fmt.Fprintf(a.stdout, "\n%s 共 %d 个标签\n", repository, page.Total)
	return ExitOk
}

// deleteRepository 删除仓库。
//
// 服务端会拒绝删除仍有标签的仓库，这里先给出明确提示与下一步命令，
// 避免用户看到裸错误码。
func (a *App) deleteRepository(client *apiClient, repository string, force bool) int {
	if !force {
		confirmed, _ := confirmAction(fmt.Sprintf("确认删除仓库 %s ？[y/N]: ", repository))
		if !confirmed {
			fmt.Fprintln(a.stdout, "已取消")
			return ExitOk
		}
	}

	resp, err := client.do(http.MethodDelete,
		"/api/v1/repositories/"+url.PathEscape(repository), nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "删除仓库 %s 失败：%v\n", repository, err)
		fmt.Fprintf(a.stderr, "提示：仓库仍有标签时需先删除标签——xrepo rmi %s\n", repository)
		return ExitFailure
	}
	fmt.Fprintf(a.stdout, "仓库已删除：%s（%s）\n", repository, resp.Message)
	return ExitOk
}

// inspectRepository 展示仓库详情与常用操作命令。
func (a *App) inspectRepository(client *apiClient, name, output string) int {
	resp, err := client.do(http.MethodGet, "/api/v1/repositories/"+name, nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询仓库失败：%v\n", err)
		return ExitFailure
	}
	if output == "json" {
		return a.printJsonData(resp)
	}

	repo, err := decodeOne[repositoryDetail](resp)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	// 查询标签以给出可用的镜像引用示例。
	tagResp, err := client.do(http.MethodGet,
		"/api/v1/repositories/"+name+"/tags?page=1&pageSize=100", nil, "")
	var firstTag string
	if err == nil {
		if page, decodeErr := decodePage[tagItem](tagResp); decodeErr == nil && len(page.Items) > 0 {
			firstTag = page.Items[0].Name
		}
	}
	if firstTag == "" {
		firstTag = "latest"
	}

	visibility := repo.Visibility
	if visibility == "" {
		visibility = "private"
	}

	fmt.Fprintf(a.stdout, "仓库详情\n")
	fmt.Fprintf(a.stdout, "  名称      : %s\n", repo.Name)
	fmt.Fprintf(a.stdout, "  命名空间  : %s\n", orDefault(repo.Namespace, "—"))
	fmt.Fprintf(a.stdout, "  可见性    : %s\n", visibility)
	fmt.Fprintf(a.stdout, "  描述      : %s\n", orDefault(repo.Description, "—"))
	fmt.Fprintf(a.stdout, "  标签数    : %d\n", repo.TagsCount)
	fmt.Fprintf(a.stdout, "  占用空间  : %s\n", humanBytes(repo.SizeBytes))
	fmt.Fprintf(a.stdout, "  拉取次数  : %d\n", repo.PullCount)
	fmt.Fprintf(a.stdout, "  创建人    : %s\n", orDefault(repo.CreatedBy, "—"))
	fmt.Fprintf(a.stdout, "  创建时间  : %s\n", formatTimeSafe(repo.CreatedAt))
	fmt.Fprintf(a.stdout, "  更新时间  : %s\n", formatTimeSafe(repo.UpdatedAt))
	fmt.Fprintf(a.stdout, "\n常用操作：\n")
	fmt.Fprintf(a.stdout, "  xrepo ls %s\n", repo.Name)
	fmt.Fprintf(a.stdout, "  xrepo pull %s:%s -f image.tar\n", repo.Name, firstTag)
	fmt.Fprintf(a.stdout, "  xrepo repo update %s --visibility public\n", repo.Name)
	return ExitOk
}

// runStatus 查看服务端整体状态：健康、版本、概览与存储。
//
// 该命令把服务端多个只读接口聚合为一次调用，适合巡检脚本与排障时快速确认。
func (a *App) runStatus(args []string) int {
	flags := a.newFlagSet("status", "查看服务端状态概览")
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

	// 健康检查无需认证，失败即视为服务不可用。
	healthResp, err := client.do(http.MethodGet, "/api/v1/healthz", nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "服务不可用（%s）：%v\n", client.baseUrl, err)
		return ExitFailure
	}

	summary, summaryErr := client.do(http.MethodGet, "/api/v1/dashboard/summary", nil, "")
	stats, statsErr := client.do(http.MethodGet, "/api/v1/storage/stats", nil, "")
	version, versionErr := client.do(http.MethodGet, "/api/v1/version", nil, "")

	if *output == "json" {
		result := map[string]any{"health": jsonRawOf(healthResp)}
		if summaryErr == nil {
			result["summary"] = jsonRawOf(summary)
		}
		if statsErr == nil {
			result["storage"] = jsonRawOf(stats)
		}
		if versionErr == nil {
			result["version"] = jsonRawOf(version)
		}
		return a.printJson(result)
	}

	fmt.Fprintf(a.stdout, "服务状态\n")
	fmt.Fprintf(a.stdout, "  服务地址  : %s\n", client.baseUrl)
	fmt.Fprintf(a.stdout, "  健康状态  : 正常\n")

	if versionErr == nil {
		if info, err := decodeOne[serviceVersion](version); err == nil {
			fmt.Fprintf(a.stdout, "  服务版本  : %s\n", info.Version)
			fmt.Fprintf(a.stdout, "  仓库地址  : %s\n", orDefault(info.RegistryHost, "—"))
		}
	}

	if summaryErr == nil {
		if data, err := decodeOne[dashboardSummary](summary); err == nil {
			fmt.Fprintf(a.stdout, "  仓库数量  : %d\n", data.RepositoryCount)
			fmt.Fprintf(a.stdout, "  用户数量  : %d\n", data.UserCount)
			fmt.Fprintf(a.stdout, "  镜像层数  : %d\n", data.LayerCount)
			fmt.Fprintf(a.stdout, "  数据块数  : %d\n", data.BlobCount)
			fmt.Fprintf(a.stdout, "  已用空间  : %s\n", humanBytes(data.TotalBytes))
		}
	}

	if statsErr == nil {
		if data, err := decodeOne[storageStats](stats); err == nil {
			if data.DiskTotal > 0 {
				usage := float64(data.DiskTotal-data.DiskFree) / float64(data.DiskTotal) * 100
				fmt.Fprintf(a.stdout, "  磁盘使用  : %s / %s（%.1f%%）\n",
					humanBytes(data.DiskTotal-data.DiskFree), humanBytes(data.DiskTotal), usage)
			}
			fmt.Fprintf(a.stdout, "  数据目录  : %s\n", orDefault(data.RootDir, "—"))
		}
	}

	if summaryErr != nil {
		fmt.Fprintf(a.stdout, "  提示      : 当前账号无概览权限（需管理员）\n")
	}
	return ExitOk
}

// serviceVersion 服务端版本信息。
type serviceVersion struct {
	// Name 服务名。
	Name string `json:"name"`
	// Version 版本号。
	Version string `json:"version"`
	// RegistryHost 对外仓库地址。
	RegistryHost string `json:"registryHost"`
}

// dashboardSummary 首页统计。
type dashboardSummary struct {
	// RepositoryCount 仓库数量。
	RepositoryCount int64 `json:"repositoryCount"`
	// UserCount 用户数量。
	UserCount int64 `json:"userCount"`
	// BlobCount 数据块数量。
	BlobCount int64 `json:"blobCount"`
	// LayerCount 镜像层数量。
	LayerCount int64 `json:"layerCount"`
	// TotalBytes 总占用。
	TotalBytes int64 `json:"totalBytes"`
}

// storageStats 存储统计。
type storageStats struct {
	// BlobCount 数据块数量。
	BlobCount int64 `json:"blobCount"`
	// LayerCount 镜像层数量。
	LayerCount int64 `json:"layerCount"`
	// TotalBytes 数据块总占用。
	TotalBytes int64 `json:"totalBytes"`
	// DiskTotal 磁盘总容量。
	DiskTotal int64 `json:"diskTotal"`
	// DiskFree 磁盘可用容量。
	DiskFree int64 `json:"diskFree"`
	// RootDir 数据根目录。
	RootDir string `json:"rootDir"`
}

// jsonRawOf 返回统一响应中的 data 原始 JSON。
func jsonRawOf(resp *apiResponse) any {
	if resp == nil || len(resp.Data) == 0 {
		return nil
	}
	return resp.Data
}

// buildListPath 构造带查询参数的列表路径。
func buildListPath(base string, query url.Values) string {
	if len(query) == 0 {
		return base
	}
	return base + "?" + query.Encode()
}

// trimSlash 去掉仓库名前后的斜杠，避免路径出现双斜杠。
func trimSlash(name string) string {
	return strings.Trim(strings.TrimSpace(name), "/")
}
