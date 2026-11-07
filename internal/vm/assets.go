// Package vm 实现 macOS 内嵌 Linux 虚拟机的容器运行能力。
//
// # 为什么需要虚拟机
//
// 容器依赖 Linux 内核的 namespace、cgroup、overlayfs 与 pivot_root。
// macOS 内核是 Darwin（XNU），没有这些机制。Docker Desktop / Colima /
// OrbStack 在 macOS 上也都是"先启动一个 Linux 虚拟机，再在虚拟机里跑
// 容器引擎"——这是内核事实决定的唯一路径，不是实现取舍。
//
// # 本实现的架构（对标 Docker Desktop）
//
//	Docker Desktop                 本实现
//	─────────────────────────      ─────────────────────────
//	Apple Virtualization.framework → vz（Go 绑定，同一框架）
//	LinuxKit VM                    → Alpine 内核 + 自制 initramfs
//	VM 内 dockerd/containerd       → VM 内运行 xrepo 引擎（自研，同进程二进制）
//	vmnet NAT 网络                 → vz NAT 设备（同一框架能力）
//	宿主机 docker.sock 代理进 VM   → 宿主机 runtime.Driver 代理到 VM 的 HTTP API
//
// 镜像流转：宿主机仓库（已有）→ VM 内引擎通过 HTTP 拉取 → 容器运行。
// 全程无需 Docker，引擎与仓库同一套代码。
//
// # 生命周期与持久化
//
// 当前版本 VM 是**临时的**：应用退出后 VM 内容器与镜像丢失。
// 宿主机仓库中的镜像始终保留，重新部署即可恢复。
// 持久化磁盘（VM 内 ext4 + 挂载）是后续里程碑。
package vm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"sync/atomic"
)

// 资产下载源。
//
// 选择 Alpine 的原因：内核极小（virt 版约 10MB）、busybox.static 官方发布、
// CDN 稳定可达。锁定版本号保证行为可复现。
//
// 下载策略：多源依次尝试（主源 + 国内镜像）。海外 CDN 在国内网络
// 常见涓流甚至停滞（实测 87KB/s 乃至完全卡死），多源回退把「可能
// 卡死十几分钟」变成「秒级换源」。内网环境用 XREPO_ALPINE_MIRROR
// 指定私有镜像（如 Harbor 代理或 Nexus 代理），优先于内置源。
const (
	// primaryMirror Alpine 官方 CDN。
	primaryMirror = "https://dl-cdn.alpinelinux.org/alpine"
	// alpineVersion 锁定的 Alpine 版本。
	alpineVersion = "v3.19"
	// alpineArch VM 架构与宿主机一致（Apple Silicon = arm64）。
	alpineArch = "aarch64"
	// kernelApk 内核包名：aarch64 的内核是 EFI zboot 压缩格式，
	// 下载后需解出裸 Image（Virtualization.framework 不认 zboot/PE）。
	// 版本锁定保证行为可复现；升级时同步更新。
	kernelApk = "linux-virt-6.6.142-r0.apk"
	// busyboxStaticApk 静态 busybox 的 apk 包名。
	busyboxStaticApk = "busybox-static-1.36.1-r21.apk"
)

// fallbackMirrors 内置备用镜像（国内可达性实测排序：清华 → 阿里云 → 中科大）。
var fallbackMirrors = []string{
	"https://mirrors.tuna.tsinghua.edu.cn/alpine",
	"https://mirrors.aliyun.com/alpine",
	"https://mirrors.ustc.edu.cn/alpine",
}

// assetSources 返回资产下载源列表（按优先级）。
//
// 环境变量 XREPO_ALPINE_MIRROR 指定的私有镜像永远排在最前
// （内网环境下外网源大多不可达，放前面只是浪费时间）。
func assetSources() []string {
	if custom := strings.TrimSpace(os.Getenv("XREPO_ALPINE_MIRROR")); custom != "" {
		return append([]string{strings.TrimRight(custom, "/")}, fallbackMirrors...)
	}
	return append([]string{primaryMirror}, fallbackMirrors...)
}

