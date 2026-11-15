// Package cli 实现 xrepo 命令行客户端与服务端入口。
//
// 命令设计原则：
//   - 不复用 docker 命令名，避免与容器引擎语义混淆；
//   - 服务端运维（serve / gc / user）与镜像搬运（import / export / push / pull）分离；
//   - 所有命令输出人类可读中文，同时提供 -o json 机器可读格式。
package cli

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/xrepo/xrepo/internal/version"
)

// 全局退出码，便于脚本判断。
const (
	// ExitOk 成功。
	ExitOk = 0
	// ExitUsage 用法错误。
	ExitUsage = 2
	// ExitFailure 执行失败。
	ExitFailure = 1
)

// App 命令行应用。
type App struct {
	// stdout 标准输出。
	stdout *os.File
	// stderr 标准错误。
	stderr *os.File
}

// New 创建命令行应用。
func New() *App {
	return &App{stdout: os.Stdout, stderr: os.Stderr}
}

// usage 打印顶层帮助。
func (a *App) usage() {
	fmt.Fprintf(a.stdout, `xrepo - 信创离线容器镜像仓库

用法:
  xrepo <命令> [参数]

服务端:
  serve                    启动镜像仓库服务
  token                    签发访问令牌（运维与脚本使用）

镜像搬运:
  import                   导入 docker save / OCI layout 归档
  export                   导出镜像为归档文件
  push                     推送本地归档到远端仓库
  pull                     从远端仓库拉取镜像
  ls                       查看仓库与标签
  inspect                  查看单个仓库详情与常用命令
  rm                       删除仓库或标签
  task                     导入任务管理（list / get / watch）
  archive                  查看服务端归档文件

容器部署:
  container run            部署并启动容器（支持 CPU/内存/磁盘/端口限制）
  container ls             查看容器列表
  container logs           查看容器日志（-f 持续跟踪）
  container stats          查看容器 CPU/内存/网络/磁盘占用
  container start|stop|restart|pause|unpause|rm   生命周期操作

仓库管理:
  repo                     仓库管理（create / update / inspect）

运维与审计:
  images                   跨仓库列出全部镜像（对标 docker images）
  search                   在仓库中搜索镜像（对标 docker search）
  tag                      为镜像添加标签（对标 docker tag）
  rmi                      删除镜像（对标 docker rmi）
  system df                磁盘占用明细（对标 docker system df）
  exec                     在容器内执行命令（对标 docker exec）
  status                   服务端状态概览（健康、版本、容量）
  doctor                   环境自检（运行时、存储驱动、磁盘配额能力）
  gc                       执行垃圾回收（默认预演）
  audit                    查看操作审计日志
  user                     用户管理（create / list / passwd / enable / disable / delete）

账号:
  login                    保存仓库地址与凭证
  logout                   清除已保存凭证
  config                   查看当前客户端配置
  whoami                   查看当前登录身份
  passwd                   修改当前账号密码

快捷命令（对标 Docker）:
  ps                       查看容器列表（= container ls）
  run                      部署容器（= container run）
  stop / start / restart   容器生命周期
  logs                     查看容器日志
  stats                    容器资源占用
  images                   查看镜像列表

其他:
  version                  查看版本
  help                     查看帮助

示例:
  # 启动服务（首次启动会自动创建管理员）
  xrepo serve --config /etc/xrepo/config.yaml

  # 导入 docker save 产物
  xrepo import -f nginx.tar --repo library/nginx --tag 1.25 --server http://127.0.0.1:9090

  # 导出为 docker load 兼容格式
  xrepo export library/nginx:1.25 -f nginx.tar --format docker-archive

  # 直接推送镜像（不落本地归档）
  xrepo push -f nginx.tar --repo library/nginx --tag 1.25

  # 拉取镜像到本地 tar
  xrepo pull library/nginx:1.25 -f nginx.tar

  # 查看服务端状态与容量
  xrepo status

  # 跟踪异步导入任务
  xrepo task list --watch

  # 查看某个镜像的审计记录
  xrepo audit --keyword nginx --action image.push

  # 部署容器并限制资源
  xrepo container run library/nginx:1.25 --name web-01 \
    --port 8080:80 --cpu 2 --memory 1024 --disk 2048

  # 跟踪日志与查看资源占用
  xrepo container logs web-01 -f
  xrepo container stats web-01
`)
}

