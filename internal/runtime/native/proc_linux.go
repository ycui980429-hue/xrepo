//go:build linux

package native

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// 信号常量（避免在跨平台文件中引用 syscall.SIGTERM）。
const signalTerm = syscall.SIGTERM

// syscallKill 向进程发送信号。
func syscallKill(pid int, signal syscall.Signal) error {
	return syscall.Kill(pid, signal)
}

// terminateProcess 强制终止进程。
//
// 注意：容器内 1 号进程位于独立 PID namespace，向宿主机 PID 发送
// SIGKILL 会由内核转发到 namespace 内的 1 号进程。
func terminateProcess(pid int) error {
	if pid <= 0 {
		return nil
	}
	// 杀整个进程组：容器 init 用 Setpgid 自成组长，其子进程
	// （如 sh 派生的 nc/nginx）与 init 同组。只杀 init 会把
	// 子进程变成孤儿——实测孤儿 nc 长期霸占端口，后续容器
	// 绑定失败。组内 SIGKILL 连子进程一起清干净。
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		// 组不存在（如 init 未 Setpgid 的场景）时退回单进程。
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
			return err
		}
		return nil
	}
	return nil
}

// processAlive 判断进程是否存活。
//
// 实现：kill(pid, 0) 只做权限与存在性检查，不发送实际信号。
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return err == syscall.EPERM // EPERM 表示进程存在但无权限
}

// unmountAll 卸载挂载点（含其下的嵌套挂载）。
func unmountAll(target string) error {
	// 先尝试递归卸载 overlay 挂载。
	if err := syscall.Unmount(target, syscall.MNT_DETACH); err != nil {
		if err == syscall.EINVAL || err == syscall.ENOENT {
			return nil // 未挂载
		}
		return err
	}
	return nil
}

// readProcStats 从 /proc/<pid> 读取资源占用。
//
// 数据来源与 Docker stats 一致：
//   - /proc/<pid>/stat    CPU 时间、内存页数
//   - /proc/<pid>/status  内存上限（VmRSS/VmSize）
//   - /proc/<pid>/io      块设备读写
//
// 说明：单个进程的 CPU 使用率需要两次采样才能算增量，
// 这里用"自进程启动以来的总 CPU 时间 / 系统运行时间"作为近似值，
// 语义上等价于 docker stats 的瞬时快照。
func readProcStats(pid int, containerDir string) (*ContainerStats, error) {
	stats := &ContainerStats{}

	// 读取 /proc/<pid>/stat。
	statPath := filepath.Join("/proc", strconv.Itoa(pid), "stat")
	content, err := os.ReadFile(statPath)
	if err != nil {
		return stats, nil // 进程可能刚退出，返回空快照
	}

	// stat 格式：pid (comm) state ppid ... 其中 comm 可能含空格与括号，
	// 因此从最后一个 ')' 之后开始解析字段。
	fields := parseStatFields(string(content))
	if len(fields) < 24 {
		return stats, nil
	}

	// 第 14、15 字段是 utime、stime（单位：时钟滴答）。
	utime, _ := strconv.ParseInt(fields[11], 10, 64)
	stime, _ := strconv.ParseInt(fields[12], 10, 64)
	// 第 22 字段是 starttime（进程启动时刻，单位：时钟滴答）。
	startTime, _ := strconv.ParseInt(fields[19], 10, 64)
	// 第 20 字段是 num_threads。
	threads, _ := strconv.ParseInt(fields[17], 10, 64)

	stats.Pids = threads

	// 时钟滴答频率通常为 100Hz。
	const clockTicks = 100.0
	totalCpuSeconds := float64(utime+stime) / clockTicks

	// 计算进程存活时长（秒）。
	if uptime, err := readSystemUptime(); err == nil && startTime > 0 {
		startSeconds := float64(startTime) / clockTicks
		lifetime := uptime - startSeconds
		if lifetime > 0.01 {
			// 单核归一化后乘以 100 得到百分比。
			stats.CpuPercent = totalCpuSeconds / lifetime * 100
			// 限制上限，避免极短生命周期时出现荒谬数值。
			if stats.CpuPercent > 1000 {
				stats.CpuPercent = 1000
			}
		}
	}

	// 读取内存信息。
	statusPath := filepath.Join("/proc", strconv.Itoa(pid), "status")
	if statusContent, err := os.ReadFile(statusPath); err == nil {
		stats.MemoryUsageBytes = parseStatusField(statusContent, "VmRSS")
	}

	// 内存上限来自 cgroup 配置。
	if limit := readCgroupMemoryLimit(containerDir); limit > 0 {
		stats.MemoryLimitBytes = limit
		if stats.MemoryLimitBytes > 0 {
			stats.MemoryPercent = float64(stats.MemoryUsageBytes) /
				float64(stats.MemoryLimitBytes) * 100
		}
	}

	// 读取块设备 I/O。
	ioPath := filepath.Join("/proc", strconv.Itoa(pid), "io")
	if ioContent, err := os.ReadFile(ioPath); err == nil {
		stats.BlockReadBytes = parseIntField(ioContent, "read_bytes")
		stats.BlockWriteBytes = parseIntField(ioContent, "write_bytes")
	}

	return stats, nil
}

