package cli

import (
	"encoding/json"
	"strings"
	"fmt"
	"net/http"
	"net/url"
)

// imageEntry 跨仓库镜像条目。
type imageEntry struct {
	// Repository 仓库名。
	Repository string `json:"repository"`
	// Tag 标签名。
	Tag string `json:"tag"`
	// Digest 镜像摘要。
	Digest string `json:"digest"`
	// Platform 平台。
	Platform string `json:"platform"`
	// SizeBytes 体积。
	SizeBytes int64 `json:"sizeBytes"`
	// Architecture 架构。
	Architecture string `json:"architecture"`
	// Os 操作系统。
	Os string `json:"os"`
	// PushedBy 推送人。
	PushedBy string `json:"pushedBy"`
	// CreatedAt 时间。
	CreatedAt string `json:"createdAt"`
}

// runImages 跨仓库列出全部镜像（对标 docker images）。
func (a *App) runImages(args []string) int {
	flags := a.newFlagSet("images", "列出全部镜像（对标 docker images）")
	keyword := flags.String("keyword", "", "按仓库名过滤")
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

	resp, err := client.do(http.MethodGet,
		"/api/v1/images?keyword="+url.QueryEscape(*keyword), nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询失败：%v\n", err)
		return ExitFailure
	}
	if *output == "json" {
		return a.printJsonData(resp)
	}

	data, err := decodePage[imageEntry](resp)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	t := newTable(a.stdout, "REPOSITORY", "TAG", "PLATFORM", "SIZE", "DIGEST", "PUSHED_BY", "TIME")
	for _, item := range data.Items {
		t.addRow(
			item.Repository,
			item.Tag,
			dashIfEmpty(item.Platform),
			humanBytes(item.SizeBytes),
			shortDigest(item.Digest),
			dashIfEmpty(item.PushedBy),
			formatTimeSafe(item.CreatedAt),
		)
	}
	t.render("暂无镜像")

	fmt.Fprintf(a.stdout, "\n共 %d 个镜像\n", data.Total)
	return ExitOk
}

// runSearch 在仓库内搜索（对标 docker search）。
func (a *App) runSearch(args []string) int {
	flags := a.newFlagSet("search", "在镜像仓库中搜索")
	output := flags.String("o", "table", "输出格式：table / json")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	keyword := ""
	if flags.NArg() > 0 {
		keyword = flags.Arg(0)
	}
	if keyword == "" {
		fmt.Fprintln(a.stderr, "缺少搜索关键词，用法：xrepo search <关键词>")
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
		"/api/v1/images/search?q="+url.QueryEscape(keyword), nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "搜索失败：%v\n", err)
		return ExitFailure
	}
	if *output == "json" {
		return a.printJsonData(resp)
	}

	type searchItem struct {
		// Name 仓库名。
		Name string `json:"name"`
		// Description 描述。
		Description string `json:"description"`
		// Visibility 可见性。
		Visibility string `json:"visibility"`
		// TagsCount 标签数。
		TagsCount int `json:"tagsCount"`
		// PullCount 拉取次数。
		PullCount int64 `json:"pullCount"`
	}
	data, err := decodeOne[[]searchItem](resp)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	t := newTable(a.stdout, "NAME", "DESCRIPTION", "VISIBILITY", "TAGS", "PULLS")
	for _, item := range *data {
		t.addRow(
			item.Name,
			truncateText(item.Description, 40),
			item.Visibility,
			fmt.Sprintf("%d", item.TagsCount),
			fmt.Sprintf("%d", item.PullCount),
		)
	}
	t.render("无搜索结果")

	fmt.Fprintf(a.stdout, "\n共 %d 条结果\n", len(*data))
	return ExitOk
}

// runTag 为已有镜像添加标签（对标 docker tag）。
func (a *App) runTag(args []string) int {
	flags := a.newFlagSet("tag", "为镜像添加标签（对标 docker tag）")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	// 参数形式：xrepo tag 源镜像 目标镜像
	if flags.NArg() < 2 {
		fmt.Fprintln(a.stderr, "用法：xrepo tag <源镜像> <目标镜像>")
		fmt.Fprintln(a.stderr, "示例：xrepo tag library/nginx:1.25 library/nginx:latest")
		return ExitUsage
	}

	source := flags.Arg(0)
	target := flags.Arg(1)

	sourceRepo, sourceTag, err := parseImageRef(source)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitUsage
	}
	targetRepo, targetTag, err := parseImageRef(target)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitUsage
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	payload := map[string]string{
		"repository":    sourceRepo,
		"tag":           sourceTag,
		"newRepository": targetRepo,
		"newTag":        targetTag,
	}
	if _, err := client.doJson(http.MethodPost, "/api/v1/images/tag", payload); err != nil {
		fmt.Fprintf(a.stderr, "打标签失败：%v\n", err)
		return ExitFailure
	}

	fmt.Fprintf(a.stdout, "已添加标签：%s:%s → %s:%s\n",
		sourceRepo, sourceTag, targetRepo, targetTag)
	return ExitOk
}

