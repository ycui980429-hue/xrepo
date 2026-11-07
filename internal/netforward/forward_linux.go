//go:build linux

// Package netforward 提供 VM 内的 vsock 端口转发能力。
//
// 场景：macOS 宿主机内嵌 Linux VM 时，宿主机驱动经虚拟机监控器
// 直连通道（virtio-vsock）访问 VM 内引擎与容器端口。该通道不依赖
// IP 网络——macOS 26 起 vmnet NAT 的宿主侧组网已不可靠（实测不再
// 出现网络接口），vsock 是与 Docker Desktop 同级的稳妥通道。
package netforward

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// MuxPort 复用通道的 vsock 端口。
//
// 设计要点：全部转发规则共用**一条**长生命周期监听（连接头携带
// 目标端口），而不是每条规则绑定一个 vsock 端口。vsock 裸 fd 的
// 阻塞 Accept 无法被 Close 唤醒（阻塞系统调用持有 struct file
// 引用），反复绑定/解绑会导致端口永久泄漏（实测同端口重绑永远
// EADDRINUSE）；单通道永不关闭，这一类问题从根上消失。
const MuxPort = 9100

// muxHeaderLen 连接头长度：2 字节大端目标端口。
const muxHeaderLen = 2

// forwardRegistry 转发规则注册表（引擎进程内单例）。
type forwardRegistry struct {
	mu       sync.Mutex
	allowed  map[int]string // 目标端口 → 转发目标地址
	started  bool
	startErr error
}

// globalForwards 全局注册表。
var globalForwards = &forwardRegistry{allowed: map[int]string{}}

// StartMux 启动复用监听（进程生命周期内常驻，幂等）。
//
// 由引擎 HTTP 服务启动时调用：监听 vsock MuxPort，每条连接先读
// 2 字节目标端口，校验规则表后转发到本机对应端口。
func StartMux() error {
	return globalForwards.ensure()
}

func (r *forwardRegistry) ensure() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started {
		return r.startErr
	}
	r.startErr = muxServe()
	r.started = true
	return r.startErr
}

// muxServe 启动复用监听循环（监听独立 goroutine，不阻塞调用方）。
func muxServe() error {
	listener, err := listenVsockRaw(MuxPort)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[netforward] 复用通道启动失败: %v\n", err)
		return fmt.Errorf("监听 vsock %d 失败: %w", MuxPort, err)
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				// 单次错误不退出：EINTR 等瞬态错误后继续接受，
				// 循环死亡会让所有后续连接永久挂起（实测教训）。
				fmt.Fprintf(os.Stderr, "[netforward] mux Accept 错误（继续）: %v\n", err)
				time.Sleep(100 * time.Millisecond)
				continue
			}
			go handleMuxConn(conn)
		}
	}()
	return nil
}

// handleMuxConn 处理单条复用连接：读端口头 → 校验 → 转发。
func handleMuxConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()

	header := make([]byte, muxHeaderLen)
	if _, err := io.ReadFull(conn, header); err != nil {
		return
	}
	targetPort := int(binary.BigEndian.Uint16(header))

	globalForwards.mu.Lock()
	target, ok := globalForwards.allowed[targetPort]
	globalForwards.mu.Unlock()
	if !ok {
		fmt.Fprintf(os.Stderr, "[netforward] 连接被拒：端口 %d 未登记\n", targetPort)
		return // 未登记的端口：拒绝（防止任意端口探测）。
	}

	var dialer net.Dialer
	upstream, err := dialer.DialContext(context.Background(), "tcp", target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[netforward] 转发 %d → %s 拨号失败: %v\n", targetPort, target, err)
		return
	}
	defer func() { _ = upstream.Close() }()

	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(upstream, conn); done <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, upstream); done <- struct{}{} }()
	<-done
}

// RegisterForward 登记一条转发规则（目标端口 → 本机地址）。
//
// 仅登记规则，不绑定新端口——复用通道常驻，规则热更新零风险。
// 同端口同目标重复登记视为幂等。
func RegisterForward(targetPort int, target string) error {
	if err := globalForwards.ensure(); err != nil {
		return err
	}
	globalForwards.mu.Lock()
	defer globalForwards.mu.Unlock()
	globalForwards.allowed[targetPort] = target
	return nil
}

// UnregisterForward 注销转发规则（复用通道本身不受影响）。
func UnregisterForward(targetPort int) {
	globalForwards.mu.Lock()
	delete(globalForwards.allowed, targetPort)
	globalForwards.mu.Unlock()
}

// listenVsockRaw 创建阻塞模式的 AF_VSOCK 监听。
//
// 只在进程启动时创建一次、永不关闭，因此裸 fd 的 Accept 阻塞
// 不会造成端口泄漏问题。返回 *os.File 以满足 net.Listener 接口
// （Accept 返回裸 fd 连接，阻塞读写，无 deadline 需求）。
func listenVsockRaw(port int) (net.Listener, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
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
	return &rawListener{fd: fd, name: fmt.Sprintf("vsock-mux:%d", port)}, nil
}

// rawListener 裸 fd 监听器：Accept 阻塞在独立 goroutine，
// 生命周期与进程一致（见 MuxPort 的设计说明）。
type rawListener struct {
	fd   int
	name string
}

// Accept 实现 net.Listener：接受一条 vsock 连接并封装为 net.Conn。
func (l *rawListener) Accept() (net.Conn, error) {
	for {
		connFd, _, err := unix.Accept(l.fd)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			return nil, err
		}
		// 裸 fd 连接（muxConn）：AF_VSOCK 上不能用 netpoller——
		// net.FileConn 的注册在部分内核上行为异常，且失败会
		// 静默杀死整个 accept 循环（所有后续连接全部挂起）。
		return &muxConn{fd: connFd, name: l.name}, nil
	}
}

// Close 实现 net.Listener（本实现永不调用：进程生命周期内常驻）。
func (l *rawListener) Close() error { return unix.Close(l.fd) }

// Addr 实现 net.Listener。
func (l *rawListener) Addr() net.Addr { return muxAddr{} }

// muxAddr vsock 地址标识。
type muxAddr struct{}

// Network 实现 net.Addr。
func (muxAddr) Network() string { return "vsock" }

// String 实现 net.Addr。
func (muxAddr) String() string { return "vsock-mux" }
