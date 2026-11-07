//go:build darwin && cgo

package vm

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	vz "github.com/Code-Hex/vz/v3"
)

// Manager 管理 Linux 虚拟机的生命周期。
//
// 对标 Docker Desktop 的 VM 管理组件：
//   - 用 Virtualization.framework 启动 Linux VM（Apple 官方虚拟化）；
//   - 串口输出写入日志文件，宿主机从中解析 VM 的就绪通告；
//   - VM 内运行 xrepo（与宿主机同一套代码），提供容器 API；
//   - 宿主机通过 NAT 网络直连 VM 的 API。
type Manager struct {
	// mu 保护状态字段。
	mu sync.Mutex
	// dataDir 数据目录（VM 资产存放于此）。
	dataDir string
	// hostURL 宿主机服务地址（VM 从这里拉取镜像）。
	hostURL string
	// vm VM 实例。
	vm *vz.VirtualMachine
	// vmIP VM 的 IP 地址（从串口日志解析）。
	vmIP string
	// vmPort VM 内引擎端口。
	vmPort int
	// consolePath 串口日志路径。
	consolePath string
	// consoleFile 串口输出文件句柄：框架持有附件引用，
	// 但文件对象若被 GC 关闭会导致 Bad file descriptor，必须由我们持有。
	consoleFile *os.File
	// socketDevice virtio-vsock 设备（宿主机与 VM 引擎的主通道）。
	socketDevice *vz.VirtioSocketDevice
	// agentToken VM 内引擎的访问令牌。
	agentToken string
	// running 是否已启动。
	running bool
}

// NewManager 创建 VM 管理器。
func NewManager(dataDir, hostURL string) (*Manager, error) {
	return &Manager{
		dataDir:     dataDir,
		hostURL:     hostURL,
		vmPort:      8190,
		consolePath: filepath.Join(AssetsDir(dataDir), "console.log"),
		agentToken:  generateAgentToken(),
	}, nil
}

// Start 启动 VM。
//
// 流程：
//  1. 确保资产就绪（内核、busybox、引擎二进制、initramfs）；
//  2. 构造 VM 配置：Linux 引导 + 2 vCPU + 2GB 内存 + NAT 网络 + 串口日志；
//  3. 启动并监听串口日志，等待 "XREPO_VM_READY <ip> <port>" 通告；
//  4. 超时则报错并附带串口日志尾部，便于排查。
//
// 注意：虚拟化框架要求每个 VM 的辅助存储（Mac Auxiliary Storage）路径唯一，
// 否则同一应用反复启动会冲突，因此放在数据目录下。
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.running {
		return nil
	}

	// 0. 虚拟化权限预检：VZ 要求进程持有
	// com.apple.security.virtualization entitlement，缺失时报的
	// 「Invalid virtual machine configuration」天书难以定位——
	// 这里提前用 codesign 检测并给出可操作的修复指引。
	if err := checkVirtualizationEntitlement(); err != nil {
		return err
	}

	// 1. 资产准备。
	assetsDir := AssetsDir(m.dataDir)
	kernelPath := filepath.Join(assetsDir, KernelAsset)
	initramfsPath := filepath.Join(assetsDir, InitramfsAsset)

	for _, path := range []string{kernelPath, initramfsPath} {
		if _, err := os.Stat(path); err != nil {
			return fmt.Errorf("VM 资产缺失 %s，请先执行资产准备: %w", filepath.Base(path), err)
		}
	}

