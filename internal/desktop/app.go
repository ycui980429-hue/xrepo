package desktop

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/pkg/logx"
	"github.com/xrepo/xrepo/internal/server"
	"github.com/xrepo/xrepo/internal/service"
)

// App 桌面应用运行时。
//
// 职责：管理内置服务端的完整生命周期，并把状态暴露给前端。
type App struct {
	// mu 保护并发访问。
	mu sync.RWMutex
	// settings 当前设置。
	settings *Settings
	// settingsPath 设置文件路径。
	settingsPath string
	// srv 内置服务端。
	srv *server.Server
	// cfg 当前服务配置。
	cfg *config.Config
	// startedAt 启动时间。
	startedAt time.Time
	// lastError 最近一次错误，供界面展示。
	lastError string
	// webAssets 嵌入的前端资源，启动服务时注入。
	webAssets fs.FS
}

// SetWebAssets 设置嵌入的前端资源。
//
// 说明：桌面版把 index.html 编译进二进制，启动时注入给内置服务，
// 使得用浏览器直接访问 http://127.0.0.1:端口 也能看到完整界面
// （便于排障与投屏演示），而不只依赖 Wails 窗口。
func (a *App) SetWebAssets(assets fs.FS) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.webAssets = assets
}

// NewApp 创建桌面应用并加载设置。
func NewApp() (*App, error) {
	path, err := SettingsPath()
	if err != nil {
		return nil, err
	}

	settings, err := LoadSettings(path)
	if err != nil {
		return nil, err
	}

	changed, err := settings.EnsureInitialized()
	if err != nil {
		return nil, err
	}
	if changed {
		if saveErr := settings.Save(path); saveErr != nil {
			return nil, saveErr
		}
	}

	return &App{settings: settings, settingsPath: path}, nil
}

// Settings 返回当前设置的副本，避免外部直接修改内部状态。
func (a *App) Settings() Settings {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return *a.settings
}

// SettingsPath 返回设置文件路径。
func (a *App) SettingsPath() string {
	return a.settingsPath
}

// Start 启动内置服务端。重复调用是幂等的。
func (a *App) Start() error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.srv != nil {
		return nil
	}

	cfg, err := a.settings.BuildConfig()
	if err != nil {
		a.lastError = err.Error()
		return fmt.Errorf("构建配置失败: %w", err)
	}

	// 桌面版把日志写入数据目录，便于用户反馈问题时附带。
	if err := os.MkdirAll(a.settings.DataDir, 0o750); err != nil {
		return fmt.Errorf("创建数据目录失败: %w", err)
	}

	logx.Init(logx.Options{Level: cfg.Log.Level, Format: cfg.Log.Format, Output: cfg.Log.Output})

	services, err := service.NewContainer(context.Background(), cfg)
	if err != nil {
		a.lastError = err.Error()
		return fmt.Errorf("初始化服务失败: %w", err)
	}

	srv := server.New(cfg, services, a.serverOptions()...)
	if err := srv.Serve(); err != nil {
		// 端口冲突时释放已打开的资源，避免泄漏。
		_ = services.Close()
		a.lastError = err.Error()
		return err
	}

	a.srv = srv
	a.cfg = cfg
	a.startedAt = time.Now()
	a.lastError = ""
	return nil
}

// Stop 停止内置服务端。
func (a *App) Stop() error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.srv == nil {
		return nil
	}
	err := a.srv.Shutdown()
	a.srv = nil
	return err
}

// Restart 重启服务（用于修改设置后生效）。
func (a *App) Restart() error {
	if err := a.Stop(); err != nil {
		return err
	}
	return a.Start()
}

// serverOptions 构造服务装配选项。
func (a *App) serverOptions() []server.Option {
	if a.webAssets == nil {
		return nil
	}
	return []server.Option{server.WithWebAssets(a.webAssets)}
}

// Status 应用运行状态，供前端展示。
type Status struct {
	// Running 服务是否运行中。
	Running bool `json:"running"`
	// Addr 访问地址，如 http://127.0.0.1:19090。
	Addr string `json:"addr"`
	// Port 端口。
	Port int `json:"port"`
	// DataDir 数据目录。
	DataDir string `json:"dataDir"`
	// SettingsPath 设置文件路径。
	SettingsPath string `json:"settingsPath"`
	// Uptime 运行时长描述。
	Uptime string `json:"uptime"`
	// RuntimeEnabled 是否启用容器能力。
	RuntimeEnabled bool `json:"runtimeEnabled"`
	// RuntimeDriver 运行时驱动。
	RuntimeDriver string `json:"runtimeDriver"`
	// Version 应用版本。
	Version string `json:"version"`
	// LastError 最近一次错误。
	LastError string `json:"lastError"`
}