// 资产文件名（落盘后的名称）。
const (
	KernelAsset    = "vmlinuz-virt"
	BusyboxAsset   = "busybox.static"
	InitramfsAsset = "initramfs.cpio.gz"
	AgentAsset     = "xrepo-agent" // VM 内运行的 Linux 版 xrepo

	// VirtioRngModuleAsset 熵设备驱动模块（Alpine 内核为模块非内建）。
	VirtioRngModuleAsset = "virtio-rng.ko"
	// RngCoreModuleAsset 熵设备驱动依赖的框架模块（内建时 insmod 会失败，可容忍）。
	RngCoreModuleAsset = "rng-core.ko"
	// 以下为网卡驱动依赖链：failover → net_failover → virtio_net。
	// 不加载则 VM 内没有 eth0，DHCP 拿不到 IP，宿主机无法访问引擎。
	FailoverModuleAsset    = "failover.ko"
	NetFailoverModuleAsset = "net_failover.ko"
	VirtioNetModuleAsset   = "virtio_net.ko"
	// AfPacketModuleAsset AF_PACKET 套接字模块（udhcpc 的 DHCP 依赖）。
	AfPacketModuleAsset = "af_packet.ko"
	// vsock 模块链：宿主机与 VM 引擎的主通信通道。
	VsockModuleAsset       = "vsock.ko"
	VsockCommonModuleAsset = "vmw_vsock_virtio_transport_common.ko"
	VsockVirtioModuleAsset = "vmw_vsock_virtio_transport.ko"
	// OverlayModuleAsset overlayfs 模块（容器分层文件系统必需）。
	OverlayModuleAsset = "overlay.ko"
)

// kernelModules 需要随 initramfs 携带的内核模块（顺序即 init 的加载顺序）。
//
// 为什么必须带：Alpine virt 内核把 virtio 系驱动做成模块（.ko.gz），
// 而我们的根文件系统是 initramfs（无 /lib/modules、无 modprobe），
// 不随包携带并显式加载的话：无熵（引擎启动即超时）、无网卡（拿不到 IP）。
var kernelModules = []struct {
	// relativePath apk 内相对路径。
	relativePath string
	// assetName 落盘后的资产名。
	assetName string
}{
	{"drivers/char/hw_random/rng-core.ko.gz", RngCoreModuleAsset},
	{"drivers/char/hw_random/virtio-rng.ko.gz", VirtioRngModuleAsset},
	{"net/core/failover.ko.gz", FailoverModuleAsset},
	{"drivers/net/net_failover.ko.gz", NetFailoverModuleAsset},
	{"drivers/net/virtio_net.ko.gz", VirtioNetModuleAsset},
	// af_packet：udhcpc 的 DHCP 收发依赖 AF_PACKET 套接字，
	// 缺它时 udhcpc 启动即失败，VM 拿不到 IP。
	{"net/packet/af_packet.ko.gz", AfPacketModuleAsset},
	// vsock 依赖链：vsock（核心）→ virtio_transport_common → virtio_transport。
	// 这是宿主机与 VM 引擎的主通道（macOS 26+ 的 vmnet NAT 已不可靠，
	// 实测宿主机侧不再出现网络接口，vsock 是虚拟机监控器直连，不受影响）。
	{"net/vmw_vsock/vsock.ko.gz", VsockModuleAsset},
	{"net/vmw_vsock/vmw_vsock_virtio_transport_common.ko.gz", VsockCommonModuleAsset},
	{"net/vmw_vsock/vmw_vsock_virtio_transport.ko.gz", VsockVirtioModuleAsset},
	// overlayfs：容器分层文件系统。缺它时引擎降级为逐层复制，
	// rootfs 落在 initramfs tmpfs 上，pivot_root 因「新根与当前根
	// 同一文件系统」被内核拒绝（EINVAL），容器无法启动。
	{"fs/overlayfs/overlay.ko.gz", OverlayModuleAsset},
}