// parseStatFields 解析 /proc/<pid>/stat 的字段列表。
//
// 关键点：comm 字段用括号包裹且可能包含空格，必须从最后一个 ')' 之后切分。
func parseStatFields(content string) []string {
	lastParen := strings.LastIndex(content, ")")
	if lastParen < 0 || lastParen+2 >= len(content) {
		return nil
	}
	// ')' 后紧邻一个空格，跳过后按空格切分。
	return strings.Fields(strings.TrimSpace(content[lastParen+1:]))
}

// readSystemUptime 读取系统运行时间（秒）。
func readSystemUptime() (float64, error) {
	content, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(content))
	if len(fields) == 0 {
		return 0, fmt.Errorf("uptime 格式异常")
	}
	return strconv.ParseFloat(fields[0], 64)
}

// parseStatusField 从 /proc/<pid>/status 读取指定字段（单位 kB，转换为字节）。
func parseStatusField(content []byte, key string) int64 {
	for _, line := range strings.Split(string(content), "\n") {
		if !strings.HasPrefix(line, key+":") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		value, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		return value * 1024 // kB → 字节
	}
	return 0
}

// parseIntField 从 key: value 格式的文件中读取整数。
func parseIntField(content []byte, key string) int64 {
	for _, line := range strings.Split(string(content), "\n") {
		if !strings.HasPrefix(line, key+":") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		value, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		return value
	}
	return 0
}

// readCgroupMemoryLimit 读取容器 cgroup 的内存上限。
func readCgroupMemoryLimit(containerDir string) int64 {
	// cgroup v2
	v2Path := filepath.Join(cgroupV2Root, "xrepo", sanitizeCgroupName(filepath.Base(containerDir)),
		"memory.max")
	if content, err := os.ReadFile(v2Path); err == nil {
		value := strings.TrimSpace(string(content))
		if value == "max" || value == "" {
			return 0
		}
		if limit, err := strconv.ParseInt(value, 10, 64); err == nil {
			return limit
		}
	}

	// cgroup v1
	v1Path := filepath.Join(cgroupV1Root, "memory", "xrepo",
		sanitizeCgroupName(filepath.Base(containerDir)), "memory.limit_in_bytes")
	if content, err := os.ReadFile(v1Path); err == nil {
		if limit, err := strconv.ParseInt(strings.TrimSpace(string(content)), 10, 64); err == nil {
			// v1 未设置时返回一个极大的值，过滤掉。
			if limit < 1<<62 {
				return limit
			}
		}
	}
	return 0
}
