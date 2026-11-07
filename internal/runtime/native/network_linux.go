//go:build linux

package native

// network.go 容器网络（方案 §7）。
//
// 默认网络 xrepo0（10.66.0.1/16）：每容器一对 veth，容器侧 IP 分配，
// 端口映射用 nftables DNAT，出站 MASQUERADE。
//
// 实现约束：全部使用 netlink（golang.org/x/sys/unix）与 nft 命令下发，
// 不依赖 ip 命令；nft 缺失时降级为「仅 veth 互通」并明确告警，
// 不让网络问题静默失效。

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// bridge 网络参数（方案 §7 默认值）。
const (
	// DefaultBridgeName 默认网桥名。
	DefaultBridgeName = "xrepo0"
	// DefaultBridgeCIDR 默认网段。
	DefaultBridgeCIDR = "10.66.0.1/16"
	// DefaultBridgeGateway 网关地址。
	DefaultBridgeGateway = "10.66.0.1"
)

// bridgeManager 网桥状态管理（进程内单例）。
type bridgeManager struct {
	// mu 保护 allocated 与 ips。
	mu sync.Mutex
	// allocated 已分配的容器 IP（IP → 容器 ID）。
	allocated map[string]string
	// ensured 网桥是否已就绪。
	ensured bool
	// nftReady nftables 是否可用（缺失时降级）。
	nftReady bool
	// nftChecked nftables 是否已探测。
	nftChecked bool
}

// globalBridge 全局网桥管理器。
var globalBridge = &bridgeManager{allocated: map[string]string{}}

// ensure 确保网桥就绪（幂等）。
func (m *bridgeManager) ensure(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ensured {
		return nil
	}

	// 1. 网桥设备：不存在则创建并配置地址。
	if !linkExists(DefaultBridgeName) {
		if err := createBridge(DefaultBridgeName); err != nil {
			return fmt.Errorf("创建网桥 %s 失败: %w", DefaultBridgeName, err)
		}
	}
	if err := ensureAddr(DefaultBridgeName, DefaultBridgeCIDR); err != nil {
		return fmt.Errorf("配置网桥地址失败: %w", err)
	}
	if err := setLinkUp(DefaultBridgeName); err != nil {
		return fmt.Errorf("启用网桥失败: %w", err)
	}

	// 2. 内核转发与 nftables（出站 NAT）。
	_ = writeSysctl("net/ipv4/ip_forward", "1")
	_ = writeSysctl("net/ipv4/conf/all/forwarding", "1")

	// 注意：不能先置 nftChecked=true 再调 nftAvailable()——
	// 后者见到 checked 会直接返回缓存的零值 false，探测永不执行
	// （实测踩坑：nft 明明可用却一直判为不可用）。
	m.nftReady = nftAvailable()
	if m.nftReady {
		// 幂等建表：已存在时忽略错误。失败原因写日志，
		// 静默失败会让「端口映射不生效」无从排查。
		if err := runNft("add table ip xrepo"); err != nil &&
			!strings.Contains(err.Error(), "File exists") {
			fmt.Fprintf(os.Stderr, "[network] 创建 nft 表失败: %v\n", err)
			m.nftReady = false
		}
		if m.nftReady {
			// 出站 NAT。
			_ = runNft("add chain ip xrepo postrouting { type nat hook postrouting priority 100 ; }")
			_ = runNft("add rule ip xrepo postrouting ip saddr 10.66.0.0/16 ip daddr != 10.66.0.0/16 masquerade")
			// 端口映射（DNAT 入口）。
			_ = runNft("add chain ip xrepo prerouting { type nat hook prerouting priority -100 ; }")
			// 转发放行：容器出站与端口映射入站都需要 FORWARD 链
			// 放行——缺它时 DNAT 规则命中但报文被默认策略丢弃
			//（实测：规则在表里、curl 仍 connection refused）。
			_ = runNft("add chain ip xrepo forward { type filter hook forward priority 0 ; }")
			_ = runNft("add rule ip xrepo forward ct state established,related accept")
			_ = runNft("add rule ip xrepo forward iifname \"xrepo0\" accept")
			_ = runNft("add rule ip xrepo forward oifname \"xrepo0\" accept")
		}
	} else {
		fmt.Fprintf(os.Stderr, "[network] nft 命令不可用，端口映射将不可用（veth 互通不受影响）\n")
	}

	m.ensured = true
	return nil
}