// 2. 引导配置：内核 + initramfs + 内核命令行。
	//
	// 命令行注入宿主机地址与 VM 内引擎端口：
	// init 脚本解析 /proc/cmdline 后用于拉取镜像与通告就绪。
	consoleFile, err := os.Create(m.consolePath)
	if err != nil {
		return fmt.Errorf("创建串口日志失败: %w", err)
	}

	bootLoader, err := vz.NewLinuxBootLoader(kernelPath,
		vz.WithInitrd(initramfsPath),
		vz.WithCommandLine(
			// rdinit=/init：initramfs 里的启动脚本（默认找 /sbin/init 会 panic）。
			// random.trust_cpu=1：信任 CPU 抖动熵，让内核熵池即刻就绪——
			// VM 无磁盘无外设，熵池初始化曾拖到 10 秒，Go 的 crypto/rand
			// 全程阻塞，引擎连数据库都超时（见 init 脚本日志）。
			"console=hvc0 rdinit=/init random.trust_cpu=1",
		),
	)
	if err != nil {
		_ = consoleFile.Close()
		return fmt.Errorf("构造 Linux 引导配置失败: %w", err)
	}

	// 3. 设备清单：NAT 网络 + 熵设备 + vsock + 串口。
	//
	// NAT 网络：VM 可访问外网（宿主机网关），老版 macOS 上宿主机
	// 也能直连 VM IP；macOS 26+ 实测宿主侧不再组网，仅保留出网用途。
	// 熵设备：virtio-rng 把宿主机熵喂给 VM——无熵的 VM 里内核熵池
	// 初始化可达 10 秒，期间 getrandom 阻塞，引擎启动即超时。
	// vsock：宿主机与 VM 引擎的主通道（虚拟机监控器直连，不经 IP）。
	// 串口：VM 内 init 脚本输出 XREPO_VM_READY，宿主机从串口日志解析。
	networkDevice, err := vz.NewVirtioNetworkDeviceConfiguration(
		&vz.NATNetworkDeviceAttachment{})
	if err != nil {
		_ = consoleFile.Close()
		return fmt.Errorf("配置 NAT 网络失败: %w", err)
	}

	entropyDevice, err := vz.NewVirtioEntropyDeviceConfiguration()
	if err != nil {
		_ = consoleFile.Close()
		return fmt.Errorf("配置熵设备失败: %w", err)
	}

	socketDevice, err := vz.NewVirtioSocketDeviceConfiguration()
	if err != nil {
		_ = consoleFile.Close()
		return fmt.Errorf("配置 vsock 设备失败: %w", err)
	}

	consoleDevice, err := vz.NewVirtioConsoleDeviceConfiguration()
	if err != nil {
		_ = consoleFile.Close()
		return fmt.Errorf("配置控制台失败: %w", err)
	}

	// 串口附件：stdout 写入日志文件。
	// 读端必须给真实句柄（传 nil 会 Bad file descriptor），
	// 用 /dev/null 占位——我们不从 VM 读串口，只写日志。
	nullFile, nullErr := os.OpenFile(os.DevNull, os.O_RDONLY, 0)
	if nullErr != nil {
		_ = consoleFile.Close()
		return fmt.Errorf("打开 %s 失败: %w", os.DevNull, nullErr)
	}
	serialAttachment, err := vz.NewFileHandleSerialPortAttachment(nullFile, consoleFile)
	if err != nil {
		_ = consoleFile.Close()
		return fmt.Errorf("配置串口附件失败: %w", err)
	}
	consolePort, err := vz.NewVirtioConsolePortConfiguration(
		vz.WithVirtioConsolePortConfigurationAttachment(serialAttachment),
		vz.WithVirtioConsolePortConfigurationIsConsole(true),
	)
	if err != nil {
		_ = consoleFile.Close()
		return fmt.Errorf("配置串口端口失败: %w", err)
	}
	consoleDevice.SetVirtioConsolePortConfiguration(0, consolePort)

	// vCPU 保守默认避免抢占宿主机；2GB 内存足够跑 busybox 级容器。
	// 设备通过 Set* 方法挂接（框架的配置模型是"构造后逐类挂接"）。
	config, err := vz.NewVirtualMachineConfiguration(
		bootLoader,
		2,
		uint64(2)*1024*1024*1024,
	)
	if err != nil {
		_ = consoleFile.Close()
		return fmt.Errorf("构造 VM 配置失败: %w", err)
	}
	config.SetNetworkDevicesVirtualMachineConfiguration(
		[]*vz.VirtioNetworkDeviceConfiguration{networkDevice})
	config.SetEntropyDevicesVirtualMachineConfiguration(
		[]*vz.VirtioEntropyDeviceConfiguration{entropyDevice})
	config.SetSocketDevicesVirtualMachineConfiguration(
		[]vz.SocketDeviceConfiguration{socketDevice})
	config.SetConsoleDevicesVirtualMachineConfiguration(
		[]vz.ConsoleDeviceConfiguration{consoleDevice})

	validated, err := config.Validate()
	if err != nil {
		_ = consoleFile.Close()
		return fmt.Errorf("VM 配置校验失败: %w", err)
	}
	if !validated {
		_ = consoleFile.Close()
		return fmt.Errorf("VM 配置无效（CPU/内存参数可能超出框架限制）")
	}

	vm, err := vz.NewVirtualMachine(config)
	if err != nil {
		_ = consoleFile.Close()
		return fmt.Errorf("创建 VM 实例失败: %w", err)
	}

	if err := vm.Start(); err != nil {
		_ = consoleFile.Close()
		return fmt.Errorf("启动 VM 失败: %w", err)
	}

	m.vm = vm
	m.running = true
	m.consoleFile = consoleFile
	// vsock 设备在 VM 创建后才能取到，驱动靠它拨号 VM 内引擎。
	if devices := vm.SocketDevices(); len(devices) > 0 {
		m.socketDevice = devices[0]
	}

	// 4. 等待 VM 内引擎就绪。
	if err := m.waitReady(ctx); err != nil {
		return err
	}
	return nil
}

