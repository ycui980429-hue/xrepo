package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// runBuild 构建镜像（对标 docker build，方案 §6.3 Dockerfile 子集）。
//
// 用法：xrepo build -t myapp:1.0 [上下文目录]
// 上下文默认为当前目录，Dockerfile 默认取上下文中的 Dockerfile。
func (a *App) runBuild(args []string) int {
	flags := a.newFlagSet("build", "按 Dockerfile 构建镜像（对标 docker build）")
	tag := flags.String("t", "", "目标镜像标签，如 myapp:1.0")
	flags.StringVar(tag, "tag", *tag, "--tag 的长参数")
	dockerfile := flags.String("f", "", "Dockerfile 路径（默认 <上下文>/Dockerfile）")
	server := flags.String("server", "", "服务端地址")
	username := flags.String("username", "", "用户名")
	password := flags.String("password", "", "密码")
	configPath := flags.String("config", "", "客户端配置文件路径")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}
	if *tag == "" {
		fmt.Fprintln(a.stderr, "用法：xrepo build -t <仓库:标签> [上下文目录]")
		return ExitUsage
	}

	contextDir := "."
	if flags.NArg() > 0 {
		contextDir = flags.Arg(0)
	}
	absContext, err := filepath.Abs(contextDir)
	if err != nil {
		fmt.Fprintf(a.stderr, "上下文路径不合法：%v\n", err)
		return ExitFailure
	}
	if info, statErr := os.Stat(absContext); statErr != nil || !info.IsDir() {
		fmt.Fprintf(a.stderr, "上下文目录不存在：%s\n", absContext)
		return ExitFailure
	}

	// Dockerfile：显式 -f 时读取内容内联传输（服务端不需要该路径）。
	payload := map[string]string{"tag": *tag, "contextDir": absContext}
	if *dockerfile != "" {
		content, readErr := os.ReadFile(*dockerfile)
		if readErr != nil {
			fmt.Fprintf(a.stderr, "读取 Dockerfile 失败：%v\n", readErr)
			return ExitFailure
		}
		payload["dockerfile"] = string(content)
	}

	client, err := a.clientFor(globalOptions{
		Server: *server, Username: *username, Password: *password, ConfigPath: *configPath,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "%v\n", err)
		return ExitFailure
	}

	fmt.Fprintf(a.stdout, "正在构建 %s（上下文 %s）...\n", *tag, absContext)
	resp, err := client.doJson(http.MethodPost, "/api/v1/images/build", payload)
	if err != nil {
		fmt.Fprintf(a.stderr, "构建失败：%v\n", err)
		return ExitFailure
	}

	var data struct {
		Repository string `json:"repository"`
		Tag        string `json:"tag"`
		ImageId    string `json:"imageId"`
	}
	_ = json.Unmarshal(resp.Data, &data)
	shortId := data.ImageId
	if len(shortId) > 19 {
		shortId = shortId[:19]
	}
	fmt.Fprintf(a.stdout, "构建成功：%s:%s（镜像 ID %s）\n", data.Repository, data.Tag, shortId)
	return ExitOk
}

// 确保 strings 在包内被使用（与其他命令文件一致）。
var _ = strings.TrimSpace