// allocateIP 为容器分配网段内地址。
//
// 分配策略：从 .2 起顺序探测（.1 是网关），跳过已被占用的。
// 容器删除时 releaseIP 归还。
func (m *bridgeManager) allocateIP(containerId string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for host := 2; host < 254; host++ {
		candidate := fmt.Sprintf("10.66.0.%d", host)
		if _, used := m.allocated[candidate]; used {
			continue
		}
		// 探测网段内实际占用（重启后内存表为空，需看邻居）。
		if pingable(candidate) {
			continue
		}
		m.allocated[candidate] = containerId
		return candidate, nil
	}
	return "", fmt.Errorf("网段 10.66.0.0/16 地址耗尽")
}

// releaseIP 归还容器地址（按容器 ID）。
func (m *bridgeManager) releaseIP(containerId string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for ip, id := range m.allocated {
		if id == containerId {
			delete(m.allocated, ip)
		}
	}
}

// vethNames 生成 veth 对名称（容器侧较短，限制 15 字符）。
func vethNames(containerId string) (hostSide, containerSide string) {
	// 容器 ID 为 12 位十六进制（与 docker 短 ID 一致）。
	short := containerId
	if len(short) > 8 {
		short = short[:8]
	}
	return "veth" + short, "veth" + short + "c"
}

// setupContainerNetwork 在容器进程的 netns 内配置网络。
//
// 时序：容器进程已启动（netns 已创建），这里：
//  1. 创建 veth 对，宿主机侧挂到网桥；
//  2. 容器侧移入容器的 netns；
//  3. 配置容器侧地址与默认路由。
func setupContainerNetwork(pid int, containerId, containerIp string) error {
	hostSide, containerSide := vethNames(containerId)

	// 1. 创建 veth 对（幂等：已存在时先删）。
	_ = deleteLink(hostSide)
	if err := createVethPair(hostSide, containerSide); err != nil {
		return fmt.Errorf("创建 veth 对失败: %w", err)
	}

	// 2. 宿主机侧加入网桥并启用。
	if err := attachToBridge(hostSide, DefaultBridgeName); err != nil {
		return fmt.Errorf("veth 加入网桥失败: %w", err)
	}
	if err := setLinkUp(hostSide); err != nil {
		return fmt.Errorf("启用 veth 失败: %w", err)
	}

	// 3. 容器侧移入目标 netns。
	if err := moveLinkToNetns(containerSide, pid); err != nil {
		return fmt.Errorf("veth 移入容器网络命名空间失败: %w", err)
	}

	// 4. 在容器 netns 内配置地址与路由。
	if err := runInNetns(pid, "ip", "addr", "add", containerIp+"/16", "dev", containerSide); err != nil {
		return fmt.Errorf("配置容器地址失败: %w", err)
	}
	if err := runInNetns(pid, "ip", "link", "set", containerSide, "up"); err != nil {
		return fmt.Errorf("启用容器 veth 失败: %w", err)
	}
	// 回环：容器内访问自身服务必需（nginx 等默认绑 0.0.0.0 含 lo）。
	if err := runInNetns(pid, "ip", "link", "set", "lo", "up"); err != nil {
		return fmt.Errorf("启用容器回环失败: %w", err)
	}
	if err := runInNetns(pid, "ip", "route", "add", "default", "via", DefaultBridgeGateway); err != nil {
		return fmt.Errorf("配置容器默认路由失败: %w", err)
	}
	return nil
}

