package cli

import (
	"net/http"
	"fmt"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
)

// repositoryItem 仓库列表项。
type repositoryItem struct {
	// Name 仓库全名。
	Name string `json:"name"`
	// Namespace 命名空间。
	Namespace string `json:"namespace"`
	// Description 描述。
	Description string `json:"description"`
	// Visibility 可见性。
	Visibility string `json:"visibility"`
	// TagsCount 标签数量。
	TagsCount int `json:"tagsCount"`
	// SizeBytes 占用空间。
	SizeBytes int64 `json:"sizeBytes"`
	// PullCount 拉取次数。
	PullCount int64 `json:"pullCount"`
	// UpdatedAt 更新时间。
	UpdatedAt string `json:"updatedAt"`
}

// tagItem 标签列表项。
type tagItem struct {
	// Name 标签名。
	Name string `json:"name"`
	// Digest 摘要。
	Digest string `json:"digest"`
	// MediaType 媒体类型。
	MediaType string `json:"mediaType"`
	// SizeBytes 体积。
	SizeBytes int64 `json:"sizeBytes"`
	// Platform 平台。
	Platform string `json:"platform"`
	// PushedBy 推送人。
	PushedBy string `json:"pushedBy"`
	// UpdatedAt 更新时间。
	UpdatedAt string `json:"updatedAt"`
}

// pageData 分页响应。
type pageData[T any] struct {
	// Items 数据列表。
	Items []T `json:"items"`
	// Total 总条数。
	Total int64 `json:"total"`
	// Page 当前页码。
	Page int `json:"page"`
	// PageSize 每页条数。
	PageSize int `json:"pageSize"`
}

// runList 查看仓库或标签。
func (a *App) runList(args []string) int {
	flags := a.newFlagSet("ls", "查看仓库与标签")
	repository := flags.String("repo", "", "仓库名，指定后列出其标签")
	keyword := flags.String("keyword", "", "按名称或描述搜索仓库")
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

	// 支持位置参数：xrepo ls library/nginx
	targetRepo := *repository
	if targetRepo == "" && flags.NArg() > 0 {
		targetRepo = flags.Arg(0)
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	if targetRepo != "" {
		return a.listTags(client, targetRepo, *page, *pageSize, *output)
	}
	return a.listRepositories(client, *keyword, *page, *pageSize, *output)
}

// listRepositories 输出仓库列表。
func (a *App) listRepositories(client *apiClient, keyword string, page, pageSize int, output string) int {
	query := url.Values{}
	query.Set("page", fmt.Sprintf("%d", page))
	query.Set("pageSize", fmt.Sprintf("%d", pageSize))
	if keyword != "" {
		query.Set("keyword", keyword)
	}

	resp, err := client.do("GET", "/api/v1/repositories?"+query.Encode(), nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询仓库失败：%v\n", err)
		return ExitFailure
	}
	if output == "json" {
		return a.printJsonData(resp)
	}

	data := &pageData[repositoryItem]{}
	if err := decodeData(resp, data); err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}
	if len(data.Items) == 0 {
		fmt.Fprintln(a.stdout, "暂无仓库")
		return ExitOk
	}

	writer := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "仓库\t可见性\t标签数\t大小\t拉取次数\t更新时间")
	for _, item := range data.Items {
		fmt.Fprintf(writer, "%s\t%s\t%d\t%s\t%d\t%s\n",
			item.Name, item.Visibility, item.TagsCount, humanBytes(item.SizeBytes),
			item.PullCount, formatTime(item.UpdatedAt))
	}
	_ = writer.Flush()
	fmt.Fprintf(a.stdout, "\n共 %d 个仓库（第 %d 页，每页 %d）\n", data.Total, data.Page, data.PageSize)
	return ExitOk
}