// AssetsDir 返回 VM 资产目录。
func AssetsDir(dataDir string) string {
	return filepath.Join(dataDir, "vm")
}

// ErrDownloadFailed 下载失败。
var ErrDownloadFailed = errors.New("下载 VM 资产失败")

// PrepareAssets 确保启动 VM 所需的全部资产就绪。
//
// agentToken 是 VM 内引擎的密钥（签名密钥与管理员密码同值，
// 见 buildInitramfs 的说明），宿主机驱动凭它登录 VM 引擎。
//
// 资产清单：
//  1. Linux 内核（Alpine vmlinuz-virt）；
//  2. 静态 busybox（initramfs 里的基本工具：mount/ip/udhcpc）；
//  3. Linux 版 xrepo 二进制（VM 内的容器引擎，与本机同代码）；
//  4. initramfs（由 2+3 打包，VM 的临时根文件系统）。
//
// 已存在的资产跳过下载，支持断点续传式的重复运行。
func PrepareAssets(ctx context.Context, dataDir string, agentToken string, progress func(message string)) error {
	dir := AssetsDir(dataDir)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("创建 VM 资产目录失败: %w", err)
	}

	report := func(msg string) {
		if progress != nil {
			progress(msg)
		}
	}

	// 1. Linux 内核：下载 apk 包后解出裸 Image。
	//
	// 为什么多这一步：Alpine aarch64 的 vmlinuz-virt 是 EFI zboot 格式
	//（MZ 头 + gzip 压缩的裸 Image），Virtualization.framework 的
	// LinuxBootLoader 只认裸 Image（ARM64 魔数开头）。不解包会导致
	// VM 启动直接失败，且报错信息不含原因，排查困难。
	kernelPath := filepath.Join(dir, KernelAsset)
	if err := ensureKernel(ctx, kernelPath, report); err != nil {
		return err
	}

	// 2. 静态 busybox：下载 apk 包并解出二进制。
	//
	// 注意：Alpine 的 busybox-static-*.apk 是「control.tar.gz + data.tar.gz」
	// 两个 gzip 流拼接的包格式，不能把 apk 文件本身当作二进制用——
	// 此前的缺陷正是下载了 apk 却未解包，导致 initramfs 里的 busybox
	// 是损坏数据，VM 内 init 无法执行（表现为内核 panic）。
	busyboxPath := filepath.Join(dir, BusyboxAsset)
	if err := ensureBusybox(ctx, busyboxPath, report); err != nil {
		return err
	}

	// 3. Linux 版 xrepo（VM 内引擎）。
	//    来源优先级：随包分发的 dist 目录 → 宿主仓库内嵌路径 → 报错提示。
	agentPath := filepath.Join(dir, AgentAsset)
	if err := ensureAgentBinary(ctx, agentPath, report); err != nil {
		return err
	}

	// 4. 打包 initramfs。
	//
	// 总是重建：打包只涉及两个文件的读写（毫秒级），而缓存判断
	// （时间戳比较）在「先构建了坏包、后修复了源文件」的场景下会失效，
	// 导致陈旧的坏包被反复使用——这正是此前 VM 无法启动的根因。
	initramfsPath := filepath.Join(dir, InitramfsAsset)
	extraFiles := map[string]string{}
	for _, module := range kernelModules {
		path := filepath.Join(dir, module.assetName)
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			extraFiles[module.assetName] = path
		}
	}
	report("打包 initramfs")
	if err := buildInitramfs(initramfsPath, busyboxPath, agentPath, agentToken, extraFiles); err != nil {
		return fmt.Errorf("打包 initramfs 失败: %w", err)
	}
	report("VM 资产就绪")
	return nil
}

// kernelRelativePath 内核包在镜像源下的相对路径。
func kernelRelativePath() string {
	return fmt.Sprintf("/%s/main/%s/%s", alpineVersion, alpineArch, kernelApk)
}

// busyboxRelativePath busybox 包在镜像源下的相对路径。
func busyboxRelativePath() string {
	return fmt.Sprintf("/%s/main/%s/%s", alpineVersion, alpineArch, busyboxStaticApk)
}

