//go:build !linux

package native

import (
	"context"
	"fmt"
)

// buildRunResult RUN 执行结果（非 Linux 桩）。
type buildRunResult struct {
	layerDigest string
	output      string
}

// runBuildCommand 非 Linux 平台不支持 RUN（需要 Linux namespace 与 overlayfs）。
func (e *Engine) runBuildCommand(ctx context.Context, layers []string,
	command, workDir string) (*buildRunResult, error) {
	return nil, fmt.Errorf("RUN 指令需要 Linux 环境（namespace + overlayfs）")
}