// Run 解析参数并执行命令，返回退出码。
func (a *App) Run(args []string) int {
	if len(args) == 0 {
		a.usage()
		return ExitUsage
	}

	command := args[0]
	rest := args[1:]

	switch command {
	case "serve":
		return a.runServe(rest)
	case "load":
		return a.runImport(rest)
	case "save":
		return a.runExport(rest)
	case "import":
		return a.runImport(rest)
	case "export":
		return a.runExport(rest)
	case "push":
		return a.runPush(rest)
	case "pull":
		return a.runPull(rest)
	case "ls", "list":
		return a.runList(rest)
	case "container", "ctr":
		return a.runContainer(rest)
	case "ps":
		return a.runContainer(append([]string{"ls"}, rest...))
		return a.runContainer(append([]string{"ls"}, rest...))
	case "stop":
		return a.runContainer(append([]string{"stop"}, rest...))
	case "start":
		return a.runContainer(append([]string{"start"}, rest...))
	case "restart":
		return a.runContainer(append([]string{"restart"}, rest...))
	case "pause":
		return a.runContainer(append([]string{"pause"}, rest...))
	case "unpause":
		return a.runContainer(append([]string{"unpause"}, rest...))
	case "logs":
		return a.runContainer(append([]string{"logs"}, rest...))
	case "stats":
		return a.runContainer(append([]string{"stats"}, rest...))
	case "doctor":
		return a.runDoctor(rest)
	case "repo":
		return a.runRepo(rest)
	case "compose":
		return a.runCompose(rest)
	case "kill":
		return a.runKill(rest)
	case "exec":
		return a.runExec(rest)
	case "top":
		return a.runTop(rest)
	case "rename":
		return a.runRename(rest)
	case "wait":
		return a.runWait(rest)
	case "port":
		return a.runPort(rest)
	case "build":
		return a.runBuild(rest)
	case "prune":
		return a.runSystemPrune(rest)
		return a.runBuild(rest)
	case "images":
		return a.runImages(rest)
	case "run":
		return a.runContainer(append([]string{"run"}, rest...))
	case "search":
		return a.runSearch(rest)
	case "tag":
		return a.runTag(rest)
	case "rmi":
		return a.runRmi(rest)
	case "system":
		if len(rest) > 0 && rest[0] == "df" {
			return a.runSystemDf(rest[1:])
		}
		fmt.Fprintln(a.stderr, "用法: xrepo system df")
		return ExitUsage
	case "inspect":
		return a.runInspectCommand(rest)
	case "status":
		return a.runStatus(rest)
	case "audit":
		return a.runAudit(rest)
	case "task", "tasks":
		return a.runTask(rest)
	case "archive", "archives":
		return a.runArchive(rest)
	case "whoami", "profile":
		return a.runWhoami(rest)
	case "passwd", "password":
		return a.runPasswd(rest)
	case "rm", "remove":
		return a.runRemove(rest)
	case "gc":
		return a.runGc(rest)
	case "user":
		return a.runUser(rest)
	case "token":
		return a.runToken(rest)
	case "login":
		return a.runLogin(rest)
	case "logout":
		return a.runLogout(rest)
	case "config":
		return a.runConfig(rest)
	case "version", "-v", "--version":
		return a.runVersionDockerStyle(rest)
		fmt.Fprintln(a.stdout, version.Info())
		return ExitOk
	case "help", "-h", "--help":
		a.usage()
		return ExitOk
	default:
		fmt.Fprintf(a.stderr, "未知命令: %s\n\n", command)
		a.usage()
		return ExitUsage
	}
}

// newFlagSet 创建命令级 flag 集合，统一错误输出与用法提示。
func (a *App) newFlagSet(name, usage string) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(a.stderr)
	flags.Usage = func() {
		fmt.Fprintf(a.stderr, "%s\n\n参数:\n", usage)
		flags.PrintDefaults()
	}
	return flags
}

// parseFlags 解析参数并在出错时返回退出码。
//
// Go 标准库 flag 在遇到第一个非选项参数后即停止解析，而运维习惯写成
// `xrepo export library/nginx:v1 -f out.tar`（位置参数在前）。
// 因此这里先把选项参数前置，再交给 flag 解析，两种写法都可用。
func (a *App) parseFlags(flags *flag.FlagSet, args []string) (int, bool) {
	if err := flags.Parse(reorderArgs(flags, args)); err != nil {
		return ExitUsage, false
	}
	return ExitOk, true
}

// reorderArgs 把 `-flag value` / `--flag=value` 形式的选项前置，位置参数后置。
//
// 判定依据：flag 集合中已注册的选项名（含单字母短参数）。
// 值形参（bool 之外）会连同其值一起移动，避免把值误判为位置参数。
func reorderArgs(flags *flag.FlagSet, args []string) []string {
	known := map[string]bool{}
	boolFlags := map[string]bool{}
	flags.VisitAll(func(f *flag.Flag) {
		known[f.Name] = true
		if getter, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && getter.IsBoolFlag() {
			boolFlags[f.Name] = true
		}
	})

	options := make([]string, 0, len(args))
	positional := make([]string, 0, len(args))

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			positional = append(positional, arg)
			continue
		}

		name := strings.TrimLeft(arg, "-")
		if idx := strings.Index(name, "="); idx >= 0 {
			// --flag=value 形式自身已含值。
			options = append(options, arg)
			continue
		}
		if !known[name] {
			// 未知选项保持原位交给 flag 报错。
			options = append(options, arg)
			continue
		}

		options = append(options, arg)
		if boolFlags[name] {
			continue
		}
		// 值形参：紧跟的下一项即为值。
		if i+1 < len(args) {
			options = append(options, args[i+1])
			i++
		}
	}

	return append(options, positional...)
}

// normalizeServer 规范化服务端地址，补齐协议头并去掉尾部斜杠。
func normalizeServer(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "http://127.0.0.1:9090"
	}
	if !strings.HasPrefix(trimmed, "http://") && !strings.HasPrefix(trimmed, "https://") {
		trimmed = "http://" + trimmed
	}
	return strings.TrimSuffix(trimmed, "/")
}

// parseImageRef 解析镜像引用为仓库与标签。
// 支持 repo:tag、repo@digest 与纯 repo（默认 latest）。
func parseImageRef(ref string) (repository, reference string, err error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return "", "", fmt.Errorf("镜像引用不能为空")
	}

	// 摘要引用。
	if idx := strings.LastIndex(trimmed, "@"); idx > 0 {
		return trimmed[:idx], trimmed[idx+1:], nil
	}

	lastSlash := strings.LastIndex(trimmed, "/")
	lastColon := strings.LastIndex(trimmed, ":")
	if lastColon > lastSlash && lastColon >= 0 {
		return trimmed[:lastColon], trimmed[lastColon+1:], nil
	}
	return trimmed, "latest", nil
}
