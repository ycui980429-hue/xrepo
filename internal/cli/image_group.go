package cli

// image_group.go `xrepo image <子命令>` 命令组（对标 docker image）。
//
// docker 里 image 是 images/rmi/tag/pull/push/prune/inspect 的命名空间
// 形式，两条路径必须都能用（零学习成本）。这里只做转发，不重复实现。

import (
	"fmt"
	"strings"
)

// runImageGroup 分发 image 子命令。
func (a *App) runImageGroup(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stderr, `用法：xrepo image <子命令> [参数]

  ls, list     列出镜像          xrepo image ls [-a] [--keyword 关键词]
  rm           删除镜像          xrepo image rm <镜像> [-f]
  prune        清理悬空镜像      xrepo image prune [-f]
  inspect      查看镜像详情      xrepo image inspect <镜像>
  tag          添加标签          xrepo image tag <源镜像> <目标镜像>
  pull         拉取镜像          xrepo image pull <镜像> [--platform 平台]
  push         推送到外部仓库    xrepo image push <本地镜像> <目标引用>
  history      查看镜像层历史    xrepo image history <镜像>
`)
		return ExitUsage
	}

	sub := args[0]
	rest := args[1:]

	switch sub {
	case "ls", "list":
		return a.runImages(rest)
	case "rm", "remove", "rmi":
		return a.runRmi(rest)
	case "prune":
		return a.runImagePrune(rest)
	case "inspect":
		return a.runImageInspect(rest)
	case "tag":
		return a.runTag(rest)
	case "pull":
		return a.runPull(rest)
	case "push":
		return a.runImagePush(rest)
	case "history":
		return a.runImageHistory(rest)
	default:
		fmt.Fprintf(a.stderr, "未知子命令：image %s\n", sub)
		a.runImageGroup(nil)
		return ExitUsage
	}
}

// runImageInspect 查看镜像详情（docker image inspect 语义）。
func (a *App) runImageInspect(args []string) int {
	flags := a.newFlagSet("image inspect", "查看镜像详情")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() == 0 {
		fmt.Fprintln(a.stderr, "用法：xrepo image inspect <仓库:标签>")
		return ExitUsage
	}

	reference := flags.Arg(0)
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

	// 标签详情接口返回摘要、平台、体积、层数等完整信息。
	resp, err := client.do("GET",
		"/api/v1/repositories/"+repository+"/tags/"+tag, nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询镜像失败：%v\n", err)
		return ExitFailure
	}
	return a.printJsonData(resp)
}

// runImagePush docker 语义：`docker push <引用>` 推送到远端仓库。
//
// xrepo 的双参数形式（本地镜像 目标引用）保留兼容：单参数时目标
// 引用即本地引用（推送到同名远端），与 docker 一致。
func (a *App) runImagePush(args []string) int {
	flags := a.newFlagSet("image push", "推送镜像到外部仓库")
	remoteUser := flags.String("remote-username", "", "上游仓库用户名")
	remotePass := flags.String("remote-password", "", "上游仓库密码或访问令牌")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() == 0 {
		fmt.Fprintln(a.stderr, "用法：xrepo image push <本地镜像> [目标引用]")
		return ExitUsage
	}

	local := flags.Arg(0)
	remote := local
	if flags.NArg() >= 2 {
		remote = flags.Arg(1)
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}
	return a.runRemotePush(local, remote, *remoteUser, *remotePass, client)
}

// runImageHistory 查看镜像层历史（docker image history 语义）。
func (a *App) runImageHistory(args []string) int {
	flags := a.newFlagSet("image history", "查看镜像层历史")
	output := flags.String("o", "table", "输出格式：table / json")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() == 0 {
		fmt.Fprintln(a.stderr, "用法：xrepo image history <仓库:标签>")
		return ExitUsage
	}

	reference := flags.Arg(0)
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

	resp, err := client.do("GET",
		"/api/v1/repositories/"+repository+"/tags/"+tag+"/layers", nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询镜像层失败：%v\n", err)
		return ExitFailure
	}
	if *output == "json" {
		return a.printJsonData(resp)
	}

	type layerItem struct {
		Digest    string `json:"digest"`
		SizeBytes int64  `json:"sizeBytes"`
		MediaType string `json:"mediaType"`
		Index     int    `json:"index"`
	}
	data, err := decodeOne[[]layerItem](resp)
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	t := newTable(a.stdout, "LAYER", "SIZE", "DIGEST", "MEDIA_TYPE")
	for i, item := range *data {
		index := item.Index
		if index == 0 {
			index = i + 1
		}
		t.addRow(
			fmt.Sprintf("%d", index),
			humanBytes(item.SizeBytes),
			shortDigest(item.Digest),
			shortMediaType(item.MediaType),
		)
	}
	t.render("无层信息")
	return ExitOk
}

// shortMediaType 精简媒体类型用于表格展示。
func shortMediaType(mediaType string) string {
	if idx := strings.LastIndex(mediaType, "."); idx >= 0 && idx < len(mediaType)-1 {
		return mediaType[idx+1:]
	}
	if mediaType == "" {
		return "—"
	}
	return mediaType
}