// listTags 输出标签列表。
func (a *App) listTags(client *apiClient, repository string, page, pageSize int, output string) int {
	path := fmt.Sprintf("/api/v1/repositories/%s/tags?page=%d&pageSize=%d",
		url.PathEscape(repository), page, pageSize)
	resp, err := client.do("GET", path, nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询标签失败：%v\n", err)
		return ExitFailure
	}
	if output == "json" {
		return a.printJsonData(resp)
	}

	data := &pageData[tagItem]{}
	if err := decodeData(resp, data); err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}
	if len(data.Items) == 0 {
		fmt.Fprintf(a.stdout, "仓库 %s 暂无标签\n", repository)
		return ExitOk
	}

	writer := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "标签\t平台\t大小\t摘要\t推送人\t更新时间")
	for _, item := range data.Items {
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\t%s\n",
			item.Name, item.Platform, humanBytes(item.SizeBytes),
			shortDigest(item.Digest), item.PushedBy, formatTime(item.UpdatedAt))
	}
	_ = writer.Flush()
	fmt.Fprintf(a.stdout, "\n共 %d 个标签\n", data.Total)
	return ExitOk
}

// runRemove 删除仓库或标签。
func (a *App) runRemove(args []string) int {
	flags := a.newFlagSet("rm", "删除仓库或标签")
	tag := flags.String("tag", "", "标签名；不指定则删除整个仓库")
	force := flags.Bool("force", false, "跳过确认提示")
	flags.BoolVar(force, "f", false, "--force 的短参数（docker rm 语法）")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	reference := ""
	if flags.NArg() > 0 {
		reference = flags.Arg(0)
	}
	if reference == "" {
		fmt.Fprintln(a.stderr, "缺少待删除的仓库、镜像引用或容器名")
		flags.Usage()
		return ExitUsage
	}

	// docker 语义：rm 的参数若是容器名 → 删除容器（-f 跳过确认）。
	// 探测方式：GET /containers/<名字> 命中即视为容器。
	probeClient, probeErr := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if probeErr == nil {
		if probeResp, probeDoErr := probeClient.do(http.MethodGet,
			"/api/v1/containers/"+reference, nil, ""); probeDoErr == nil &&
			probeResp.Code == 0 {
			// 是容器：交给 containerAction（原始 args 含 -f 等 flag）。
			return a.containerAction("rm", args)
		}
	}

	repository, parsedTag, err := parseImageRef(reference)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitUsage
	}
	if *tag != "" {
		parsedTag = *tag
	} else if parsedTag == "latest" && !strings.Contains(reference, ":") {
		// 未显式指定标签时默认删除整个仓库。
		parsedTag = ""
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	// 危险操作二次确认，--force 可跳过（脚本场景）。
	target := repository
	path := "/api/v1/repositories/" + url.PathEscape(repository)
	if parsedTag != "" {
		target = repository + ":" + parsedTag
		path += "/tags/" + url.PathEscape(parsedTag)
	}
	if !*force {
		confirmed, err := confirmAction(fmt.Sprintf("确认删除 %s ？此操作不可恢复 [y/N]: ", target))
		if err != nil {
			fmt.Fprintf(a.stderr, "读取确认失败：%v\n", err)
			return ExitFailure
		}
		if !confirmed {
			fmt.Fprintln(a.stdout, "已取消")
			return ExitOk
		}
	}

	resp, err := client.do("DELETE", path, nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "删除失败：%v\n", err)
		return ExitFailure
	}
	fmt.Fprintln(a.stdout, resp.Message)
	return ExitOk
}

// confirmAction 读取用户确认输入。
func confirmAction(label string) (bool, error) {
	fmt.Fprint(os.Stdout, label)
	var answer string
	if _, err := fmt.Fscanln(os.Stdin, &answer); err != nil {
		// 输入为空视为否。
		return false, nil
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes", nil
}

// shortDigest 截断摘要用于表格展示。
func shortDigest(digest string) string {
	if len(digest) <= 19 {
		return digest
	}
	return digest[:19]
}

// formatTime 精简时间展示，仅保留到分钟。
func formatTime(raw string) string {
	if len(raw) < 16 {
		return raw
	}
	return strings.ReplaceAll(raw[:16], "T", " ")
}
