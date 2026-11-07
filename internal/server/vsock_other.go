//go:build !linux

package server

import (
	"fmt"
	"net"
)

// listenVsock 非 Linux 平台不支持 AF_VSOCK。
//
// vsock 通道仅在「macOS 宿主机 + Linux VM」场景使用，
// VM 内运行的是 Linux 引擎，走到这里说明配置有误。
func listenVsock(port int) (net.Listener, error) {
	return nil, fmt.Errorf("AF_VSOCK 仅支持 Linux（当前为 VM 内引擎场景专用）")
}