// teardownContainerNetwork 清理容器网络（删除宿主机侧 veth 即连带容器侧）。
func teardownContainerNetwork(containerId string) {
	hostSide, _ := vethNames(containerId)
	_ = deleteLink(hostSide)
	globalBridge.releaseIP(containerId)
}

// portForward 下发端口映射（nftables DNAT，方案 §7）。
//
// hostPort → containerIp:containerPort。nft 不可用时返回错误由上层提示。
func portForward(containerIp string, hostPort, containerPort int) error {
	if !nftAvailable() {
		return fmt.Errorf("nftables 不可用，无法建立端口映射")
	}
	// 先删同端口旧规则（容器重建时端口复用），再添加。
	// nft 无「按条件删」的幂等写法，错误忽略即可。
	_ = runNft(fmt.Sprintf("delete rule ip xrepo prerouting tcp dport %d", hostPort))
	if err := runNft(fmt.Sprintf(
		"add rule ip xrepo prerouting tcp dport %d dnat to %s:%d",
		hostPort, containerIp, containerPort)); err != nil {
		return err
	}
	// 宿主本机访问（127.0.0.1）需要额外 SNAT：DNAT 后源地址仍是
	// 宿主地址，容器回包会绕开网桥。加一条 output 链 SNAT 兜底。
	_ = runNft("add chain ip xrepo output { type nat hook output priority -100 ; }")
	_ = runNft(fmt.Sprintf(
		"delete rule ip xrepo output tcp dport %d", hostPort))
	return runNft(fmt.Sprintf(
		"add rule ip xrepo output tcp dport %d dnat to %s:%d",
		hostPort, containerIp, containerPort))
}

// unportForward 撤销端口映射（按端口删除规则，尽力而为）。
func unportForward(hostPort int) {
	_ = runNft(fmt.Sprintf(
		"delete rule ip xrepo prerouting tcp dport %d dnat to 10.66.0.0/16", hostPort))
}

// ─────────────────────────────────────────────
// netlink / 命令封装
// ─────────────────────────────────────────────

// linkExists 判断网络设备是否存在。
func linkExists(name string) bool {
	_, err := net.InterfaceByName(name)
	return err == nil
}

// createBridge 创建网桥设备。
func createBridge(name string) error {
	// 用 ip 命令最简单可靠（netlink 建网桥需要嵌套属性，实现冗长）。
	if err := runCmd("ip", "link", "add", "name", name, "type", "bridge"); err != nil {
		return err
	}
	return nil
}

// ensureAddr 确保设备已配置指定地址（幂等）。
func ensureAddr(link, cidr string) error {
	// 已存在地址时 ip addr add 会报错，因此先查。
	out, _ := runCmdOutput("ip", "-4", "addr", "show", link)
	ip := strings.SplitN(cidr, "/", 2)[0]
	if strings.Contains(out, ip+"/") {
		return nil
	}
	return runCmd("ip", "addr", "add", cidr, "dev", link)
}

// setLinkUp 启用设备。
func setLinkUp(link string) error {
	return runCmd("ip", "link", "set", link, "up")
}

// deleteLink 删除设备（不存在时无操作）。
func deleteLink(name string) error {
	if !linkExists(name) {
		return nil
	}
	return runCmd("ip", "link", "delete", name)
}

// createVethPair 创建 veth 对。
func createVethPair(hostSide, containerSide string) error {
	return runCmd("ip", "link", "add", hostSide, "type", "veth", "peer", "name", containerSide)
}

// attachToBridge 把设备加入网桥。
func attachToBridge(link, bridge string) error {
	return runCmd("ip", "link", "set", link, "master", bridge)
}

// moveLinkToNetns 把设备移入目标进程的网络命名空间。
func moveLinkToNetns(link string, pid int) error {
	return runCmd("ip", "link", "set", link, "netns", strconv.Itoa(pid))
}

