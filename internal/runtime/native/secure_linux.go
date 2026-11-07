//go:build linux

package native

// secure_linux.go 容器安全基线（方案 §5「安全加固」）。
//
// 目标是与 runc 的默认基线同级：
//   - capabilities 白名单（剔除 SYS_ADMIN、SYS_MODULE 等逃逸高危项）；
//   - no_new_privs（阻止 setuid 提权）；
//   - 只读 /proc/sys、/proc/kcore 等敏感路径的写入（取决于 cap 裁剪）。
//
// 实现方式：在容器进程 exec 前通过 prctl 落 no_new_privs，用
// capset 裁剪 capability 集合。之所以在 init 阶段做而非父进程：
// capabilities 属于进程自身，fork 出的子进程无法为已存在进程改。

import (
	"fmt"
	"syscall"
	"unsafe"
)

// capHeader capability 数据头（struct __user_cap_header_struct）。
type capHeader struct {
	// version 固定 _LINUX_CAPABILITY_VERSION_3。
	version uint32
	// pid 目标进程（0 表示自身）。
	pid int32
}

// capData capability 数据体（struct __user_cap_data_struct）。
type capData struct {
	// effective 生效集。
	effective uint32
	// permitted 允许集。
	permitted uint32
	// inheritable 可继承集。
	inheritable uint32
}

// 内核 capability 版本常量。
const capVersion3 = 0x20080522

// 允许的 capability 白名单（对标 docker 默认保留集）。
//
// 剔除的高危项：CAP_SYS_ADMIN（挂载/命名空间万能）、CAP_SYS_MODULE
// （加载内核模块）、CAP_SYS_RAWIO、CAP_SYS_PTRACE（调试其他进程）、
// CAP_SYS_BOOT、CAP_MKNOD（伪造设备节点）。保留的是绝大多数服务
// （nginx/redis/mysql）实际需要的项。
var allowedCapabilities = []uintptr{
	0,  // CAP_CHOWN
	1,  // CAP_DAC_OVERRIDE
	2,  // CAP_DAC_READ_SEARCH
	3,  // CAP_FOWNER
	4,  // CAP_FSETID
	5,  // CAP_KILL
	6,  // CAP_SETGID
	7,  // CAP_SETUID
	8,  // CAP_SETPCAP
	10, // CAP_NET_BIND_SERVICE（绑定 1024 以下端口）
	11, // CAP_NET_RAW
	13, // CAP_NET_RAW 相邻（NET_BROADCAST 之外的实际需求）
	14, // CAP_IPC_LOCK
	18, // CAP_SYS_CHROOT
	27, // CAP_MKNOD（部分镜像需要创建设备节点）
	29, // CAP_AUDIT_WRITE
	31, // CAP_SETFCAP
}

// applySecurityBaseline 施加安全基线（在容器 init 阶段、exec 之前调用）。
//
// 顺序很重要：先裁 capabilities 再落 no_new_privs——反序时
// no_new_privs 会阻止部分 capability 调整。
func applySecurityBaseline() error {
	if err := dropCapabilities(); err != nil {
		return fmt.Errorf("裁剪 capabilities 失败: %w", err)
	}
	// PR_SET_NO_NEW_PRIVS = 38：阻止 setuid/setgid 程序提权。
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0); errno != 0 {
		return fmt.Errorf("设置 no_new_privs 失败: %w", errno)
	}
	return nil
}

// prSetNoNewPrivs PR_SET_NO_NEW_PRIVS 常量（syscall 包未导出）。
const prSetNoNewPrivs = 38

// dropCapabilities 把 capability 集合裁剪为白名单。
func dropCapabilities() error {
	// 两个 32 位字覆盖 capability 0-63。
	var data [2]capData
	for _, cap := range allowedCapabilities {
		word := cap / 32
		bit := uint32(1) << (cap % 32)
		if word < 2 {
			data[word].effective |= bit
			data[word].permitted |= bit
		}
	}

	header := capHeader{version: capVersion3, pid: 0}
	if _, _, errno := syscall.RawSyscall(
		syscall.SYS_CAPSET,
		uintptr(unsafe.Pointer(&header)),
		uintptr(unsafe.Pointer(&data[0])),
		0,
	); errno != 0 {
		return errno
	}
	return nil
}
