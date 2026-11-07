//go:build linux

package netforward

import (
	"fmt"
	"net"
	"time"

	"golang.org/x/sys/unix"
)

// muxConn 复用通道的裸 fd 连接（阻塞读写，无 deadline）。
//
// 通道仅用于本机宿主与 VM 之间的可信流量，无超时需求；
// 不可用 netpoller 包装（AF_VSOCK 上实测异常，见 listenVsockRaw）。
type muxConn struct {
	fd   int
	name string
}

// Read 实现 net.Conn。
func (c *muxConn) Read(buf []byte) (int, error) { return unix.Read(c.fd, buf) }

// Write 实现 net.Conn。
func (c *muxConn) Write(buf []byte) (int, error) { return unix.Write(c.fd, buf) }

// Close 实现 net.Conn。
func (c *muxConn) Close() error { return unix.Close(c.fd) }

// LocalAddr 实现 net.Conn。
func (c *muxConn) LocalAddr() net.Addr { return muxAddr{} }

// RemoteAddr 实现 net.Conn。
func (c *muxConn) RemoteAddr() net.Addr { return muxAddr{} }

// SetDeadline 实现 net.Conn（vsock 不支持，空实现）。
func (c *muxConn) SetDeadline(time.Time) error { return nil }

// SetReadDeadline 实现 net.Conn（vsock 不支持，空实现）。
func (c *muxConn) SetReadDeadline(time.Time) error { return nil }

// SetWriteDeadline 实现 net.Conn（vsock 不支持，空实现）。
func (c *muxConn) SetWriteDeadline(time.Time) error { return nil }

// 编译期约束：确认为标准连接类型。
var _ net.Conn = (*muxConn)(nil)

// 引用 fmt（错误包装保持一致风格）。
var _ = fmt.Sprintf