// Status 返回当前状态。
func (a *App) Status() Status {
	a.mu.RLock()
	defer a.mu.RUnlock()

	status := Status{
		Port:          a.settings.Port,
		Addr:          a.settings.FormatAddr(),
		DataDir:       a.settings.DataDir,
		SettingsPath:  a.settingsPath,
		RuntimeDriver: a.settings.RuntimeDriver,
		Version:       appVersion,
		LastError:     a.lastError,
	}

	if a.srv != nil {
		status.Running = true
		status.Uptime = Uptime(a.startedAt)
		status.RuntimeEnabled = a.srv.Services().Container.Enabled()
	}
	return status
}

// UpdateSettings 更新设置并保存。
//
// 允许修改的字段：端口、数据目录、运行时驱动与端点、日志级别、磁盘限制开关。
// 签名密钥与管理员密码仅在首次初始化时生效，修改需要显式重置数据目录。
func (a *App) UpdateSettings(next Settings) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if next.Port <= 0 || next.Port > 65535 {
		return fmt.Errorf("端口必须在 1~65535 之间")
	}
	if err := ProbePort(next.Port); err != nil && next.Port != a.settings.Port {
		return fmt.Errorf("端口 %d 已被占用，请更换", next.Port)
	}

	// 保留首次初始化生成的敏感字段，避免界面误改导致无法登录。
	a.settings.Port = next.Port
	if next.DataDir != "" {
		a.settings.DataDir = next.DataDir
	}
	a.settings.RegistryHost = next.RegistryHost
	if next.RuntimeDriver != "" {
		a.settings.RuntimeDriver = next.RuntimeDriver
	}
	a.settings.RuntimeEndpoint = next.RuntimeEndpoint
	a.settings.AllowDiskLimit = next.AllowDiskLimit
	if next.LogLevel != "" {
		a.settings.LogLevel = next.LogLevel
	}

	if err := a.settings.Save(a.settingsPath); err != nil {
		return err
	}

	// 运行中则重启使设置生效。
	if a.srv != nil {
		if err := a.stopLocked(); err != nil {
			return err
		}
		return a.startLocked()
	}
	return nil
}

// startLocked 在已持有锁的情况下启动服务。
func (a *App) startLocked() error {
	cfg, err := a.settings.BuildConfig()
	if err != nil {
		a.lastError = err.Error()
		return fmt.Errorf("构建配置失败: %w", err)
	}

	services, err := service.NewContainer(context.Background(), cfg)
	if err != nil {
		a.lastError = err.Error()
		return fmt.Errorf("初始化服务失败: %w", err)
	}

	srv := server.New(cfg, services, a.serverOptions()...)
	if err := srv.Serve(); err != nil {
		_ = services.Close()
		a.lastError = err.Error()
		return err
	}

	a.srv = srv
	a.cfg = cfg
	a.startedAt = time.Now()
	a.lastError = ""
	return nil
}

// stopLocked 在已持有锁的情况下停止服务。
func (a *App) stopLocked() error {
	if a.srv == nil {
		return nil
	}
	err := a.srv.Shutdown()
	a.srv = nil
	return err
}

// SaveWindowSize 记录窗口尺寸，供下次启动恢复。
//
// 说明：只校验下限与合理上限，不做过于严格的限制——用户可能把窗口
// 拉得很小或放到高分屏上，只要在可恢复范围内就应当记住。
func (a *App) SaveWindowSize(width, height int) error {
	if width < 640 || height < 400 {
		return nil
	}
	if width > 4096 || height > 2160 {
		return nil
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	// 尺寸未变化时不写盘，避免每次关闭都产生磁盘写入。
	if a.settings.WindowWidth == width && a.settings.WindowHeight == height {
		return nil
	}
	a.settings.WindowWidth = width
	a.settings.WindowHeight = height
	return a.settings.Save(a.settingsPath)
}

// OpenDataDir 返回数据目录路径，供界面展示或外部打开。
func (a *App) OpenDataDir() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.settings.DataDir
}

// EnsureDataDir 确保数据目录存在。
func (a *App) EnsureDataDir() error {
	a.mu.RLock()
	dir := a.settings.DataDir
	a.mu.RUnlock()

	if err := os.MkdirAll(filepath.Join(dir, "storage"), 0o750); err != nil {
		return fmt.Errorf("创建数据目录失败: %w", err)
	}
	return nil
}