// waitReady 监听串口日志，等待 VM 内引擎通告就绪。
//
// 两种提前失败（不必等满超时）：串口出现 NOT_READY 通告
// （init 已判定引擎起不来并打印了引擎日志），或整体超时。
func (m *Manager) waitReady(ctx context.Context) error {
	deadline := time.Now().Add(90 * time.Second)

	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		if notReady := m.readFailureMark(); notReady != "" {
			return fmt.Errorf("VM 引擎启动失败（%s）。串口日志尾部:\n%s", notReady, m.consoleTail())
		}

		ip, port, ready := m.readReadyMark()
		if ready {
			m.vmIP = ip
			m.vmPort = port
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}

	return fmt.Errorf("等待 VM 引擎就绪超时（90 秒）。串口日志尾部:\n%s",
		m.consoleTail())
}

// readFailureMark 检测串口日志中的失败通告，返回原因（未失败返回空）。
func (m *Manager) readFailureMark() string {
	file, err := os.Open(m.consolePath)
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()

	scanner := bufio.NewScanner(file)
	const maxLine = 1024 * 1024
	scanner.Buffer(make([]byte, 0, 64*1024), maxLine)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case strings.HasPrefix(line, "XREPO_VM_ENGINE_CRASH"):
			return "引擎进程退出，详见下方引擎日志"
		case strings.HasPrefix(line, "XREPO_VM_NOT_READY"):
			return "init 等待引擎就绪失败"
		}
	}
	return ""
}

// readReadyMark 从串口日志解析就绪通告。
//
// 通告格式：XREPO_VM_READY <ip> <port>。IP 做格式校验——
// VM 侧取不到 IP 时会输出占位值，此前不校验导致把端口当成了 IP
// （拼出 http://8190:8190 这种地址）。校验不过按「未就绪」继续等。
func (m *Manager) readReadyMark() (string, int, bool) {
	file, err := os.Open(m.consolePath)
	if err != nil {
		return "", 0, false
	}
	defer func() { _ = file.Close() }()

	scanner := bufio.NewScanner(file)
	const maxLine = 1024 * 1024
	scanner.Buffer(make([]byte, 0, 64*1024), maxLine)

	result := struct {
		ip    string
		port  int
		ready bool
	}{port: m.vmPort}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "XREPO_VM_READY ") {
			fields := strings.Fields(line)
			if len(fields) < 3 {
				continue
			}
			// 就绪判定只看引擎健康（init 已做 healthz 才通告）；
			// IP 仅作记录：macOS 26+ 上 VM 可能没有宿主可达的 IP，
			// 此时驱动走 vsock 通道，IP 无效不影响就绪。
			result.ready = true
			if ip := net.ParseIP(fields[1]); ip != nil && !ip.IsUnspecified() {
				result.ip = fields[1]
			}
		}
	}
	return result.ip, result.port, result.ready
}

// consoleTail 返回串口日志尾部（错误排查用）。
func (m *Manager) consoleTail() string {
	file, err := os.Open(m.consolePath)
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()

	const window = 4096
	info, err := file.Stat()
	if err != nil {
		return ""
	}
	offset := info.Size() - window
	if offset < 0 {
		offset = 0
	}
	if _, err := file.Seek(offset, 0); err != nil {
		return ""
	}

	content, err := io.ReadAll(file)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(content), "\n")
	if len(lines) > 10 {
		lines = lines[len(lines)-10:]
	}
	return strings.Join(lines, "\n")
}