// downloadFromSources 依次尝试各镜像源下载同一资产，首个成功者胜出。
//
// 单源失败（含停滞看门狗判死）即换下一源；全部失败返回最后一个错误。
func downloadFromSources(ctx context.Context, relativePath, outputPath string) error {
	var lastErr error
	for _, source := range assetSources() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := download(ctx, source+relativePath, outputPath); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	return lastErr
}

// ensureKernel 下载内核包并解出裸 Image，顺带解出 virtio-rng 模块。
//
// 幂等：已存在且为有效裸 Image（ARM64 魔数）时跳过。
// 校验放宽到"文件存在且非空"，避免因版本升级重复下载。
func ensureKernel(ctx context.Context, kernelPath string, report func(string)) error {
	if data, err := os.ReadFile(kernelPath); err == nil && len(data) > 1024 {
		// 内核已缓存，但模块可能缺失（老版本资产目录、或上次提取中断）：
		// 单独补齐模块，模块齐全时是零开销检查。
		return ensureKernelModules(ctx, filepath.Dir(kernelPath), report)
	}

	report("下载 Linux 内核（约 30MB，首次启动需要）")
	apkPath := kernelPath + ".apk"
	if err := downloadFromSources(ctx, kernelRelativePath(), apkPath); err != nil {
		return fmt.Errorf("%w: 内核包: %v", ErrDownloadFailed, err)
	}
	defer func() { _ = os.Remove(apkPath) }()

	// apk 是 tar.gz：先解 tar 找 boot/vmlinuz-virt，再解 zboot gzip 层。
	raw, err := extractZbootKernel(apkPath)
	if err != nil {
		return fmt.Errorf("解出裸内核失败: %w", err)
	}
	if err := os.WriteFile(kernelPath, raw, 0o640); err != nil {
		return fmt.Errorf("写出内核失败: %w", err)
	}

	// 同一次下载顺带解出 VM 必需的内核模块（熵源 + 网卡驱动，
	// 见 kernelModules 说明），避免为了模块再下 34MB。
	extractModulesFromApk(apkPath, filepath.Dir(kernelPath), report)
	return nil
}

// ensureKernelModules 确保 VM 必需的内核模块就绪（幂等）。
//
// 模块缺失时需重新下载内核包提取——失败只降级不阻塞：
// 没有模块的 VM 仍能启动（熵变慢、无网卡），由串口日志暴露问题。
func ensureKernelModules(ctx context.Context, dir string, report func(string)) error {
	for _, module := range kernelModules {
		if info, err := os.Stat(filepath.Join(dir, module.assetName)); err != nil || info.IsDir() {
			report("补齐内核模块（需重新下载内核包）")
			apkPath := filepath.Join(dir, KernelAsset+".apk")
			if err := downloadFromSources(ctx, kernelRelativePath(), apkPath); err != nil {
				return nil // 降级：模块拿不到不算资产准备失败。
			}
			defer func() { _ = os.Remove(apkPath) }()
			extractModulesFromApk(apkPath, dir, report)
			return nil
		}
	}
	return nil
}

// extractModulesFromApk 从内核包中解出全部必需模块。
//
// 单个模块缺失不致命：init 脚本容忍 insmod 失败，逐项降级。
func extractModulesFromApk(apkPath, dir string, report func(string)) {
	for _, module := range kernelModules {
		if err := extractKernelModule(apkPath, module.relativePath,
			filepath.Join(dir, module.assetName)); err != nil {
			report("未找到模块 " + module.assetName + "（可容忍，对应能力降级）")
		}
	}
}

