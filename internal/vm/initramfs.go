package vm

import (
	"compress/gzip"
	"fmt"
	"os"
	"strings"
)

// initScriptTemplate VM 内 init 脚本模板。
//
// 密钥由 buildInitramfs 在打包时注入（存于 initramfs 内，不落盘）。
// VM 内引擎使用独立账号（agent），通过 NAT 网络从宿主机仓库拉取镜像。
const initScriptTemplate = `#!/bin/busybox sh
# ---- 基础目录与文件系统 ----
# 挂载点目录必须先存在（initramfs 归档里不含它们时 mount 直接失败）。
busybox mkdir -p /proc /sys /dev /tmp /run /etc /var/lib/xrepo/storage /var/lib/xrepo/data
busybox mount -t proc proc /proc
busybox mount -t sysfs sysfs /sys
busybox mount -t devtmpfs devtmpfs /dev 2>/dev/null || busybox mdev -s
busybox mkdir -p /sys/fs/cgroup
busybox mount -t cgroup2 none /sys/fs/cgroup 2>/dev/null || echo "XREPO_DEBUG cgroup2 挂载失败"
busybox mkdir -p /dev/pts /dev/shm
busybox mount -t devpts devpts /dev/pts
busybox mount -t tmpfs tmpfs /dev/shm

# ---- 内核模块：熵源与网卡（Alpine 内核里均为模块而非内建）----
# 不加载的后果：无熵 → getrandom 阻塞约 10 秒 → 引擎初始化数据库
# 超时退出；无 virtio_net → 没有 eth0 → DHCP 失败 → 宿主机无法访问。
# 加载顺序即依赖顺序；模块缺失或已内建时 insmod 失败属预期，继续即可。
for module in /rng-core.ko /virtio-rng.ko /overlay.ko /failover.ko /net_failover.ko /virtio_net.ko /af_packet.ko /vsock.ko /vmw_vsock_virtio_transport_common.ko /vmw_vsock_virtio_transport.ko; do
  if ! busybox insmod "$module" 2>/dev/null; then
    echo "XREPO_DEBUG insmod $module 失败"
  fi
done

# ---- 解析内核命令行参数 ----
XREPO_VM_PORT="8190"
for param in $(busybox cat /proc/cmdline); do
  case "$param" in
    xrepo.port=*) XREPO_VM_PORT="${param#xrepo.port=}" ;;
  esac
done

# ---- 网络：NAT 网段内 DHCP，失败改静态兜底 ----
# VZ 共享网络（NAT）标准网段 192.168.64.0/24，宿主机恒占 .1。
# DHCP 是首选（避免多 VM 地址冲突），拿不到租约时静态取 .2 保证可用：
# 引擎只服务本机容器场景，这个取舍与 Docker Desktop 一致（其默认网段同样固定）。
busybox ip link set lo up 2>/dev/null
busybox ip link set eth0 up 2>/dev/null
if ! busybox udhcpc -i eth0 -s /usr/share/udhcpc/default.script -n -q -t 4 -T 2 >/tmp/udhcpc.log 2>&1; then
  echo "XREPO_DEBUG DHCP 失败（$(busybox tail -n 1 /tmp/udhcpc.log 2>/dev/null)），改用静态地址"
  busybox ip addr add 192.168.64.2/24 dev eth0 2>/dev/null
  busybox ip route add default via 192.168.64.1 2>/dev/null
fi

HOST_IP=$(busybox ip -4 addr show eth0 2>/dev/null | busybox awk '/inet /{split($2,a,"/");print a[1]}' | busybox head -n 1)

# ---- 引擎配置 ----
busybox mkdir -p /etc/xrepo
busybox cat > /etc/xrepo/config.yaml <<XCONF
server:
  host: 0.0.0.0
  port: ${XREPO_VM_PORT}
  vsockPort: ${XREPO_VM_PORT}
  registryHost: ${HOST_IP:-0.0.0.0}:${XREPO_VM_PORT}
database:
  path: /var/lib/xrepo/data/xrepo.db
storage:
  rootDir: /var/lib/xrepo/storage
auth:
  jwtSecret: __JWT_SECRET__
  adminUsername: agent
  adminPassword: __AGENT_PASSWORD__
  localNoAuth: false
runtime:
  driver: native
log:
  level: warn
  format: text
XCONF

# ---- 启动引擎 ----
# 日志直写串口控制台：宿主机可从 console.log 实时观察引擎行为。
/app/xrepo serve --config /etc/xrepo/config.yaml >/dev/console 2>&1 &
ENGINE_PID=$!

# ---- 等待引擎就绪 ----
ENGINE_OK=0
for i in $(busybox seq 1 60); do
  if busybox wget -q -O /dev/null "http://127.0.0.1:${XREPO_VM_PORT}/api/v1/healthz" 2>/dev/null; then
    ENGINE_OK=1
    break
  fi
  # 引擎进程已退出就没必要继续等：立刻把日志打到串口供宿主机诊断。
  if ! busybox kill -0 "$ENGINE_PID" 2>/dev/null; then
    echo "XREPO_VM_ENGINE_CRASH"
    break
  fi
  busybox sleep 1
done

# ---- 向宿主机通告就绪（IP 取不到时占位，宿主机经 vsock 通道访问引擎）----
if [ "$ENGINE_OK" = "1" ]; then
  echo "XREPO_VM_READY ${HOST_IP:-0.0.0.0} ${XREPO_VM_PORT}"
else
  echo "XREPO_VM_NOT_READY ${HOST_IP:-0.0.0.0} ${XREPO_VM_PORT}"
  busybox poweroff -f
  exit 0
fi

# PID 1 保持存活。
while busybox kill -0 "$ENGINE_PID" 2>/dev/null; do
  busybox sleep 2
done
echo "XREPO_VM_ENGINE_EXITED"
busybox poweroff -f
`

