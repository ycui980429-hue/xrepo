package native

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xrepo/xrepo/internal/runtime"
)

// Driver 把自研引擎适配为 runtime.Driver 接口。
//
// 意义：上层（服务层、CLI、Web）只依赖 runtime.Driver 抽象，
// 因此可以在「对接 Docker 守护进程」与「自研引擎」之间自由切换，
// 无需修改任何业务代码。这正是当初设计 Driver 接口的收益。
type Driver struct {
	// engine 自研引擎。
	engine *Engine
}

// NewDriver 创建自研引擎驱动。
//
// resolver 由上层注入（xrepo 的镜像仓库），引擎据此拿到镜像层内容。
func NewDriver(rootDir string, resolver ImageResolver) *Driver {
	return &Driver{engine: New(rootDir, resolver)}
}

// Name 返回驱动名称。
func (d *Driver) Name() string {
	return "native"
}

// Engine 返回底层引擎，供需要精细控制的调用方使用。

// RenameContainer 重命名容器（docker rename 语义）。
func (d *Driver) RenameContainer(ctx context.Context, idOrName, newName string) error {
	return d.engine.RenameContainer(ctx, idOrName, newName)
}

// Engine 返回底层引擎，供需要精细控制的调用方使用。
func (d *Driver) Engine() *Engine {
	return d.engine
}

// Ping 探测引擎可用性。
//
// 除平台支持外，还检查工作目录可写——这是容器能落地的必要条件。
func (d *Driver) Ping(ctx context.Context) error {
	if err := CheckSupport(); err != nil {
		return err
	}
	if d.engine.RootDir() == "" {
		return fmt.Errorf("引擎工作目录未配置")
	}
	if err := ensureDirWritable(d.engine.RootDir()); err != nil {
		return fmt.Errorf("引擎工作目录不可写: %w", err)
	}
	return nil
}

// Info 返回引擎环境信息。
func (d *Driver) Info(ctx context.Context) (*runtime.RuntimeInfo, error) {
	info := &runtime.RuntimeInfo{
		Driver:  "native",
		Version: "1.0.0",
	}

	if err := CheckSupport(); err != nil {
		// 不支持的平台也返回信息，但标明原因，便于界面展示。
		info.DiskLimitHint = err.Error()
		return info, nil
	}

	info.Os = "linux"
	info.Architecture = runtimeArch()
	info.CgroupVersion = cgroupVersion()
	// 补宿主硬件信息，供界面展示与资源规划参考。
	info.Ncpu = runtimeNumCPU()
	info.TotalMemoryBytes = totalMemoryBytes()
	info.StorageDriver = "overlayfs"
	info.StorageBackingFs = detectBackingFs(d.engine.RootDir())
	// overlayfs 的配额依赖底层文件系统，与 Docker 的判定规则一致。
	info.DiskLimitSupported = false
	info.DiskLimitHint = "自研引擎通过 overlayfs 合并镜像层，可写层配额需底层文件系统支持项目配额" +
		"（xfs + prjquota）。当前版本未启用该能力，磁盘不做硬限制。"

	if containers, err := d.engine.List(ctx); err == nil {
		info.ContainerCount = len(containers)
		for _, container := range containers {
			if container.State == StateRunning {
				info.RunningCount++
			}
		}
	}
	return info, nil
}

// PullImage 从镜像仓库拉取镜像。
//
// 说明：自研引擎与 xrepo 的镜像仓库是同一个进程内的两个模块，
// 镜像本来就在本地内容寻址存储中，因此"拉取"只需确认镜像存在并
// 准备好 container 目录。这比 Docker 的远程拉取简单得多，
// 也是自研的优势：省去一次镜像复制。
func (d *Driver) PullImage(ctx context.Context, image string, authHeader string) (string, error) {
	if !d.engine.resolver.HasImage(ctx, image) {
		return "", fmt.Errorf("%w: 本地仓库中不存在 %s", ErrUnsupported, image)
	}
	meta, err := d.engine.resolver.Resolve(ctx, image)
	if err != nil {
		return "", err
	}
	return meta.Id, nil
}

