//go:build linux

package native

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// cgroup 根路径候选。cgroup v2 与 v1 的挂载点不同，需自动探测。
var (
	// cgroupV2Root cgroup v2 统一层级挂载点。
	cgroupV2Root = "/sys/fs/cgroup"
	// cgroupV1Root cgroup v1 各控制器挂载点父目录。
	cgroupV1Root = "/sys/fs/cgroup"
)

// applyCgroupLimits 为容器进程施加资源限制，对标 docker run 的
// --cpus / --memory / --pids-limit。
//
// 实现要点：
//   - cgroup v2（主流新内核）用统一层级，全部限额写在同一个 cgroup 目录；
//   - cgroup v1（老内核，如 CentOS 7）各控制器独立挂载，需分别写入；
//   - 两者都失败时不终止容器，只返回错误让上层提示「限制未生效」，
//     因为在容器内嵌套运行（无 cgroup 写权限）是常见场景。
//
// 返回值是创建的 cgroup 路径，供容器退出时清理。
func applyCgroupLimits(pid int, name string, limits ResourceLimits) (string, error) {
	if limits.IsZero() {
		return "", nil
	}

	// 优先尝试 cgroup v2。
	if isCgroupV2() {
		return applyCgroupV2(pid, name, limits)
	}
	return applyCgroupV1(pid, name, limits)
}

// isCgroupV2 判断系统是否使用 cgroup v2。
//
// 依据：v2 的根目录下存在 cgroup.controllers 文件。
func isCgroupV2() bool {
	_, err := os.Stat(filepath.Join(cgroupV2Root, "cgroup.controllers"))
	return err == nil
}

// applyCgroupV2 在 cgroup v2 统一层级下设置限额。
func applyCgroupV2(pid int, name string, limits ResourceLimits) (string, error) {
	// 创建容器专属 cgroup，避免与系统其他进程混在一起。
	groupPath := filepath.Join(cgroupV2Root, "xrepo", sanitizeCgroupName(name))
	if err := os.MkdirAll(groupPath, 0o755); err != nil {
		return "", fmt.Errorf("创建 cgroup 目录失败: %w", err)
	}

	// CPU 限额：v2 用 cpu.max 表示"配额/周期"，如 "200000 100000" 表示 2 核。
	if limits.CpuLimit > 0 {
		quota := int64(limits.CpuLimit * 100000)
		if err := writeCgroupFile(groupPath, "cpu.max",
			fmt.Sprintf("%d 100000", quota)); err != nil {
			return groupPath, fmt.Errorf("设置 CPU 限额失败: %w", err)
		}
	}

	// CPU 权重（对应 docker 的 --cpu-shares）。
	if limits.CpuShares > 0 {
		// v2 的权重范围 1-10000，v1 是 2-262144，这里按比例换算。
		weight := limits.CpuShares / 10
		if weight < 1 {
			weight = 1
		}
		if weight > 10000 {
			weight = 10000
		}
		_ = writeCgroupFile(groupPath, "cpu.weight", strconv.FormatInt(weight, 10))
	}

	// 内存硬上限。
	if limits.MemoryLimitMb > 0 {
		bytes := limits.MemoryLimitMb * 1024 * 1024
		if err := writeCgroupFile(groupPath, "memory.max",
			strconv.FormatInt(bytes, 10)); err != nil {
			return groupPath, fmt.Errorf("设置内存限额失败: %w", err)
		}
		// 禁用 swap：设为 0 表示不再额外允许 swap，与 docker 默认行为一致。
		_ = writeCgroupFile(groupPath, "memory.swap.max", "0")
	}

	// 内存软限制。
	if limits.MemoryReservationMb > 0 {
		bytes := limits.MemoryReservationMb * 1024 * 1024
		_ = writeCgroupFile(groupPath, "memory.low", strconv.FormatInt(bytes, 10))
	}

	// 进程数上限（防 fork 炸弹）。
	if limits.PidsLimit > 0 {
		if err := writeCgroupFile(groupPath, "pids.max",
			strconv.FormatInt(limits.PidsLimit, 10)); err != nil {
			return groupPath, fmt.Errorf("设置进程数限额失败: %w", err)
		}
	}

	// 把容器进程加入该 cgroup。
	if err := writeCgroupFile(filepath.Join(cgroupV2Root, "xrepo"),
		"cgroup.procs", ""); err != nil {
		// 父分组不存在时忽略：MkdirAll 已创建子组。
		_ = err
	}

	procsPath := filepath.Join(groupPath, "cgroup.procs")
	if err := os.WriteFile(procsPath, []byte(strconv.Itoa(pid)), 0o644); err != nil {
		return groupPath, fmt.Errorf("将进程加入 cgroup 失败: %w", err)
	}
	return groupPath, nil
}

