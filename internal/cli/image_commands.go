package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// importResult 导入结果，与 service.ImportResult 对应。
type importResult struct {
	// TotalImages 归档内镜像总数。
	TotalImages int `json:"totalImages"`
	// ImportedCount 成功导入数量。
	ImportedCount int `json:"importedCount"`
	// SkippedCount 跳过数量。
	SkippedCount int `json:"skippedCount"`
	// ImportedBlobs 新增数据块数量。
	ImportedBlobs int `json:"importedBlobs"`
	// TotalBytes 导入字节数。
	TotalBytes int64 `json:"totalBytes"`
	// Items 逐镜像明细。
	Items []struct {
		// Repository 仓库名。
		Repository string `json:"repository"`
		// Tag 标签。
		Tag string `json:"tag"`
		// Digest 摘要。
		Digest string `json:"digest"`
		// Platform 平台。
		Platform string `json:"platform"`
		// Skipped 是否跳过。
		Skipped bool `json:"skipped"`
		// Message 说明。
		Message string `json:"message"`
	} `json:"items"`
}

// runImport 导入镜像归档。
func (a *App) runImport(args []string) int {
	flags := a.newFlagSet("import", "导入 docker save / OCI layout 归档")
	filePath := flags.String("file", "", "归档文件路径（.tar / .tar.gz），必填")
	flags.StringVar(filePath, "i", *filePath, "--file 的短参数（docker load 语法）")
	flags.StringVar(filePath, "f", *filePath, "--file 的短参数")

	repository := flags.String("repo", "", "目标仓库名，如 library/nginx（覆盖归档内名称）")
	flags.StringVar(repository, "r", *repository, "--repo 的短参数")
	tag := flags.String("tag", "", "目标标签（覆盖归档内标签）")
	flags.StringVar(tag, "t", *tag, "--tag 的短参数")
	namespace := flags.String("namespace", "", "目标命名空间，如 production")
	overwrite := flags.Bool("overwrite", false, "覆盖已存在的同名标签")
	async := flags.Bool("async", false, "异步导入，立即返回任务号（适合大归档）")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	output := flags.String("o", "table", "输出格式：table / json")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}
	if *filePath == "" {
		fmt.Fprintln(a.stderr, "缺少参数 --file")
		flags.Usage()
		return ExitUsage
	}
	if _, err := os.Stat(*filePath); err != nil {
		fmt.Fprintf(a.stderr, "归档文件不可读：%v\n", err)
		return ExitFailure
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	fields := map[string]string{
		"overwrite": fmt.Sprintf("%t", *overwrite),
	}
	if *repository != "" {
		fields["targetRepository"] = *repository
	}
	if *tag != "" {
		fields["targetTag"] = *tag
	}
	if *namespace != "" {
		fields["targetNamespace"] = *namespace
	}

	// 异步导入：返回任务号后由 task 命令跟踪进度。
	if *async {
		resp, err := client.upload("/api/v1/images/import/async", *filePath, "file", fields)
		if err != nil {
			fmt.Fprintf(a.stderr, "提交导入任务失败：%v\n", err)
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
		fmt.Fprintf(a.stdout, "已提交导入任务：%s\n", task.Id)
		fmt.Fprintf(a.stdout, "查看进度：xrepo task watch %s\n", task.Id)
		return ExitOk
	}

	resp, err := client.upload("/api/v1/images/import", *filePath, "file", fields)
	if err != nil {
		fmt.Fprintf(a.stderr, "导入失败：%v\n", err)
		return ExitFailure
	}
	if *output == "json" {
		return a.printJsonData(resp)
	}

	result := &importResult{}
	if err := decodeData(resp, result); err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	fmt.Fprintf(a.stdout, "导入完成：共 %d 个镜像，成功 %d，跳过 %d，新增数据块 %d 个（%s）\n",
		result.TotalImages, result.ImportedCount, result.SkippedCount,
		result.ImportedBlobs, humanBytes(result.TotalBytes))
	for _, item := range result.Items {
		status := "成功"
		if item.Skipped {
			status = "跳过"
		}
		fmt.Fprintf(a.stdout, "  - %s:%s [%s] %s（%s）\n",
			item.Repository, item.Tag, item.Platform, status, item.Message)
	}
	return ExitOk
}

// exportResult 导出到服务端文件的结果。
type exportResult struct {
	// FilePath 服务端文件路径。
	FilePath string `json:"filePath"`
	// FileName 文件名。
	FileName string `json:"fileName"`
	// SizeBytes 体积。
	SizeBytes int64 `json:"sizeBytes"`
}

// runExport 导出镜像。
func (a *App) runExport(args []string) int {
	flags := a.newFlagSet("export", "导出镜像为归档文件")
	imageRef := flags.String("image", "", "镜像引用，如 library/nginx:1.25")
	filePath := flags.String("file", "", "输出文件路径；留空则由服务端保存在归档目录")
	flags.StringVar(filePath, "o", *filePath, "--file 的短参数（docker save 语法）")
	flags.StringVar(filePath, "f", *filePath, "--file 的短参数")

	format := flags.String("format", "docker-archive", "导出格式：docker-archive / oci-layout / xrepo-archive")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	// 兼容位置参数形式：xrepo export library/nginx:1.25 -f out.tar
	reference := *imageRef
	if reference == "" && flags.NArg() > 0 {
		reference = flags.Arg(0)
	}
	if reference == "" {
		fmt.Fprintln(a.stderr, "缺少镜像引用，例如 --image library/nginx:1.25")
		flags.Usage()
		return ExitUsage
	}

	repository, tag, err := parseImageRef(reference)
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

	// 指定本地路径时直接下载流式归档。
	if *filePath != "" {
		query := url.Values{}
		query.Set("repository", repository)
		query.Set("reference", tag)
		query.Set("format", *format)
		if err := client.download("/api/v1/images/export?"+query.Encode(), *filePath); err != nil {
			fmt.Fprintf(a.stderr, "导出失败：%v\n", err)
			return ExitFailure
		}
		info, _ := os.Stat(*filePath)
		size := int64(0)
		if info != nil {
			size = info.Size()
		}
		fmt.Fprintf(a.stdout, "导出完成：%s（%s，格式 %s）\n", *filePath, humanBytes(size), *format)
		return ExitOk
	}

	// 未指定路径时由服务端归档。
	resp, err := client.doJson("POST", "/api/v1/images/export", map[string]string{
		"repository": repository,
		"reference":  tag,
		"format":     *format,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "导出失败：%v\n", err)
		return ExitFailure
	}

	result := &exportResult{}
	if err := decodeData(resp, result); err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}
	fmt.Fprintf(a.stdout, "导出完成：%s（%s）\n", result.FilePath, humanBytes(result.SizeBytes))
	return ExitOk
}