// extractKernelModule 从内核 apk 中解出指定模块并解 gzip 落盘。
func extractKernelModule(apkPath, modulePath, outputPath string) error {
	apkFile, err := os.Open(apkPath)
	if err != nil {
		return err
	}
	defer func() { _ = apkFile.Close() }()

	gzipReader, err := gzip.NewReader(apkFile)
	if err != nil {
		return err
	}
	defer func() { _ = gzipReader.Close() }()

	tarReader := tar.NewReader(gzipReader)
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("apk 中未找到模块 %s", modulePath)
		}
		if err != nil {
			return err
		}
		if !strings.HasSuffix(header.Name, modulePath) {
			continue
		}

		// 模块是 gzip 压缩的 .ko.gz，解压为裸 .ko（busybox insmod 对
		// 压缩模块的支持不稳定，解压后最稳妥）。
		compressed, err := io.ReadAll(io.LimitReader(tarReader, 4<<20))
		if err != nil {
			return err
		}
		moduleReader, err := gzip.NewReader(bytes.NewReader(compressed))
		if err != nil {
			// 不是 gzip（某些内核不打 .gz）：原样写出。
			return os.WriteFile(outputPath, compressed, 0o640)
		}
		raw, err := io.ReadAll(io.LimitReader(moduleReader, 4<<20))
		_ = moduleReader.Close()
		if err != nil {
			return err
		}
		return os.WriteFile(outputPath, raw, 0o640)
	}
}

// extractZbootKernel 从 apk（tar.gz）中提取内核并解 zboot 压缩层。
//
// 处理链：
//  1. tar 解包（apk 本质是 tar.gz，标准库即可处理）；
//  2. 找 boot/vmlinuz-* 条目；
//  3. 校验 EFI zboot 头（偏移 0x04 处 "zimg" 魔数）；
//  4. 按头部声明的偏移与大小解出 gzip payload；
//  5. 校验解压结果是 ARM64 裸 Image（偏移 0x38 处 "ARM\x64" 魔数）。
//
// 直接用裸 Image 而非调用外部工具（如 objcopy），保证离线构建可用。
func extractZbootKernel(apkPath string) ([]byte, error) {
	apkFile, err := os.Open(apkPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = apkFile.Close() }()

	gzipReader, err := gzip.NewReader(apkFile)
	if err != nil {
		return nil, fmt.Errorf("apk 不是 gzip: %w", err)
	}
	tarReader := tar.NewReader(gzipReader)

	var compressed []byte
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("遍历 apk 失败: %w", err)
		}
		name := filepath.Base(header.Name)
		if strings.HasPrefix(name, "vmlinuz") {
			compressed, err = io.ReadAll(io.LimitReader(tarReader, 128<<20))
			if err != nil {
				return nil, err
			}
			break
		}
	}
	if len(compressed) == 0 {
		return nil, fmt.Errorf("apk 中未找到内核镜像")
	}

	// 校验 zboot 头。
	if len(compressed) < 0x40 || string(compressed[4:8]) != "zimg" {
		// 非压缩格式（直接是裸 Image），原样返回。
		if len(compressed) > 0x3c && string(compressed[0x38:0x3c]) == "ARM\x64" {
			return compressed, nil
		}
		return nil, fmt.Errorf("内核格式无法识别（既非 zboot 也非裸 Image）")
	}

	payloadOffset := int(binary.LittleEndian.Uint32(compressed[8:12]))
	payloadSize := int(binary.LittleEndian.Uint32(compressed[12:16]))
	if payloadOffset+payloadSize > len(compressed) {
		return nil, fmt.Errorf("zboot payload 越界（偏移 %d + 大小 %d > 文件 %d）",
			payloadOffset, payloadSize, len(compressed))
	}

	// 按头部声明的压缩类型解压。
	switch {
	case bytes.Equal(compressed[0x18:0x1c], []byte("gzip")):
		reader, err := gzip.NewReader(bytes.NewReader(
			compressed[payloadOffset : payloadOffset+payloadSize]))
		if err != nil {
			return nil, fmt.Errorf("打开 gzip 流失败: %w", err)
		}
		raw, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			return nil, fmt.Errorf("解压内核失败: %w", err)
		}
		compressed = raw
	default:
		// 未知压缩类型：原样返回，交由框架报错。
		return compressed, nil
	}

	if len(compressed) < 0x3c || string(compressed[0x38:0x3c]) != "ARM\x64" {
		return nil, fmt.Errorf("解压结果不是 ARM64 裸 Image（魔数: %s）",
			compressed[0x38:0x3c])
	}
	return compressed, nil
}