// applyCgroupV1 在 cgroup v1 各控制器下设置限额（老内核兼容）。
func applyCgroupV1(pid int, name string, limits ResourceLimits) (string, error) {
	safeName := sanitizeCgroupName(name)
	var firstPath string

	// CPU 限额。
	if limits.CpuLimit > 0 {
		dir := filepath.Join(cgroupV1Root, "cpu", "xrepo", safeName)
		if err := os.MkdirAll(dir, 0o755); err == nil {
			quota := int64(limits.CpuLimit * 100000)
			_ = writeCgroupFile(dir, "cpu.cfs_quota_us", strconv.FormatInt(quota, 10))
			_ = writeCgroupFile(dir, "cpu.cfs_period_us", "100000")
			_ = addProcessV1(dir, pid)
			if firstPath == "" {
				firstPath = dir
			}
		}
	}

	// 内存限额。
	if limits.MemoryLimitMb > 0 {
		dir := filepath.Join(cgroupV1Root, "memory", "xrepo", safeName)
		if err := os.MkdirAll(dir, 0o755); err == nil {
			bytes := limits.MemoryLimitMb * 1024 * 1024
			_ = writeCgroupFile(dir, "memory.limit_in_bytes", strconv.FormatInt(bytes, 10))
			// 禁用 swap。
			_ = writeCgroupFile(dir, "memory.memsw.limit_in_bytes", strconv.FormatInt(bytes, 10))
			_ = addProcessV1(dir, pid)
			if firstPath == "" {
				firstPath = dir
			}
		}
	}

	// 进程数限额。
	if limits.PidsLimit > 0 {
		dir := filepath.Join(cgroupV1Root, "pids", "xrepo", safeName)
		if err := os.MkdirAll(dir, 0o755); err == nil {
			_ = writeCgroupFile(dir, "pids.max", strconv.FormatInt(limits.PidsLimit, 10))
			_ = addProcessV1(dir, pid)
			if firstPath == "" {
				firstPath = dir
			}
		}
	}

	if firstPath == "" {
		return "", fmt.Errorf("cgroup v1 控制器不可用（cpu/memory/pids 均无法写入）")
	}
	return firstPath, nil
}

// addProcessV1 把进程加入 cgroup v1 分组。
func addProcessV1(dir string, pid int) error {
	return os.WriteFile(filepath.Join(dir, "tasks"),
		[]byte(strconv.Itoa(pid)), 0o644)
}

// writeCgroupFile 写入 cgroup 控制文件。
func writeCgroupFile(dir, file, value string) error {
	path := filepath.Join(dir, file)
	return os.WriteFile(path, []byte(value), 0o644)
}

// removeCgroup 清理容器 cgroup 目录。
func removeCgroup(path string) {
	if path == "" {
		return
	}
	_ = os.Remove(path)
}

// sanitizeCgroupName 把容器名转为合法 cgroup 目录名。
func sanitizeCgroupName(name string) string {
	var builder strings.Builder
	for _, ch := range name {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z',
			ch >= '0' && ch <= '9', ch == '-', ch == '_', ch == '.':
			builder.WriteRune(ch)
		default:
			builder.WriteRune('-')
		}
	}
	result := builder.String()
	if result == "" {
		return "container"
	}
	return result
}