// runPush 解析归档并推送到仓库（等价于 import，语义更贴近运维直觉）。
func (a *App) runPush(args []string) int {
	flags := a.newFlagSet("push", "推送归档镜像到仓库")
	filePath := flags.String("file", "", "归档文件路径，必填")
	flags.StringVar(filePath, "f", *filePath, "--file 的短参数")

	repository := flags.String("repo", "", "目标仓库名")
	tag := flags.String("tag", "latest", "目标标签")
	overwrite := flags.Bool("overwrite", true, "覆盖已存在的同名标签")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}
	if *filePath == "" {
		fmt.Fprintln(a.stderr, "缺少参数 --file")
		flags.Usage()
		return ExitUsage
	}

	// 复用 import 命令逻辑，push 默认覆盖且要求显式目标仓库。
	importArgs := []string{
		"--file", *filePath,
		"--overwrite=" + fmt.Sprintf("%t", *overwrite),
		"--tag", *tag,
		"--server", *server,
		"--username", *username,
		"--password", *password,
		"--config", *configPath,
	}
	if *repository != "" {
		importArgs = append(importArgs, "--repo", *repository)
	}
	return a.runImport(importArgs)
}

// runPull 镜像拉取，双语义（对标 docker pull 的使用直觉）：
//
//   - 不带 -f：从外部镜像仓库（Docker Hub 或任意 OCI 仓库）拉取
//     镜像并入库到 xrepo 仓库，如 `xrepo pull nginx:1.25`；
//   - 带 -f：从 xrepo 仓库导出镜像到本地归档文件（原行为），
//     如 `xrepo pull library/nginx:1.25 -f out.tar`。
func (a *App) runPull(args []string) int {
	flags := a.newFlagSet("pull", "拉取镜像：无 -f 时从 Docker Hub 等外部仓库入库；有 -f 时从 xrepo 导出归档")
	imageRef := flags.String("image", "", "镜像引用，如 nginx:1.25 或 library/nginx:1.25")
	filePath := flags.String("file", "", "输出文件路径（提供时表示从 xrepo 导出）")
	flags.StringVar(filePath, "f", *filePath, "--file 的短参数")

	format := flags.String("format", "docker-archive", "导出格式（配合 -f）")
	platform := flags.String("platform", "", "远程拉取的目标平台，如 linux/arm64（默认跟随服务端架构）")
	remoteUser := flags.String("remote-username", "", "上游仓库用户名（私有镜像用）")
	remotePass := flags.String("remote-password", "", "上游仓库密码或访问令牌")
	mirror := flags.String("mirror", os.Getenv("XREPO_REGISTRY_MIRROR"), "Docker Hub 镜像源（默认读环境变量 XREPO_REGISTRY_MIRROR）")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	reference := *imageRef
	if reference == "" && flags.NArg() > 0 {
		reference = flags.Arg(0)
	}
	if reference == "" {
		fmt.Fprintln(a.stderr, "缺少镜像引用，例如 nginx:1.25")
		flags.Usage()
		return ExitUsage
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	// 带 -f：从 xrepo 仓库导出到本地文件（原有行为）。
	if *filePath != "" {
		repository, tag, err := parseImageRef(reference)
		if err != nil {
			fmt.Fprintf(a.stderr, "%v\n", err)
			return ExitUsage
		}
		query := url.Values{}
		query.Set("repository", repository)
		query.Set("reference", tag)
		query.Set("format", *format)
		if err := client.download("/api/v1/images/export?"+query.Encode(), *filePath); err != nil {
			fmt.Fprintf(a.stderr, "拉取失败：%v\n", err)
			return ExitFailure
		}
		info, _ := os.Stat(*filePath)
		size := int64(0)
		if info != nil {
			size = info.Size()
		}
		fmt.Fprintf(a.stdout, "拉取完成：%s:%s → %s（%s）\n", repository, tag, *filePath, humanBytes(size))
		return ExitOk
	}

	// 双位置参数：远程推送（xrepo push 本仓库镜像 外部目标）。
	if flags.NArg() >= 2 {
		return a.runRemotePush(flags.Arg(0), flags.Arg(1), *remoteUser, *remotePass, client)
	}

	// 不带 -f：服务端远程拉取（SSE 流式返回进度，CLI 实时渲染）。
	payload := map[string]string{
		"image":    reference,
		"platform": *platform,
		"mirror":   *mirror,
	}
	if *remoteUser != "" {
		payload["username"] = *remoteUser
		payload["password"] = *remotePass
	}

	httpClient := &http.Client{Timeout: 0}
	body, _ := json.Marshal(payload)
	req, _ := http.NewRequest(http.MethodPost,
		client.baseUrl+"/api/v1/images/remote-pull", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+client.token)

	httpResp, httpErr := httpClient.Do(req)
	if httpErr != nil {
		fmt.Fprintf(a.stderr, "连接服务端失败：%v\n", httpErr)
		return ExitFailure
	}
	defer func() { _ = httpResp.Body.Close() }()

	// 读取 SSE 流（每行一个 JSON 进度事件），最后一行为最终结果。
	decoder := json.NewDecoder(httpResp.Body)
	var finalResult map[string]any
	for {
		var event struct {
			Type    string         `json:"type"`
			Layer   string         `json:"layer"`
			Status  string         `json:"status"`
			Message string         `json:"message"`
			Result  map[string]any `json:"result"`
		}
		if err := decoder.Decode(&event); err != nil {
			break
		}
		switch event.Type {
		case "progress":
			fmt.Fprintf(a.stdout, "%s\n", event.Message)
		case "result":
			finalResult = event.Result
		case "error":
			fmt.Fprintf(a.stderr, "拉取失败：%s\n", event.Message)
			return ExitFailure
		}
	}

	if finalResult != nil {
		repo, _ := finalResult["repository"].(string)
		tag, _ := finalResult["tag"].(string)
		digest, _ := finalResult["digest"].(string)
		platform, _ := finalResult["platform"].(string)
		pulled, _ := finalResult["layersPulled"].(float64)
		skipped, _ := finalResult["layersSkipped"].(float64)
		source, _ := finalResult["source"].(string)
		fmt.Fprintf(a.stdout, "已入库：%s:%s（来源 %s，平台 %s，新下载 %d 块 / 跳过 %d 块）\n",
			repo, tag, source, platform, int(pulled), int(skipped))
		fmt.Fprintf(a.stdout, "摘要：%s\n", digest)
	}
	return ExitOk
}

// humanBytes 将以字节为单位的体积格式化为易读字符串。
func humanBytes(size int64) string {
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	value := float64(size)
	for _, name := range units {
		value /= unit
		if value < unit {
			return fmt.Sprintf("%.2f %s", value, name)
		}
	}
	return fmt.Sprintf("%.2f EB", value/unit)
}

// ensure strings referenced（后续命令扩展使用）。
var _ = strings.TrimSpace

// runRemotePush 把本仓库镜像推送到外部 Registry（方案 §6.1 Registry v2 推送）。
func (a *App) runRemotePush(localImage, remoteRef, remoteUser, remotePass string, client *apiClient) int {
	payload := map[string]string{"image": localImage, "remote": remoteRef}
	if remoteUser != "" {
		payload["username"] = remoteUser
		payload["password"] = remotePass
	}
	fmt.Fprintf(a.stdout, "正在推送 %s → %s（层数较多时需要数分钟）...\n", localImage, remoteRef)
	resp, err := client.doJson(http.MethodPost, "/api/v1/images/remote-push", payload)
	if err != nil {
		fmt.Fprintf(a.stderr, "远程推送失败：%v\n", err)
		return ExitFailure
	}
	var data struct {
		Repository    string `json:"repository"`
		Tag           string `json:"tag"`
		Digest        string `json:"digest"`
		LayersPushed  int    `json:"layersPushed"`
		LayersSkipped int    `json:"layersSkipped"`
		Destination   string `json:"destination"`
	}
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		fmt.Fprintf(a.stderr, "解析结果失败：%v\n", err)
		return ExitFailure
	}
	fmt.Fprintf(a.stdout, "已推送：%s:%s → %s（%s，上传 %d 块 / 上游已有 %d 块）\n",
		data.Repository, data.Tag, data.Destination, data.Digest, data.LayersPushed, data.LayersSkipped)
	return ExitOk
}
