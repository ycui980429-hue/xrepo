//go:build linux

package native

import "context"

// stateOfPlatform stateOf 的 Linux 实现。
func (e *Engine) stateOfPlatform(_ context.Context, idOrName string) (*containerState, error) {
	return e.stateOf(idOrName)
}