// dhcpScript udhcpc 的回调脚本（获取 IP 后配置接口与默认路由）。
const dhcpScript = `#!/bin/busybox sh
[ -n "$subnet" ] && busybox ifconfig $interface $ip netmask $subnet
[ -n "$router" ] && busybox ip route add default via $router 2>/dev/null
`

// buildInitramfs 打包 initramfs（gzip 压缩的 cpio newc 归档）。
//
// 实现说明：使用 fmt.Fprintf 直接写 newc 格式，与
// BuildMinimalInitramfsForTest 采用完全相同的写入逻辑——
// 该逻辑已在真实 Linux 内核上验证可正确解包并执行 /init。
// 此前用 newCpioWriter 结构体方案虽然 macOS cpio 工具能读取，
// 但内核拒绝解包（具体差异未定位），因此在内核验证过的
// 写入路径优先，不再使用该结构体。
//
// agentToken 同时充当两处密钥：
//   - jwtSecret：VM 内引擎的令牌签名密钥；
//   - agent 密码：宿主机驱动登录 VM 引擎换取 JWT 的凭证。
//     二者都只存在于 initramfs 内（宿主机 Manager 持有同一值），
//     密闭域一致，不需要区分。
//
// 内容：
//   - /init           启动脚本（busybox 解释）
//   - /bin/busybox    静态 busybox
//   - /app/xrepo      VM 内引擎（Linux 版 xrepo）
//   - /usr/share/udhcpc/default.script  DHCP 回调
//   - /<模块名>        额外内核模块（如熵设备驱动，extraFiles 指定）
func buildInitramfs(output, busyboxPath, agentPath, agentToken string, extraFiles map[string]string) error {
	busyboxContent, err := os.ReadFile(busyboxPath)
	if err != nil {
		return fmt.Errorf("读取 busybox 失败: %w", err)
	}
	agentContent, err := os.ReadFile(agentPath)
	if err != nil {
		return fmt.Errorf("读取引擎二进制失败: %w", err)
	}

	// 两个占位符都必须替换：此前只替换了 JWT 密钥，
	// 引擎管理员密码原样写成 "__AGENT_PASSWORD__"，宿主机无法登录。
	initScript := strings.ReplaceAll(initScriptTemplate, "__JWT_SECRET__", agentToken)
	initScript = strings.ReplaceAll(initScript, "__AGENT_PASSWORD__", agentToken)

	tempOutput := output + ".part"
	file, err := os.OpenFile(tempOutput, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	gzipWriter := gzip.NewWriter(file)

	// entryIno 条目序号计数器。
	entryIno := uint64(1)

	// writeEntry 写入一个 newc 条目。
	//
	// 格式与 BuildMinimalInitramfsForTest 一致（已在真实内核上验证）：
	//   110 字节头（"070701" + 13×8 位十六进制）+ 文件名\0 + 内容，
	//   各段按 4 字节对齐。
	writeEntry := func(name string, content []byte, mode int64) {
		fmt.Fprintf(gzipWriter, "070701")
		fmt.Fprintf(gzipWriter, "%08X", entryIno)
		fmt.Fprintf(gzipWriter, "%08X", mode)
		fmt.Fprintf(gzipWriter, "%08X", 0) // uid
		fmt.Fprintf(gzipWriter, "%08X", 0) // gid
		fmt.Fprintf(gzipWriter, "%08X", 1) // nlink
		fmt.Fprintf(gzipWriter, "%08X", 0) // mtime（固定值保证可复现）
		fmt.Fprintf(gzipWriter, "%08X", len(content))
		fmt.Fprintf(gzipWriter, "%08X", 0) // devmajor
		fmt.Fprintf(gzipWriter, "%08X", 0) // devminor
		fmt.Fprintf(gzipWriter, "%08X", 0) // rdevmajor
		fmt.Fprintf(gzipWriter, "%08X", 0) // rdevminor
		fmt.Fprintf(gzipWriter, "%08X", len(name)+1)
		fmt.Fprintf(gzipWriter, "%08X", 0) // check

		// 文件名与数据各自按 4 字节对齐（name 含 \0）。
		// 注意：填充长度必须一次算出——此前写成
		// `for (110+len(name))%4 != 0 { 写零 }`，循环条件是常量，
		// 条件为真时无限写零：initramfs 永远打不完（.part 无限膨胀），
		// 内核自然无法解包挂载（Kernel panic: Unable to mount root fs）。
		nameBytes := append([]byte(name), 0)
		gzipWriter.Write(nameBytes)
		namePad := (4 - (110+len(nameBytes))%4) % 4
		gzipWriter.Write(make([]byte, namePad))

		gzipWriter.Write(content)
		dataPad := (4 - len(content)%4) % 4
		gzipWriter.Write(make([]byte, dataPad))

		entryIno++
	}

	// 根目录条目必须存在：部分内核版本的解包器需要显式 "." 才继续。
	writeEntry(".", nil, 0o040755)
	writeEntry("bin", nil, 0o040755)
	writeEntry("bin/busybox", busyboxContent, 0o100755)
	writeEntry("app", nil, 0o040755)
	writeEntry("app/xrepo", agentContent, 0o100755)

	writeEntry("usr", nil, 0o040755)
	writeEntry("usr/share", nil, 0o040755)
	writeEntry("usr/share/udhcpc", nil, 0o040755)
	writeEntry("usr/share/udhcpc/default.script", []byte(dhcpScript), 0o100755)

	// 额外内核模块（存在才打包；init 脚本对缺失与加载失败都容忍）。
	for name, path := range extraFiles {
		content, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		writeEntry(name, content, 0o100644)
	}

	writeEntry("init", []byte(initScript), 0o100755)

	// TRAILER：结束标记（各字段全零——非零 ino 实测导致内核拒绝整个归档）。
	fmt.Fprintf(gzipWriter, "070701")
	for i := 0; i < 13; i++ {
		fmt.Fprintf(gzipWriter, "00000000")
	}
	fmt.Fprintf(gzipWriter, "TRAILER!!!\x00")

	if err := gzipWriter.Close(); err != nil {
		return fmt.Errorf("关闭 gzip 失败: %w", err)
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(tempOutput, output)
}
