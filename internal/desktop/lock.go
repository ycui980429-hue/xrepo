package desktop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// lockFile 单实例锁文件名。
const lockFile = "xrepo-desktop.lock"

// Lock 单实例锁。
//
// 用途：桌面应用重复启动会导致两个进程争抢同一端口与 SQLite 文件，
// 表现为莫名其妙的启动失败。用文件锁明确拒绝第二次启动并提示用户。
//
// 实现说明：不使用 syscall flock（跨平台行为差异大），
// 而是写入 PID 并校验该进程是否存活；进程崩溃留下的陈旧锁会被自动接管。
type Lock struct {
	// path 锁文件路径。
	path string
	// held 是否持有锁。
	held bool
}

// AcquireLock 尝试获取单实例锁。
func AcquireLock() (*Lock, error) {
	settingsPath, err := SettingsPath()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(filepath.Dir(settingsPath), lockFile)

	// 已有锁文件：检查持有者是否仍在运行。
	if content, readErr := os.ReadFile(path); readErr == nil {
		if pid, parseErr := strconv.Atoi(string(content)); parseErr == nil && pid > 0 {
			if processAlive(pid) {
				return nil, fmt.Errorf("xrepo 桌面版已在运行（进程号 %d）", pid)
			}
		}
		// 陈旧锁（进程已不存在）直接覆盖。
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("创建锁目录失败: %w", err)
	}
	if err := os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		return nil, fmt.Errorf("写入锁文件失败: %w", err)
	}

	return &Lock{path: path, held: true}, nil
}

// Release 释放锁。
func (l *Lock) Release() {
	if l == nil || !l.held {
		return
	}
	_ = os.Remove(l.path)
	l.held = false
}

// processAlive 判断进程是否存在。
//
// 说明：用 signal 0 探测（不发送实际信号），
// Unix 上返回 nil 表示进程存在且当前用户有权限。
func processAlive(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// 在 Unix 上 FindProcess 总是成功，需要额外发信号 0 验证。
	err = process.Signal(os.Signal(syscallSignalZero()))
	return err == nil
}

// StartupInfo 首启动引导所需的信息。
type StartupInfo struct {
	// FirstRun 是否首次启动。
	FirstRun bool `json:"firstRun"`
	// Port 当前端口。
	Port int `json:"port"`
	// PortAvailable 端口是否可用。
	PortAvailable bool `json:"portAvailable"`
	// DataDir 数据目录。
	DataDir string `json:"dataDir"`
	// SettingsPath 配置文件路径。
	SettingsPath string `json:"settingsPath"`
	// RuntimeAvailable 容器运行时是否可用。
	RuntimeAvailable bool `json:"runtimeAvailable"`
	// RuntimeHint 运行时不可用时的提示。
	RuntimeHint string `json:"runtimeHint"`
	// AdminUsername 初始管理员用户名。
	AdminUsername string `json:"adminUsername"`
}

// StartupInfo 收集首启动引导信息。
func (a *App) StartupInfo() StartupInfo {
	a.mu.RLock()
	defer a.mu.RUnlock()

	info := StartupInfo{
		Port:          a.settings.Port,
		DataDir:       a.settings.DataDir,
		SettingsPath:  a.settingsPath,
		AdminUsername: a.settings.AdminUsername,
	}
	info.PortAvailable = ProbePort(a.settings.Port) == nil
	// 数据目录下已有数据库即视为非首次启动。
	_, statErr := os.Stat(filepath.Join(a.settings.DataDir, "xrepo.db"))
	info.FirstRun = os.IsNotExist(statErr)

	if a.srv != nil {
		runtimeInfo, err := a.srv.Services().Container.RuntimeInfo(context.Background())
		if err == nil && runtimeInfo.Driver != "none" && runtimeInfo.Version != "" {
			info.RuntimeAvailable = true
		} else if err == nil {
			info.RuntimeHint = runtimeInfo.DiskLimitHint
		} else {
			info.RuntimeHint = err.Error()
		}
	}
	return info
}

// ResetData 清理数据目录（危险操作，需上层二次确认）。
//
// 保留配置文件（含签名密钥与初始密码），只清空镜像与数据库，
// 相当于「重置应用」。
func (a *App) ResetData() error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.srv != nil {
		if err := a.stopLocked(); err != nil {
			return err
		}
		defer func() { _ = a.startLocked() }()
	}

	// 只删除数据子目录，避免误删用户其他文件。
	for _, name := range []string{"storage", "xrepo.db", "xrepo.db-shm", "xrepo.db-wal"} {
		target := filepath.Join(a.settings.DataDir, name)
		if err := os.RemoveAll(target); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("清理 %s 失败: %w", name, err)
		}
	}
	return nil
}

// FormatBytes 把字节数格式化为易读文本，供界面展示。
func FormatBytes(size int64) string {
	const unit = 1024
	if size < unit {
		return strconv.FormatInt(size, 10) + " B"
	}
	units := []string{"KB", "MB", "GB", "TB"}
	value := float64(size)
	for _, name := range units {
		value /= unit
		if value < unit {
			return fmt.Sprintf("%.2f %s", value, name)
		}
	}
	return fmt.Sprintf("%.2f PB", value/unit)
}

// FormatDuration 格式化时长。
func FormatDuration(d time.Duration) string {
	return Uptime(time.Now().Add(-d))
}