// InspectImage 查询镜像信息。
func (d *Driver) InspectImage(ctx context.Context, image string) (*runtime.ImageInfo, error) {
	meta, err := d.engine.resolver.Resolve(ctx, image)
	if err != nil {
		return nil, err
	}
	return &runtime.ImageInfo{
		Id:           meta.Id,
		RepoTags:     meta.References,
		SizeBytes:    meta.SizeBytes,
		CreatedAt:    meta.CreatedAt,
		Architecture: meta.Architecture,
		Os:           meta.Os,
	}, nil
}

// RemoveImage 删除镜像。
//
// 说明：镜像由 xrepo 仓库统一管理（多个容器可能共享层），
// 引擎不做删除，避免破坏仓库的引用计数与 GC 逻辑。
func (d *Driver) RemoveImage(ctx context.Context, image string, force bool) error {
	return fmt.Errorf("自研引擎不管理镜像生命周期，请使用 xrepo rm 删除仓库标签")
}

// CreateContainer 创建容器。
func (d *Driver) CreateContainer(ctx context.Context, spec runtime.ContainerSpec) (string, error) {
	nativeSpec := &ContainerSpec{
		Name:       spec.Name,
		Image:      spec.Image,
		Command:    spec.Command,
		Entrypoint: spec.Entrypoint,
		Env:        spec.Env,
		WorkingDir: spec.WorkingDir,
		User:       spec.User,
		Labels:      spec.Labels,
		NetworkMode: spec.NetworkMode,
		Limits: ResourceLimits{
			CpuLimit:            spec.Limits.CpuLimit,
			CpuShares:           spec.Limits.CpuShares,
			MemoryLimitMb:       spec.Limits.MemoryLimitMb,
			MemoryReservationMb: spec.Limits.MemoryReservationMb,
			PidsLimit:           spec.Limits.PidsLimit,
		},
	}
	// 端口映射：运行时通用类型转引擎内部类型。
	for _, p := range spec.Ports {
		nativeSpec.Ports = append(nativeSpec.Ports, PortBinding{
			ContainerPort: p.ContainerPort, HostPort: p.HostPort, Protocol: p.Protocol,
		})
	}
	// 卷挂载：运行时通用类型转引擎内部类型。
	for _, m := range spec.Mounts {
		nativeSpec.Mounts = append(nativeSpec.Mounts, MountSpec{
			Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly,
		})
	}

	// 磁盘限制：自研引擎暂不支持可写层配额，明确拒绝而非静默忽略。
	if spec.Limits.DiskLimitMb > 0 {
		return "", fmt.Errorf(
			"%w: 自研引擎暂不支持容器可写层配额。请去掉磁盘限制，"+
				"或改用 overlayfs + xfs(prjquota) 的 Docker 驱动", ErrDiskLimitUnsupported)
	}

	info, err := d.engine.Create(ctx, nativeSpec)
	if err != nil {
		return "", err
	}
	return info.Id, nil
}

// StartContainer 启动容器。
func (d *Driver) StartContainer(ctx context.Context, id string) error {
	return d.engine.Start(ctx, id)
}

// StopContainer 停止容器。
func (d *Driver) StopContainer(ctx context.Context, id string, timeout int) error {
	return d.engine.Stop(ctx, id, timeout)
}

// RestartContainer 重启容器。
func (d *Driver) RestartContainer(ctx context.Context, id string, timeout int) error {
	if err := d.engine.Stop(ctx, id, timeout); err != nil {
		// 容器已停止时继续启动。
		if !strings.Contains(err.Error(), "未在运行") {
			return err
		}
	}
	if err := d.engine.Start(ctx, id); err != nil {
		return err
	}
	_ = ctx
	return nil
}

// PauseContainer 暂停容器。
//
// 实现：向进程发送 SIGSTOP。与 Docker 的 freeze cgroup 不同，
// 但效果一致（进程停止被调度）。
func (d *Driver) PauseContainer(ctx context.Context, id string) error {
	info, err := d.engine.Inspect(ctx, id)
	if err != nil {
		return err
	}
	if err := signalProcess(info.Pid, pauseSignal); err != nil {
		return fmt.Errorf("暂停容器失败: %w", err)
	}
	return nil
}

