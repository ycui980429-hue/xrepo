//go:build !linux

package server

import (
	"fmt"
	"net"
)

// listenVsock 非 Linux 平台不支持 AF_VSOCK。
func listenVsock(port int) (net.Listener, error) {
	return nil, fmt.Errorf("AF_VSOCK 仅支持 Linux（当前为 VM 内引擎场景专用）")
}
