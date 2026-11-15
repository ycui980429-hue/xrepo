//go:build !linux

package native

import (
	"context"
	"fmt"
)

// ExecContainer 非 Linux 平台不支持容器内执行。
func (e *Engine) ExecContainer(ctx context.Context, idOrName string,
	command []string, user, workdir string, env []string) (string, int, error) {
	return "", -1, fmt.Errorf("容器内执行需要 Linux 环境")
}