// UnpauseContainer 恢复容器。
func (d *Driver) UnpauseContainer(ctx context.Context, id string) error {
	info, err := d.engine.Inspect(ctx, id)
	if err != nil {
		return err
	}
	if err := signalProcess(info.Pid, resumeSignal); err != nil {
		return fmt.Errorf("恢复容器失败: %w", err)
	}
	return nil
}

// RemoveContainer 删除容器。
func (d *Driver) RemoveContainer(ctx context.Context, id string, force bool) error {
	return d.engine.Remove(ctx, id, force)
}

// InspectContainer 查询容器信息。
func (d *Driver) InspectContainer(ctx context.Context, id string) (*runtime.ContainerInfo, error) {
	info, err := d.engine.Inspect(ctx, id)
	if err != nil {
		return nil, err
	}
	return toRuntimeInfo(info), nil
}

// ListContainers 列出容器。
func (d *Driver) ListContainers(ctx context.Context, all bool) ([]*runtime.ContainerInfo, error) {
	items, err := d.engine.List(ctx)
	if err != nil {
		return nil, err
	}

	result := make([]*runtime.ContainerInfo, 0, len(items))
	for _, item := range items {
		if !all && item.State != StateRunning {
			continue
		}
		result = append(result, toRuntimeInfo(item))
	}
	return result, nil
}

// ContainerLogs 读取日志。
func (d *Driver) ContainerLogs(ctx context.Context, id string, options runtime.LogOptions) ([]byte, error) {
	return d.engine.Logs(ctx, id, options.Tail)
}

// Stats 读取资源占用。
func (d *Driver) Stats(ctx context.Context, id string) (*runtime.ContainerStats, error) {
	stats, err := d.engine.Stats(ctx, id)
	if err != nil {
		return nil, err
	}
	return &runtime.ContainerStats{
		CpuPercent:       stats.CpuPercent,
		MemoryUsageBytes: stats.MemoryUsageBytes,
		MemoryLimitBytes: stats.MemoryLimitBytes,
		MemoryPercent:    stats.MemoryPercent,
		NetworkRxBytes:   stats.NetworkRxBytes,
		NetworkTxBytes:   stats.NetworkTxBytes,
		BlockReadBytes:   stats.BlockReadBytes,
		BlockWriteBytes:  stats.BlockWriteBytes,
		Pids:             stats.Pids,
	}, nil
}

// toRuntimeInfo 把引擎信息转换为接口类型。
func toRuntimeInfo(info *ContainerInfo) *runtime.ContainerInfo {
	result := &runtime.ContainerInfo{
		Id:         info.Id,
		Name:       info.Name,
		Image:      info.Image,
		State:      info.State,
		Labels:     info.Labels,
		ExitCode:   info.ExitCode,
		CreatedAt:  info.CreatedAt,
		StartedAt:  info.StartedAt,
		FinishedAt: info.FinishedAt,
	}
	// 状态描述：与 Docker 的 "Up 3 minutes" / "Exited (0) 2 minutes ago" 对齐。
	switch info.State {
	case StateRunning:
		result.Status = "运行中（已运行 " + humanDuration(time.Since(info.StartedAt)) + "）"
	case StateExited:
		result.Status = fmt.Sprintf("已退出（退出码 %d）", info.ExitCode)
		if !info.FinishedAt.IsZero() {
			result.Status += "，" + humanDuration(time.Since(info.FinishedAt)) + "前"
		}
	case StateCreated:
		result.Status = "已创建（未启动）"
	case StatePaused:
		result.Status = "已暂停"
	default:
		result.Status = info.State
	}
	return result
}

// humanDuration 生成简短时长描述。
func humanDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%d 小时", int(d.Hours()))
	}
	return fmt.Sprintf("%d 天", int(d.Hours()/24))
}

// ErrDiskLimitUnsupported 磁盘配额不支持。
var ErrDiskLimitUnsupported = errors.New("当前运行时不支持限制容器磁盘")
