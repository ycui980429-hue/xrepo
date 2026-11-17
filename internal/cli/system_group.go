package cli

// system_group.go `xrepo system <子命令>` 命令组（对标 docker system）。
//
// docker 里 system 是 df/prune/info/events 的命名空间形式，
// 这里提供离线仓库场景可落地的子集。

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// runSystemGroup 分发 system 子命令。
func (a *App) runSystemGroup(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stderr, `用法：xrepo system <子命令>

  df        查看磁盘占用明细    xrepo system df
  prune     清理已退出容器与无引用数据   xrepo system prune [-f]
  info      查看服务端与运行时信息      xrepo system info
  gc        回收无引用数据块            xrepo system gc [--retain-hours N]
`)
		return ExitUsage
	}

	sub := args[0]
	rest := args[1:]

	switch sub {
	case "df":
		return a.runSystemDf(rest)
	case "prune":
		return a.runSystemPrune(rest)
	case "info":
		return a.runSystemInfo(rest)
	case "gc":
		return a.runGc(rest)
	default:
		fmt.Fprintf(a.stderr, "未知子命令：system %s\n", sub)
		a.runSystemGroup(nil)
		return ExitUsage
	}
}

// runSystemInfo 汇总服务端与运行时信息（对标 docker system info）。
func (a *App) runSystemInfo(args []string) int {
	flags := a.newFlagSet("system info", "查看服务端与运行时信息")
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

	// 版本与运行时信息。
	versionResp, err := client.do(http.MethodGet, "/api/v1/version", nil, "")
	if err != nil {
		fmt.Fprintf(a.stderr, "查询服务端信息失败：%v\n", err)
		return ExitFailure
	}
	var versionInfo struct {
		Name         string `json:"name"`
		Version      string `json:"version"`
		GoVersion    string `json:"goVersion"`
		RegistryHost string `json:"registryHost"`
	}
	_ = json.Unmarshal(versionResp.Data, &versionInfo)

	// 运行时信息（容器引擎）。
	var runtimeInfo map[string]any
	if runtimeResp, runtimeErr := client.do(http.MethodGet,
		"/api/v1/runtime/info", nil, ""); runtimeErr == nil {
		_ = json.Unmarshal(runtimeResp.Data, &runtimeInfo)
	}

	// 概览统计。
	var summary struct {
		RepositoryCount int64 `json:"repositoryCount"`
		UserCount       int64 `json:"userCount"`
		BlobCount       int64 `json:"blobCount"`
		LayerCount      int64 `json:"layerCount"`
		TotalBytes      int64 `json:"totalBytes"`
	}
	if summaryResp, summaryErr := client.do(http.MethodGet,
		"/api/v1/dashboard/summary", nil, ""); summaryErr == nil {
		_ = json.Unmarshal(summaryResp.Data, &summary)
	}

	if *output == "json" {
		fmt.Fprintf(a.stdout,
			`{"name":"%s","version":"%s","goVersion":"%s","registryHost":"%s",` +
				`"repositories":%d,"users":%d,"blobs":%d,"layers":%d,"totalBytes":%d}` + "\n",
			versionInfo.Name, versionInfo.Version, versionInfo.GoVersion, versionInfo.RegistryHost,
			summary.RepositoryCount, summary.UserCount, summary.BlobCount, summary.LayerCount,
			summary.TotalBytes)
		return ExitOk
	}

	fmt.Fprintf(a.stdout, "服务端信息\n")
	fmt.Fprintf(a.stdout, "  名称         : %s\n", orDefault(versionInfo.Name, "xrepo"))
	fmt.Fprintf(a.stdout, "  版本         : %s\n", orDefault(versionInfo.Version, "—"))
	fmt.Fprintf(a.stdout, "  构建环境     : %s\n", orDefault(versionInfo.GoVersion, "—"))
	fmt.Fprintf(a.stdout, "  仓库地址     : %s\n", orDefault(versionInfo.RegistryHost, "—"))
	fmt.Fprintf(a.stdout, "  服务端       : %s\n", client.baseUrl)

	if len(runtimeInfo) > 0 {
		fmt.Fprintf(a.stdout, "\n容器运行时\n")
		if driver, ok := runtimeInfo["driver"].(string); ok {
			fmt.Fprintf(a.stdout, "  驱动         : %s\n", driver)
		}
		if version, ok := runtimeInfo["version"].(string); ok {
			fmt.Fprintf(a.stdout, "  引擎版本     : %s\n", version)
		}
		if osName, ok := runtimeInfo["os"].(string); ok {
			fmt.Fprintf(a.stdout, "  操作系统     : %s\n", osName)
		}
		if arch, ok := runtimeInfo["arch"].(string); ok {
			fmt.Fprintf(a.stdout, "  架构         : %s\n", arch)
		}
		if containers, ok := runtimeInfo["containers"].(float64); ok {
			fmt.Fprintf(a.stdout, "  容器数       : %d\n", int(containers))
		}
		if running, ok := runtimeInfo["containersRunning"].(float64); ok {
			fmt.Fprintf(a.stdout, "  运行中       : %d\n", int(running))
		}
	}

	fmt.Fprintf(a.stdout, "\n仓库统计\n")
	fmt.Fprintf(a.stdout, "  仓库数       : %d\n", summary.RepositoryCount)
	fmt.Fprintf(a.stdout, "  用户数       : %d\n", summary.UserCount)
	fmt.Fprintf(a.stdout, "  镜像层数     : %d\n", summary.LayerCount)
	fmt.Fprintf(a.stdout, "  数据块数     : %d\n", summary.BlobCount)
	fmt.Fprintf(a.stdout, "  已用空间     : %s（磁盘实际占用，压缩后）\n", humanBytes(summary.TotalBytes))
	return ExitOk
}
