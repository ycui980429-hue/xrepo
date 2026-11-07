package vm

import "context"

// backgroundContext 返回后台上下文（VM 生命周期独立于请求）。
func backgroundContext() context.Context {
	return context.Background()
}
