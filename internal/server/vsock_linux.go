//go:build linux

package server

import (
	"fmt"
	"net"
	"time"

	"golang.org/x/sys/unix"
)

// listenVsock 在 AF_VSOCK 上创建监听器（仅 Linux）。
//
// 用途：macOS 宿主机内嵌 Linux VM 时，宿主机驱动经虚拟机监控器
// 直连通道（virtio-vsock）访问 VM 内引擎。该通道不依赖 IP 网络——
// macOS 26 起 vmnet NAT 的宿主侧组网已不可靠（实测不再出现网络
// 接口），vsock 是与 Docker Desktop 同级的稳妥通道。
//
// 实现说明：Go 标准库没有 AF_VSOCK 支持，这里用 x/sys/unix 的
// 裸系统调用实现 net.Listener（socket/bind/listen/accept），
// 避免引入第三方依赖，保持离线构建可用。
func listenVsock(port int) (net.Listener, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM, 0)
	if err != nil {
		return nil, fmt.Errorf("创建 AF_VSOCK 套接字失败（内核未启用 vsock 或模块未加载）: %w", err)
	}
	if err := unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: uint32(port)}); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("绑定 vsock 端口 %d 失败: %w", port, err)
	}
	if err := unix.Listen(fd, 16); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("监听 vsock 端口 %d 失败: %w", port, err)
	}
	return &vsockListener{fd: fd, port: uint32(port)}, nil
}

// vsockListener AF_VSOCK 监听器。
type vsockListener struct {
	// fd 监听套接字。
	fd int
	// port 监听端口。
	port uint32
}

// Accept 实现 net.Listener。
func (l *vsockListener) Accept() (net.Conn, error) {
	for {
		fd, sockaddr, err := unix.Accept(l.fd)
		if err != nil {
			// 被信号打断属正常时序，重试即可。
			if err == unix.EINTR {
				continue
			}
			return nil, err
		}
		remote, _ := sockaddr.(*unix.SockaddrVM)
		return &vsockConn{
			fd:     fd,
			local:  vsockAddrOf(unix.VMADDR_CID_HOST, l.port),
			remote: vsockAddrOf(remote.CID, remote.Port),
		}, nil
	}
}

// Close 实现 net.Listener。
func (l *vsockListener) Close() error {
	return unix.Close(l.fd)
}

// Addr 实现 net.Listener。
func (l *vsockListener) Addr() net.Addr {
	return vsockAddrOf(unix.VMADDR_CID_ANY, l.port)
}

// vsockConn AF_VSOCK 连接。
//
// 注意：vsock 不支持读写截止时间，Deadline 方法为空实现——
// 该通道仅用于本机宿主与 VM 之间的可信流量，无超时需求。
type vsockConn struct {
	// fd 连接套接字。
	fd int
	// local 本端地址。
	local *vsockAddr
	// remote 对端地址。
	remote *vsockAddr
}

// Read 实现 net.Conn。
func (c *vsockConn) Read(buf []byte) (int, error) {
	return unix.Read(c.fd, buf)
}

// Write 实现 net.Conn。
func (c *vsockConn) Write(buf []byte) (int, error) {
	return unix.Write(c.fd, buf)
}

// Close 实现 net.Conn。
func (c *vsockConn) Close() error {
	return unix.Close(c.fd)
}

// LocalAddr 实现 net.Conn。
func (c *vsockConn) LocalAddr() net.Addr { return c.local }

// RemoteAddr 实现 net.Conn。
func (c *vsockConn) RemoteAddr() net.Addr { return c.remote }

// SetDeadline 实现 net.Conn（vsock 不支持，空实现）。
func (c *vsockConn) SetDeadline(time.Time) error { return nil }

// SetReadDeadline 实现 net.Conn（vsock 不支持，空实现）。
func (c *vsockConn) SetReadDeadline(time.Time) error { return nil }

// SetWriteDeadline 实现 net.Conn（vsock 不支持，空实现）。
func (c *vsockConn) SetWriteDeadline(time.Time) error { return nil }

// vsockAddr AF_VSOCK 地址（CID + 端口）。
type vsockAddr struct {
	// cid 上下文标识符（虚拟机实例标识）。
	cid uint32
	// port 端口。
	port uint32
}

// vsockAddrOf 构造 vsock 地址。
func vsockAddrOf(cid, port uint32) *vsockAddr {
	return &vsockAddr{cid: cid, port: port}
}

// Network 实现 net.Addr。
func (a *vsockAddr) Network() string { return "vsock" }

// String 实现 net.Addr。
func (a *vsockAddr) String() string { return fmt.Sprintf("vsock:%d:%d", a.cid, a.port) }
