//go:build linux

package native

import (
	"errors"
	"syscall"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Create 创建容器：解包镜像并准备 rootfs，但不启动进程。
//
// 对标 docker create：完成文件系统准备，等待 docker start。
// 提前做这一步的价值是：把耗时的解包与挂载从启动路径里剥离出来，
// 使"启动"接近瞬时（Docker 也是这么设计的）。
func (e *Engine) platformCreate(ctx context.Context, spec *ContainerSpec) (*ContainerInfo, error) {
	if err := CheckSupport(); err != nil {
		return nil, err
	}
	if spec.Name == "" {
		return nil, fmt.Errorf("容器名不能为空")
	}
	if spec.Image == "" {
		return nil, fmt.Errorf("镜像不能为空")
	}

	// 检查重名。
	e.mu.RLock()
	for _, existing := range e.containers {
		if existing.info.Name == spec.Name {
			e.mu.RUnlock()
			return nil, fmt.Errorf("容器名 %s 已存在", spec.Name)
		}
	}
	e.mu.RUnlock()

	// 解析镜像元信息。
	meta, err := e.resolver.Resolve(ctx, spec.Image)
	if err != nil {
		return nil, fmt.Errorf("解析镜像失败: %w", err)
	}
	if meta.Os != "" && meta.Os != "linux" {
		return nil, fmt.Errorf("镜像系统为 %s，本引擎只能运行 Linux 镜像", meta.Os)
	}

	// 生成容器 ID（12 位十六进制，与 docker 短 ID 长度一致）。
	id := generateContainerId()

	// 准备 rootfs（解包 + overlayfs 挂载）。
	rootfs, upperDir, workDir, err := e.prepareRootfs(ctx, id, meta)
	if err != nil {
		return nil, err
	}

	info := &ContainerInfo{
		Id:         id,
		Name:       spec.Name,
		Image:      spec.Image,
		State:      StateCreated,
		CreatedAt:  time.Now(),
		Labels:     spec.Labels,
		Env:        pickEnv(spec, meta),
		Entrypoint: pickEntrypoint(spec, meta),
		Cmd:        pickCommand(spec, meta),
		WorkingDir: pickWorkdir(spec, meta),
	}

	state := &containerState{
		info:      info,
		spec:      spec,
		rootfs:    rootfs,
		upperDir:  upperDir,
		workDir:   workDir,
		mergedDir: rootfs,
	}

	e.mu.Lock()
	e.containers[id] = state
	e.mu.Unlock()

	return info, nil
}

// Start 启动已创建的容器。
func (e *Engine) platformStart(ctx context.Context, id string) error {
	state, err := e.stateOf(id)
	if err != nil {
		return err
	}

	e.mu.Lock()
	if state.info.State == StateRunning {
		e.mu.Unlock()
		// 已在运行：幂等成功，与 docker start 对运行中容器的行为一致。
		return nil
	}
	e.mu.Unlock()

	return e.startContainer(ctx, state)
}

// Stop 停止容器。
//
// 先发送 SIGTERM 让进程优雅退出，超时后 SIGKILL，与 Docker 行为一致。
func (e *Engine) platformStop(ctx context.Context, id string, timeoutSeconds int) error {
	state, err := e.stateOf(id)
	if err != nil {
		return err
	}
	if state.pid <= 0 {
		// 已停止：幂等成功，与 docker stop 对已停容器的行为一致。
		return nil
	}

	return e.signalAndWait(ctx, state, timeoutSeconds)
}

// Kill 强制终止容器。
func (e *Engine) platformKill(ctx context.Context, id string) error {
	state, err := e.stateOf(id)
	if err != nil {
		return err
	}
	if state.pid <= 0 {
		return nil
	}
	return terminateProcess(state.pid)
}

// Remove 删除容器及其文件系统。
func (e *Engine) platformRemove(ctx context.Context, id string, force bool) error {
	state, err := e.stateOf(id)
	if err != nil {
		return err
	}

	if state.info.State == StateRunning {
		if !force {
			return fmt.Errorf("容器正在运行，需先停止或使用强制删除")
		}
		_ = terminateProcess(state.pid)
		// 等待进程退出，避免残留。
		for i := 0; i < 50; i++ {
			if !processAlive(state.pid) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}

	if state.cancel != nil {
		state.cancel()
	}

	// 清理容器网络（删除 veth 即连带容器侧）与端口映射规则。
	teardownContainerNetwork(state.info.Id)
	for _, binding := range state.spec.Ports {
		if binding.HostPort > 0 {
			unportForward(binding.HostPort)
		}
	}

	// 卸载 overlayfs 后再删目录，否则会留下挂载点。
	if state.mergedDir != "" {
		_ = unmountAll(state.mergedDir)
	}

	containerDir := filepath.Join(e.rootDir, "containers", state.info.Id)
	_ = os.RemoveAll(containerDir)

	e.mu.Lock()
	delete(e.containers, id)
	e.mu.Unlock()
	return nil
}

// Inspect 查询容器信息。
func (e *Engine) platformInspect(ctx context.Context, id string) (*ContainerInfo, error) {
	state, err := e.stateOf(id)
	if err != nil {
		return nil, err
	}

	e.mu.RLock()
	defer e.mu.RUnlock()

	// 同步进程存活状态：进程可能已退出但 waitProcess 尚未更新。
	copied := *state.info
	if copied.State == StateRunning && state.pid > 0 && !processAlive(state.pid) {
		copied.State = StateExited
	}
	return &copied, nil
}

// List 列出全部容器。
func (e *Engine) platformList(ctx context.Context) ([]*ContainerInfo, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()

	result := make([]*ContainerInfo, 0, len(e.containers))
	for _, state := range e.containers {
		copied := *state.info
		result = append(result, &copied)
	}
	return result, nil
}

// Logs 读取容器日志。
func (e *Engine) platformLogs(ctx context.Context, id string, tail int) ([]byte, error) {
	state, err := e.stateOf(id)
	if err != nil {
		return nil, err
	}

	logPath := filepath.Join(e.rootDir, "containers", state.info.Id, containerLogName)
	content, err := os.ReadFile(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取日志失败: %w", err)
	}

	if tail <= 0 {
		return content, nil
	}

	lines := strings.Split(strings.TrimRight(string(content), "\n"), "\n")
	if len(lines) <= tail {
		return content, nil
	}
	return []byte(strings.Join(lines[len(lines)-tail:], "\n") + "\n"), nil
}

// Stats 读取容器资源占用快照。
//
// 数据来源：/proc/<pid>/ 下的内核计数器，与 Docker stats 同源。
func (e *Engine) platformStats(ctx context.Context, id string) (*ContainerStats, error) {
	state, err := e.stateOf(id)
	if err != nil {
		return nil, err
	}
	if state.pid <= 0 || !processAlive(state.pid) {
		return &ContainerStats{}, nil
	}
	return readProcStats(state.pid, filepath.Join(e.rootDir, "containers", state.info.Id))
}

// stateOf 按 ID 或名称查找容器状态。
func (e *Engine) stateOf(idOrName string) (*containerState, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()

	if state, ok := e.containers[idOrName]; ok {
		return state, nil
	}
	for _, state := range e.containers {
		if state.info.Name == idOrName {
			return state, nil
		}
	}
	return nil, fmt.Errorf("容器 %s 不存在", idOrName)
}

// generateContainerId 生成 12 位容器 ID。
func generateContainerId() string {
	// 用纳秒时间 + 进程号混合，保证单机唯一性且无需引入随机源。
	seed := time.Now().UnixNano() ^ int64(os.Getpid()<<20)
	const hexChars = "0123456789abcdef"
	out := make([]byte, 12)
	for i := 0; i < 12; i++ {
		out[i] = hexChars[(seed>>(uint(i)*4))&0xf]
	}
	return string(out)
}

// signalAndWait 发送 SIGTERM 并在超时后 SIGKILL。
func (e *Engine) signalAndWait(ctx context.Context, state *containerState, timeoutSeconds int) error {
	pid := state.pid
	if pid <= 0 {
		return nil
	}

	// 第一步：SIGTERM 优雅停止。
	if err := syscallKill(pid, signalTerm); err != nil {
		// 进程已不存在（如上次停止后 pid 未及复位）：按已停止处理，
		// 与 docker stop 对已停容器的幂等语义一致。
		if errors.Is(err, syscall.ESRCH) {
			state.pid = -1
			state.info.State = StateExited
			return nil
		}
		return fmt.Errorf("发送停止信号失败: %w", err)
	}

	timeout := timeoutSeconds
	if timeout <= 0 {
		timeout = 10
	}

	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			state.pid = -1
			state.info.State = StateExited
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}

	// 第二步：超时后强制杀死。
	return terminateProcess(pid)
}

// parseTail 解析 tail 参数。
func parseTail(raw string) int {
	if raw == "" {
		return 0
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return 0
	}
	return value
}