// PrepareAssets 确保启动 VM 所需资产就绪（幂等）。
//
// 密钥传入 agentToken：VM 内引擎用它签发令牌，宿主机驱动
// 凭同一值登录 VM 引擎，两端一致才通得了鉴权。
func (m *Manager) PrepareAssets(ctx context.Context) (bool, error) {
	if err := PrepareAssets(ctx, m.dataDir, m.agentToken, nil); err != nil {
		return false, err
	}
	return true, nil
}

// AgentURL 返回 VM 内引擎的 API 地址（IP 通道）。
//
// macOS 26+ 的 vmnet NAT 不再提供宿主侧组网，此时返回空串——
// 驱动会改走 vsock 通道（见 DialVsock）。
func (m *Manager) AgentURL() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.vmIP == "" {
		return ""
	}
	return fmt.Sprintf("http://%s:%d", m.vmIP, m.vmPort)
}

// DialVsock 连接 VM 内引擎的 vsock 服务端口。
//
// 这是宿主机与 VM 的主通道：虚拟机监控器直连，不依赖 IP/DHCP/
// 网段，任何 macOS 版本都可用。返回的连接实现 net.Conn，
// 可直接作为 HTTP 传输层。
func (m *Manager) DialVsock(port uint32) (net.Conn, error) {
	m.mu.Lock()
	device := m.socketDevice
	m.mu.Unlock()
	if device == nil {
		return nil, fmt.Errorf("VM 未就绪或未配置 vsock 设备")
	}
	return device.Connect(port)
}

// HasVsock 返回 VM 是否具备 vsock 通道。
func (m *Manager) HasVsock() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.socketDevice != nil
}

// AgentToken 返回 VM 内引擎访问令牌。
func (m *Manager) AgentToken() string {
	return m.agentToken
}

// AgentPort 返回 VM 内引擎的服务端口（TCP 与 vsock 同号）。
func (m *Manager) AgentPort() int {
	return m.vmPort
}

// Running 判断 VM 是否已就绪。
//
// 两种就绪形态：有宿主可达 IP（老版 macOS，TCP 通道），
// 或仅有 vsock 通道（macOS 26+，无 IP 组网）。任一可用即可服务。
func (m *Manager) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running && (m.vmIP != "" || m.socketDevice != nil)
}

// Stop 停止 VM。
func (m *Manager) Stop(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.vm == nil {
		return nil
	}

	// 优先优雅停止（相当于 VM 内 ACPI 关机），超时后强制。
	if m.vm.CanRequestStop() {
		stopped, err := m.vm.RequestStop()
		if err == nil && stopped {
			deadline := time.Now().Add(20 * time.Second)
			for time.Now().Before(deadline) {
				if m.vm.State() == vz.VirtualMachineStateStopped {
					break
				}
				select {
				case <-ctx.Done():
				case <-time.After(200 * time.Millisecond):
				}
			}
		}
	}

	if m.vm.State() != vz.VirtualMachineStateStopped {
		_ = m.vm.Stop()
	}

	if m.consoleFile != nil {
		_ = m.consoleFile.Close()
		m.consoleFile = nil
	}
	m.vm = nil
	m.running = false
	m.vmIP = ""
	return nil
}

// 确保导入仍被使用（initramfs 构建需要）。
var _ = exec.Command

// checkVirtualizationEntitlement 预检进程是否持有虚拟化权限。
//
// 实现说明：codesign -d 输出中包含 entitlement 键名即视为持有
// （值恒为 true，无需解析结构）。非 darwin 或 codesign 不可用时
// 跳过（交由框架报错兜底）。
func checkVirtualizationEntitlement() error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	execPath, err := os.Executable()
	if err != nil {
		return nil
	}
	out, err := exec.Command("codesign", "-d", "--entitlements", "-", execPath).CombinedOutput()
	if err == nil && strings.Contains(string(out), "com.apple.security.virtualization") {
		return nil
	}
	return fmt.Errorf(
		"当前二进制缺少虚拟化权限（com.apple.security.virtualization），无法启动 VM。\n" +
			"修复：codesign --force --sign - --entitlements scripts/xrepo.entitlements <本二进制路径>\n" +
			"（scripts/build.sh 构建 darwin 产物时已自动处理；手工 go build 后需手动执行一次）")
}