// runRmi 删除镜像（对标 docker rmi）。
func (a *App) runRmi(args []string) int {
	flags := a.newFlagSet("rmi", "删除镜像（对标 docker rmi）")
	force := flags.Bool("force", false, "跳过确认")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	if flags.NArg() == 0 {
		fmt.Fprintln(a.stderr, "缺少镜像引用，用法：xrepo rmi <仓库:标签>")
		return ExitUsage
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	for _, ref := range flags.Args() {
		// docker rmi 语义：支持按镜像 ID（短摘要）删除。
		if isShortImageId(ref) && !strings.Contains(ref, "/") {
			a.deleteImageById(client, ref, *force)
			continue
		}

		repo, tag, err := parseImageRef(ref)
		if err != nil {
			fmt.Fprintf(a.stderr, "%v\n", err)
			continue
		}

		// 未显式指定标签时的整库回退：默认标签 :latest 不存在而仓库
		// 存在时，删除该仓库全部标签（与 xrepo rm 行为一致；docker 在
		// 此场景直接报不存在，这里按运维直觉处理——列表里显示的就是
		// 实际标签，用户按仓库名删除应能删掉）。
		deleteWholeRepo := tag == "latest" && !strings.Contains(ref, ":")

		if !*force {
			prompt := fmt.Sprintf("确认删除镜像 %s:%s ？[y/N]: ", repo, tag)
			if deleteWholeRepo {
				prompt = fmt.Sprintf("确认删除仓库 %s 的全部标签？[y/N]: ", repo)
			}
			confirmed, _ := confirmAction(prompt)
			if !confirmed {
				fmt.Fprintln(a.stdout, "已取消")
				continue
			}
		}

		if deleteWholeRepo {
			if deleted := a.deleteRepositoryTags(client, repo); deleted {
				continue
			}
			// 整库删除失败（无权限等）时回退到默认标签路径报错。
		}

		resp, delErr := client.do(http.MethodDelete,
			fmt.Sprintf("/api/v1/repositories/%s/tags/%s", url.PathEscape(repo), url.PathEscape(tag)),
			nil, "")
		if delErr != nil {
			fmt.Fprintf(a.stderr, "删除 %s:%s 失败：%v\n", repo, tag, delErr)
			continue
		}
		fmt.Fprintf(a.stdout, "已删除镜像 %s:%s（%s）\n", repo, tag, resp.Message)
	}
	return ExitOk
}

// deleteRepositoryTags 删除仓库下全部标签，返回是否有标签被删除。
func (a *App) deleteRepositoryTags(client *apiClient, repo string) bool {
	resp, err := client.do(http.MethodGet,
		"/api/v1/repositories/"+url.PathEscape(repo)+"/tags?pageSize=100", nil, "")
	if err != nil {
		return false
	}
	var data struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	if err := json.Unmarshal(resp.Data, &data); err != nil || len(data.Items) == 0 {
		return false
	}

	deleted := false
	for _, item := range data.Items {
		delResp, delErr := client.do(http.MethodDelete,
			fmt.Sprintf("/api/v1/repositories/%s/tags/%s",
				url.PathEscape(repo), url.PathEscape(item.Name)), nil, "")
		if delErr != nil {
			fmt.Fprintf(a.stderr, "删除 %s:%s 失败：%v\n", repo, item.Name, delErr)
			continue
		}
		fmt.Fprintf(a.stdout, "已删除镜像 %s:%s（%s）\n", repo, item.Name, delResp.Message)
		deleted = true
	}
	return deleted
}

// runSystemDf 显示磁盘占用明细（对标 docker system df）。
func (a *App) runSystemDf(args []string) int {
	flags := a.newFlagSet("system df", "显示磁盘占用明细（对标 docker system df）")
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

	// 概览统计。
	summaryResp, err := client.do(http.MethodGet, "/api/v1/dashboard/summary", nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询失败：%v\n", err)
		return ExitFailure
	}
	summary, err := decodeOne[struct {
		// RepositoryCount 仓库数。
		RepositoryCount int64 `json:"repositoryCount"`
		// UserCount 用户数。
		UserCount int64 `json:"userCount"`
		// BlobCount 数据块数。
		BlobCount int64 `json:"blobCount"`
		// LayerCount 镜像层数。
		LayerCount int64 `json:"layerCount"`
		// TotalBytes 总占用。
		TotalBytes int64 `json:"totalBytes"`
	}](summaryResp)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	// 存储明细。
	statsResp, err := client.do(http.MethodGet, "/api/v1/storage/stats", nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}
	stats, err := decodeOne[struct {
		// BlobCount 数据块数。
		BlobCount int64 `json:"blobCount"`
		// LayerCount 镜像层数。
		LayerCount int64 `json:"layerCount"`
		// TotalBytes 总占用。
		TotalBytes int64 `json:"totalBytes"`
		// DiskTotal 磁盘总容量。
		DiskTotal int64 `json:"diskTotal"`
		// DiskFree 磁盘可用。
		DiskFree int64 `json:"diskFree"`
		// RootDir 数据目录。
		RootDir string `json:"rootDir"`
	}](statsResp)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	if *output == "json" {
		fmt.Fprintf(a.stdout, `{"summary":{"repositories":%d,"layers":%d,"blobs":%d,"bytes":%d},"storage":{"rootDir":"%s","diskTotal":%d,"diskFree":%d}}`,
			summary.RepositoryCount, summary.LayerCount, summary.BlobCount, summary.TotalBytes,
			stats.RootDir, stats.DiskTotal, stats.DiskFree)
		fmt.Fprintln(a.stdout)
		return ExitOk
	}

	fmt.Fprintf(a.stdout, "镜像仓库磁盘占用\n")
	fmt.Fprintf(a.stdout, "  仓库数      : %d\n", summary.RepositoryCount)
	fmt.Fprintf(a.stdout, "  镜像层数    : %d\n", summary.LayerCount)
	fmt.Fprintf(a.stdout, "  数据块数    : %d\n", summary.BlobCount)
	fmt.Fprintf(a.stdout, "  已用空间    : %s（磁盘实际占用，压缩后）\n", humanBytes(summary.TotalBytes))
	if stats.DiskTotal > 0 {
		used := stats.DiskTotal - stats.DiskFree
		pct := float64(used) / float64(stats.DiskTotal) * 100
		fmt.Fprintf(a.stdout, "  磁盘容量    : %s / %s（%.1f%%）\n",
			humanBytes(used), humanBytes(stats.DiskTotal), pct)
	}
	fmt.Fprintf(a.stdout, "  数据目录    : %s\n", stats.RootDir)
	return ExitOk
}


// isShortImageId 判断是否为镜像 ID（12+ 位十六进制，无斜杠无冒号）。
func isShortImageId(s string) bool {
	if len(s) < 12 || strings.ContainsAny(s, "/:@") {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

// deleteImageById 按镜像摘要短 ID 删除（搜索所有仓库匹配的标签）。
func (a *App) deleteImageById(client *apiClient, shortId string, force bool) {
	resp, err := client.do(http.MethodGet, "/api/v1/images?pageSize=500", nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询镜像列表失败：%v\n", err)
		return
	}
	var data struct {
		Items []struct {
			Repository string `json:"repository"`
			Tag        string `json:"tag"`
			Digest     string `json:"digest"`
		} `json:"items"`
	}
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		fmt.Fprintf(a.stderr, "解析镜像列表失败：%v\n", err)
		return
	}

	matched := false
	for _, item := range data.Items {
		digest := strings.TrimPrefix(item.Digest, "sha256:")
		if strings.HasPrefix(digest, shortId) {
			matched = true
			if !force {
				confirmed, _ := confirmAction(fmt.Sprintf("确认删除镜像 %s:%s ？[y/N]: ",
					item.Repository, item.Tag))
				if !confirmed {
					fmt.Fprintln(a.stdout, "已取消")
					continue
				}
			}
			delResp, delErr := client.do(http.MethodDelete,
				fmt.Sprintf("/api/v1/repositories/%s/tags/%s",
					url.PathEscape(item.Repository), url.PathEscape(item.Tag)), nil, "")
			if delErr != nil {
				fmt.Fprintf(a.stderr, "删除 %s:%s 失败：%v\n", item.Repository, item.Tag, delErr)
				continue
			}
			fmt.Fprintf(a.stdout, "已删除镜像 %s:%s（%s）\n", item.Repository, item.Tag, delResp.Message)
		}
	}
	if !matched {
		fmt.Fprintf(a.stderr, "找不到 ID 为 %s 的镜像\n", shortId)
	}
}
