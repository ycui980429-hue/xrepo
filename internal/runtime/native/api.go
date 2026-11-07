package native

import "context"

// Engine 的公开 API。
//
// 设计：公开方法只做委托，实际实现在平台相关文件中
//（platformXxx）。这样非 Linux 平台也能提供一致的接口签名，
// 错误在内核能力检查处统一给出，而不是编译期缺方法。

// Create 创建容器：解包镜像并准备 rootfs，但不启动进程。
//
// 对标 docker create。提前完成文件系统准备，使 Start 接近瞬时。
func (e *Engine) Create(ctx context.Context, spec *ContainerSpec) (*ContainerInfo, error) {
	return e.platformCreate(ctx, spec)
}

// Start 启动已创建的容器。
func (e *Engine) Start(ctx context.Context, id string) error {
	return e.platformStart(ctx, id)
}

// Stop 停止容器：先 SIGTERM 优雅退出，超时后 SIGKILL。
func (e *Engine) Stop(ctx context.Context, id string, timeoutSeconds int) error {
	return e.platformStop(ctx, id, timeoutSeconds)
}

// Kill 强制终止容器。
func (e *Engine) Kill(ctx context.Context, id string) error {
	return e.platformKill(ctx, id)
}

// Remove 删除容器及其文件系统。
func (e *Engine) Remove(ctx context.Context, id string, force bool) error {
	return e.platformRemove(ctx, id, force)
}

// Inspect 查询容器信息。
func (e *Engine) Inspect(ctx context.Context, id string) (*ContainerInfo, error) {
	return e.platformInspect(ctx, id)
}

// List 列出全部容器。
func (e *Engine) List(ctx context.Context) ([]*ContainerInfo, error) {
	return e.platformList(ctx)
}

// Logs 读取容器日志，tail 为末尾行数（0 表示全部）。
func (e *Engine) Logs(ctx context.Context, id string, tail int) ([]byte, error) {
	return e.platformLogs(ctx, id, tail)
}

// Stats 读取容器资源占用快照。
func (e *Engine) Stats(ctx context.Context, id string) (*ContainerStats, error) {
	return e.platformStats(ctx, id)
}