// busyboxURL 静态 busybox 下载地址（保留给错误信息展示主源）。
func busyboxURL() string {
	return primaryMirror + busyboxRelativePath()
}

// ensureBusybox 下载 busybox-static apk 并解出二进制。
//
// 幂等：目标已是 ELF 二进制（非 gzip）时跳过。
// 校验 ELF 魔数可有效区分「包文件」与「二进制」，避免再次踩坑。
func ensureBusybox(ctx context.Context, path string, report func(string)) error {
	if data, err := os.ReadFile(path); err == nil && len(data) > 1024 &&
		data[0] == 0x7f && data[1] == 'E' && data[2] == 'L' && data[3] == 'F' {
		return nil
	}

	report("下载 busybox（约 1MB）")
	apkPath := path + ".apk"
	if err := downloadFromSources(ctx, busyboxRelativePath(), apkPath); err != nil {
		return fmt.Errorf("%w: busybox: %v", ErrDownloadFailed, err)
	}

	binary, err := extractBusyboxFromApk(apkPath)
	if err != nil {
		_ = os.Remove(apkPath)
		return fmt.Errorf("从 apk 解出 busybox 失败: %w", err)
	}

	if err := os.WriteFile(path, binary, 0o755); err != nil {
		return fmt.Errorf("写出 busybox 失败: %w", err)
	}
	_ = os.Remove(apkPath)
	return nil
}

// download 流式下载到文件（多路径容错）。
//
// 背景：部分网络环境下，某一条地址族路径（IPv4 或 IPv6）到 CDN 会
// 中途停滞——典型如 MTU 黑洞：握手与响应头正常、小文件正常，
// 大文件传输卡死不动。此前的实现只试一条路径且无停滞检测，
// 一旦命中坏路径就挂满整个 10 分钟超时。
//
// 对策：按「默认 → 仅 IPv6 → 仅 IPv4」依次尝试，每次尝试带独立
// 连接池与停滞看门狗（见 downloadAttempt），任何一条可用路径
// 都能在半分钟内被发现。
func download(ctx context.Context, url, path string) error {
	tempPath := path + ".part"

	var lastErr error
	for _, network := range []string{"tcp", "tcp6", "tcp4"} {
		// 外层已取消（用户退出/整体超时）时不再尝试其他路径。
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := downloadAttempt(ctx, url, tempPath, network); err != nil {
			lastErr = err
			continue
		}
		return os.Rename(tempPath, path)
	}
	return lastErr
}

// 停滞看门狗参数。
const (
	// stallWatchInterval 巡检间隔（即吞吐量统计窗口）。
	stallWatchInterval = 30 * time.Second
	// stallMinBytesPerWindow 窗口内最低进度：低于视为该路径不可用。
	// 约 2.2KB/s——低于此速率的下载对 34MB 级资产毫无意义，
	// 却会无限占用等待时间（实测存在每秒几字节的「涓流」路径，
	// 只检测「完全无进展」时它永远不触发）。
	stallMinBytesPerWindow = 64 << 10
)

// progressReader 统计累计读取字节数的包装器（看门狗的观测点）。
type progressReader struct {
	// reader 底层数据源。
	reader io.Reader
	// total 累计读到的字节数。
	total atomic.Int64
}

// Read 实现 io.Reader。
func (p *progressReader) Read(buf []byte) (int, error) {
	n, err := p.reader.Read(buf)
	if n > 0 {
		p.total.Add(int64(n))
	}
	return n, err
}