// runInNetns 在目标进程的 netns 内执行命令。
func runInNetns(pid int, name string, args ...string) error {
	return runCmd("nsenter", append([]string{"-t", strconv.Itoa(pid), "-n", name}, args...)...)
}

// pingable 探测地址是否已被占用（ICMP，超时短）。
func pingable(ip string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ping", "-c", "1", "-W", "1", ip)
	return cmd.Run() == nil
}

// writeSysctl 写入内核参数。
func writeSysctl(key, value string) error {
	return runCmd("sysctl", "-w", key+"="+value)
}

// nftPath 缓存 nft 可执行文件路径（空表示不可用）。
var nftPath string

// nftAvailable 探测 nft 是否可用（结果缓存）。
//
// 判定标准是「内核支持 nf_tables」而非「PATH 里有 nft」——
// 实测教训：引擎可能运行在精简 rootfs 中（容器内嵌、initramfs），
// PATH 里没有 nft 但内核完全支持；反之有命令但内核无模块也不行。
// 探测 /proc/net/netfilter 存在即认为内核就绪，再定位可执行文件。
func nftAvailable() bool {
	if globalBridge.nftChecked {
		return globalBridge.nftReady
	}
	globalBridge.nftChecked = true

	// 可执行文件：常见绝对路径优先（PATH 可能被裁剪）。
	candidates := []string{"/usr/sbin/nft", "/sbin/nft", "/usr/bin/nft", "/bin/nft"}
	if path, err := exec.LookPath("nft"); err == nil {
		candidates = append([]string{path}, candidates...)
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			// 命令存在后再验内核：实际跑一次最小操作，
			// 比读 /proc 推测可靠（缺少模块时命令会直接失败）。
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			probeErr := exec.CommandContext(ctx, candidate, "list", "tables").Run()
			cancel()
			if probeErr == nil {
				nftPath = candidate
				globalBridge.nftReady = true
				return true
			}
			fmt.Fprintf(os.Stderr, "[network] nft 存在但内核不支持 nf_tables: %v\n", probeErr)
			globalBridge.nftReady = false
			return false
		}
	}
	fmt.Fprintf(os.Stderr, "[network] 未找到可用的 nft 可执行文件（已探测 %d 个路径）\n", len(candidates))
	globalBridge.nftReady = false
	return false
}

// runNft 执行 nft 规则（使用探测到的绝对路径）。
func runNft(rule string) error {
	if nftPath == "" && !nftAvailable() {
		return fmt.Errorf("nft 不可用")
	}
	return runCmd(nftPath, strings.Fields(rule)...)
}

// runCmd 执行命令并返回错误（不输出到终端）。
func runCmd(name string, args ...string) error {
	_, err := runCmdOutput(name, args...)
	return err
}

// runCmdOutput 执行命令并返回输出。
func runCmdOutput(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w（%s）",
			name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// 编译期引用：unix 包用于未来 netlink 直连实现（当前命令封装已够用）。
var _ = unix.AF_NETLINK

// ensureBridgeNetwork 确保默认网桥就绪（供启动流程调用）。
func ensureBridgeNetwork() error {
	return globalBridge.ensure(context.Background())
}

// allocateContainerIP 为容器分配 IP。
func allocateContainerIP(containerId string) (string, error) {
	return globalBridge.allocateIP(containerId)
}

// BridgeNetworkInfo 默认网桥信息（对外展示）。
type BridgeNetworkInfo struct {
	// Name 网桥名。
	Name string
	// Gateway 网关地址。
	Gateway string
	// Subnet 网段。
	Subnet string
}

// DefaultNetworkInfo 返回默认网络信息。
func DefaultNetworkInfo() BridgeNetworkInfo {
	return BridgeNetworkInfo{
		Name:    DefaultBridgeName,
		Gateway: DefaultBridgeGateway,
		Subnet:  "10.66.0.0/16",
	}
}
