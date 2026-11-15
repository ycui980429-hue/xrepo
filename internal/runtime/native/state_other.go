//go:build !linux

package native

import (
	"context"
	"fmt"
)

// stateOfPlatform 非 Linux 平台无容器状态。
func (e *Engine) stateOfPlatform(_ context.Context, idOrName string) (*containerState, error) {
	return nil, fmt.Errorf("容器功能需要 Linux 环境")
}