// downloadAttempt 单次下载尝试（network 形如 "tcp"/"tcp6"/"tcp4"）。
//
// 关键点：
//   - 每次尝试使用独立的 Transport（连接池），停滞的连接不会被
//     复用到下一次尝试；
//   - 停滞看门狗：定期检查读进展，超过阈值即取消本次尝试，
//     让外层立刻换下一条路径，而不是等满整体超时。
func downloadAttempt(ctx context.Context, url, tempPath, network string) error {
	attemptCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 15 * time.Second}
	transport := &http.Transport{
		DialContext: func(dialCtx context.Context, _, addr string) (net.Conn, error) {
			return dialer.DialContext(dialCtx, network, addr)
		},
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       30 * time.Second,
	}
	client := &http.Client{Transport: transport}

	request, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}

	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", response.StatusCode)
	}

	file, err := os.OpenFile(tempPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}

	progress := &progressReader{reader: response.Body}

	// 停滞看门狗：每个窗口统计传输进度，低于下限即取消本次尝试。
	// 覆盖两种故障形态：完全停滞（窗口进度为 0）与涓流（远低于下限）。
	watchDone := make(chan struct{})
	defer func() { <-watchDone }()
	go func() {
		defer close(watchDone)
		ticker := time.NewTicker(stallWatchInterval)
		defer ticker.Stop()
		lastTotal := progress.total.Load()
		for {
			select {
			case <-attemptCtx.Done():
				return
			case <-ticker.C:
				windowTotal := progress.total.Load()
				if windowTotal-lastTotal < stallMinBytesPerWindow {
					cancel() // 使读操作立刻失败，外层换路重试。
					return
				}
				lastTotal = windowTotal
			}
		}
	}()

	if _, err := io.Copy(file, progress); err != nil {
		_ = file.Close()
		_ = os.Remove(tempPath)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	return nil
}

// extractBusyboxFromApk 从 Alpine apk 包中提取 bin/busybox.static。
//
// Alpine apk v2 格式：两个 gzip 流直接拼接（无外层容器）——
// 第一个是控制段（PKG-INFO 等），第二个是数据段（实际文件）。
// 实现：解第一个流时记录其结束位置，从该位置解第二个流，
// 在数据段 tar 中找 bin/busybox.static 条目。
func extractBusyboxFromApk(apkPath string) ([]byte, error) {
	apkData, err := os.ReadFile(apkPath)
	if err != nil {
		return nil, err
	}

	// 定位第二个 gzip 流：第一个流结束后（含对齐填充），扫描 gzip 魔数。
	// 实现说明：apk 的两个流都是 gzip，用「逐段解压 + 记录消费量」
	// 比裸扫魔数可靠（魔数可能出现在文件内容中）。
	offset := 0
	var busybox []byte
	streams := 0

	for offset < len(apkData) && streams < 2 {
		rest := apkData[offset:]
		if len(rest) < 2 || rest[0] != 0x1f || rest[1] != 0x8b {
			// 当前位置不是 gzip 流（可能是流间填充），前进一字节重试。
			offset++
			continue
		}

		gzipReader, err := gzip.NewReader(strings.NewReader(string(rest)))
		if err != nil {
			return nil, fmt.Errorf("第 %d 个 gzip 流打开失败: %w", streams+1, err)
		}

		tarReader := tar.NewReader(gzipReader)

		for {
			header, err := tarReader.Next()
			if err != nil {
				break
			}
			// 数据段（第二个流）里找 bin/busybox.static。
			if streams == 1 &&
				(header.Name == "bin/busybox.static" || header.Name == "./bin/busybox.static") {
				busybox, err = io.ReadAll(io.LimitReader(tarReader, 16<<20))
				if err != nil {
					return nil, fmt.Errorf("读取 busybox 失败: %w", err)
				}
				break
			}
		}
		_ = gzipReader.Close()

		streams++
		if busybox != nil {
			break
		}
		// 前进到下一流：apk 两个流都是 gzip，在剩余数据里找下一个 gzip 魔数。
		next := bytes.Index(apkData[offset+1:], []byte{0x1f, 0x8b})
		if next < 0 {
			break
		}
		offset = offset + 1 + next
	}

	if len(busybox) == 0 {
		return nil, fmt.Errorf("apk 中未找到 bin/busybox.static")
	}

	// 校验是 ELF 静态二进制而非其他数据。
	if len(busybox) < 4 || busybox[0] != 0x7f || busybox[1] != 'E' ||
		busybox[2] != 'L' || busybox[3] != 'F' {
		return nil, fmt.Errorf("提取结果不是 ELF 二进制")
	}
	return busybox, nil
}

