package cli

import (
	"fmt"
	"net/http"
	"strings"
)

// runDoctor 环境自检。
//
// 用途：信创现场部署时快速确认「镜像仓库能用、容器能跑」所需的前置条件，
// 把诊断结论与修复建议一次说清，避免逐项手工排查。
func (a *App) runDoctor(args []string) int {
	flags := a.newFlagSet("doctor", "环境自检")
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

	problems := 0
	pass := func(label, detail string) {
		fmt.Fprintf(a.stdout, "  [通过] %-16s %s\n", label, detail)
	}
	warn := func(label, detail string) {
		fmt.Fprintf(a.stdout, "  [警告] %-16s %s\n", label, detail)
	}
	fail := func(label, detail string) {
		problems++
		fmt.Fprintf(a.stdout, "  [失败] %-16s %s\n", label, detail)
	}

	fmt.Fprintf(a.stdout, "xrepo 环境自检（%s）\n\n", client.baseUrl)
	fmt.Fprintf(a.stdout, "服务端：\n")

	// 1. 服务可达性。
	if _, err := client.do(http.MethodGet, "/api/v1/healthz", nil, ""); err != nil {
		fail("服务连通性", err.Error())
		fmt.Fprintf(a.stdout, "\n服务端不可用，后续检查已跳过。\n")
		fmt.Fprintf(a.stdout, "排查建议：确认服务已启动（systemctl status xrepo），或检查 --server 地址。\n")
		return ExitFailure
	}
	pass("服务连通性", "健康检查通过")

	// 2. 版本。
	if resp, err := client.do(http.MethodGet, "/api/v1/version", nil, ""); err == nil {
		if info, err := decodeOne[serviceVersion](resp); err == nil {
			pass("服务版本", info.Version+"，仓库地址 "+orDefault(info.RegistryHost, "未配置"))
		}
	}

	// 3. 登录态。
	if resp, err := client.do(http.MethodGet, "/api/v1/auth/profile", nil, ""); err != nil {
		fail("登录身份", err.Error())
	} else if profile, err := decodeOne[userProfile](resp); err == nil {
		pass("登录身份", profile.Username+"（"+roleNameLabel(profile.Role)+"）")
	}

	// 4. 存储。
	if resp, err := client.do(http.MethodGet, "/api/v1/storage/stats", nil, ""); err != nil {
		warn("存储统计", "无权限查看（需管理员）")
	} else if stats, err := decodeOne[storageStats](resp); err == nil {
		if stats.DiskTotal > 0 {
			usedPercent := float64(stats.DiskTotal-stats.DiskFree) / float64(stats.DiskTotal) * 100
			detail := fmt.Sprintf("%s 可用 / %s 总量（已用 %.1f%%）",
				humanBytes(stats.DiskFree), humanBytes(stats.DiskTotal), usedPercent)
			// 可用空间低于 10% 时提示。
			if usedPercent > 90 {
				warn("磁盘空间", detail+"；剩余不足 10%，建议清理无用镜像或扩容")
			} else {
				pass("磁盘空间", detail)
			}
		} else {
			pass("存储目录", orDefault(stats.RootDir, "—"))
		}
	}

	// 5. 容器运行时。
	fmt.Fprintf(a.stdout, "\n容器运行时：\n")
	runtimeResp, err := client.do(http.MethodGet, "/api/v1/runtime/info", nil, "")
	if err != nil {
		fail("运行时探测", err.Error())
	} else {
		payload, decodeErr := decodeOne[runtimeInfoPayload](runtimeResp)
		if decodeErr != nil {
			fail("运行时探测", decodeErr.Error())
		} else if !payload.Enabled {
			warn("运行时状态", "未启用（runtime.driver=none），容器功能不可用")
			fmt.Fprintf(a.stdout, "           如需部署容器，请在服务端配置 runtime.driver=docker 并重启\n")
		} else {
			info := payload.Info
			// 驱动名按实际类型展示，避免把自研引擎误标为 Docker。
			driverLabel := driverDisplayName(info.Driver)
			versionText := orDefault(info.Version, "未知版本")
			if info.ApiVersion != "" {
				versionText += "（API " + info.ApiVersion + "）"
			}
			pass("运行时连接", driverLabel+" "+versionText)
			hostText := strings.TrimSpace(info.Os + " " + info.Architecture)
			if info.Ncpu > 0 {
				hostText += "，CPU " + itoaSafe(info.Ncpu) + " 核"
			}
			pass("宿主环境", hostText)

			// cgroup 影响资源限制的生效方式。
			if info.CgroupVersion != "" {
				pass("cgroup", "v"+info.CgroupVersion+"（"+orDefault(info.CgroupDriver, "未知驱动")+"）")
			} else {
				warn("cgroup", "未获取到信息，资源限制可能不生效")
			}

			// 存储驱动与磁盘配额能力。
			driverDetail := orDefault(info.StorageDriver, "未知")
			if info.StorageBackingFs != "" {
				driverDetail += "（后端 " + info.StorageBackingFs + "）"
			}
			if info.DiskLimitSupported {
				pass("存储驱动", driverDetail+"，支持容器磁盘限制")
			} else {
				warn("磁盘限制", driverDetail+"；"+orDefault(info.DiskLimitHint, "不支持配额"))
			}
		}
	}

	fmt.Fprintf(a.stdout, "\n结论：")
	if problems == 0 {
		fmt.Fprintf(a.stdout, "环境检查通过，可以正常使用。\n")
		return ExitOk
	}
	fmt.Fprintf(a.stdout, "发现 %d 项问题，请按上方提示处理。\n", problems)
	return ExitFailure
}

// driverDisplayName 把驱动标识转为展示名。
func driverDisplayName(driver string) string {
	switch driver {
	case "docker":
		return "Docker/Podman"
	case "native":
		return "自研引擎"
	default:
		return orDefault(driver, "未知")
	}
}

// runtimeInfoPayload 运行时信息响应。
type runtimeInfoPayload struct {
	// Enabled 是否启用容器能力。
	Enabled bool `json:"enabled"`
	// Info 运行时详情。
	Info struct {
		// Driver 驱动。
		Driver string `json:"driver"`
		// Version 版本。
		Version string `json:"version"`
		// ApiVersion API 版本。
		ApiVersion string `json:"apiVersion"`
		// Os 系统。
		Os string `json:"os"`
		// Architecture 架构。
		Architecture string `json:"architecture"`
		// CgroupVersion cgroup 版本。
		CgroupVersion string `json:"cgroupVersion"`
		// CgroupDriver cgroup 驱动。
		CgroupDriver string `json:"cgroupDriver"`
		// StorageDriver 存储驱动。
		StorageDriver string `json:"storageDriver"`
		// StorageBackingFs 后端文件系统。
		StorageBackingFs string `json:"storageBackingFs"`
		// DiskLimitSupported 是否支持磁盘限制。
		DiskLimitSupported bool `json:"diskLimitSupported"`
		// DiskLimitHint 不支持的原因。
		DiskLimitHint string `json:"diskLimitHint"`
		// Ncpu CPU 核数。
		Ncpu int `json:"ncpu"`
		// TotalMemoryBytes 总内存。
		TotalMemoryBytes int64 `json:"totalMemoryBytes"`
		// ContainerCount 容器总数。
		ContainerCount int `json:"containerCount"`
		// RunningCount 运行中数量。
		RunningCount int `json:"runningCount"`
	} `json:"info"`
}

// itoaSafe 整型转字符串。
func itoaSafe(value int) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	digits := make([]byte, 0, 8)
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	if negative {
		return "-" + string(digits)
	}
	return string(digits)
}