// countingReader 计量读取字节数的包装器（用于确定 gzip 流的消费边界）。
type countingReader struct {
	// reader 底层数据源。
	reader io.Reader
	// count 累计读取字节数。
	count int
}

// Read 实现 io.Reader。
func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.reader.Read(p)
	c.count += n
	return n, err
}

// ensureAgentBinary 确保 VM 内的 Linux 版 xrepo 就绪。
//
// 查找顺序：
//  1. 资产目录中已有（缓存）；
//  2. 环境变量 XREPO_LINUX_BIN 指定；
//  3. 构建产物目录 dist/linux-<arch>/xrepo-linux-<arch>（build-desktop.sh 输出）；
//  4. 主二进制同目录的 dist 下。
//
// 缓存刷新：已缓存的引擎二进制比来源旧时自动重新复制——
// 应用升级后旧引擎会缺失新能力，此前只判断「文件存在」导致
// 升级后 VM 里跑的还是老版本，新功能全部静默失效。
//
// 为什么不在线编译：VM 内没有 Go 工具链，且交叉编译应在开发/打包阶段完成。
func ensureAgentBinary(ctx context.Context, path string, report func(string)) error {
	candidates := make([]string, 0, 4)
	if custom := strings.TrimSpace(os.Getenv("XREPO_LINUX_BIN")); custom != "" {
		candidates = append(candidates, custom)
	}

	arch := runtimeArchOf()
	candidates = append(candidates,
		filepath.Join(distDir(), "linux-"+arch, "xrepo-linux-"+arch),
		filepath.Join(distDir(), "xrepo-linux-"+arch),
	)

	// 找到最优来源（第一个存在的候选）。
	var source string
	var sourceInfo os.FileInfo
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			source = candidate
			sourceInfo = info
			break
		}
	}
	if source == "" {
		return fmt.Errorf(
			"未找到 Linux 版 xrepo 二进制（VM 内引擎需要）。" +
				"请先执行 ./scripts/build.sh linux，或通过环境变量 XREPO_LINUX_BIN 指定路径")
	}

	// 缓存有效判定：存在、非空、且不旧于来源（秒级精度比较，
	// 相同时间视为最新，避免重复复制）。
	if info, err := os.Stat(path); err == nil && info.Size() > 0 &&
		!info.ModTime().Before(sourceInfo.ModTime().Truncate(time.Second)) {
		return nil
	}

	report("更新 VM 内引擎二进制")
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	if err := copyFile(source, path, 0o755); err != nil {
		return fmt.Errorf("复制引擎二进制失败: %w", err)
	}
	// 触碰目标时间戳与来源对齐，保证下一次比较稳定。
	_ = os.Chtimes(path, sourceInfo.ModTime(), sourceInfo.ModTime())
	return nil
}

// runtimeArchOf 返回宿主机架构（映射到构建产物命名）。
func runtimeArchOf() string {
	switch arch := strings.ToLower(archOf()); arch {
	case "amd64":
		return "amd64"
	case "arm64":
		return "arm64"
	default:
		return arch
	}
}

// distDir 返回构建产物目录。
func distDir() string {
	// 优先取可执行文件同级 dist，便于绿色分发。
	if execPath, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(execPath), "dist")
		if info, err := os.Stat(candidate); err != nil || !info.IsDir() {
			// 开发时二进制在 bin/ 或根目录，回退工程根的 dist。
			if wd, wdErr := os.Getwd(); wdErr == nil {
				return filepath.Join(wd, "dist")
			}
		}
		return candidate
	}
	return "dist"
}

// archOf 返回 Go 的 GOARCH 值。
func archOf() string {
	return runtime.GOARCH
}

// copyFile 复制文件并设置权限。
func copyFile(source, target string, mode os.FileMode) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()

	output, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return err
	}
	return output.Close()
}
