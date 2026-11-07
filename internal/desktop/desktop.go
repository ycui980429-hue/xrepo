// Package desktop 实现 xrepo 桌面应用的一体化运行能力。
//
// 设计说明：
//   - 桌面版内置完整服务端（API + Registry + SQLite + 内容寻址存储），
//     双击即用，无需另装服务；
//   - 界面复用同一份单文件前端（web/index.html），通过嵌入资源加载，
//     保证 Web 版与桌面版功能一致、只维护一份代码；
//   - 配置独立于 CLI 版，存放在操作系统的标准配置目录，
//     避免与系统级服务互相干扰。
package desktop

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/xrepo/xrepo/internal/config"
)

// Settings 桌面应用的持久化设置。
//
// 与 config.Config 的区别：这里只保存用户可见、需要跨启动保留的少量选项；
// 其余服务端参数在生成完整配置时套用默认值。
type Settings struct {
	// Port HTTP 与 Registry 共用端口。
	Port int `yaml:"port"`
	// DataDir 数据目录（数据库、镜像层与归档）。
	DataDir string `yaml:"dataDir"`
	// RegistryHost 对外展示的仓库地址，默认 127.0.0.1:端口。
	RegistryHost string `yaml:"registryHost"`
	// AdminUsername 初始化管理员用户名。
	AdminUsername string `yaml:"adminUsername"`
	// AdminPassword 初始化管理员密码，仅在首次建库时生效。
	AdminPassword string `yaml:"adminPassword"`
	// JwtSecret 令牌签名密钥，首次启动自动生成。
	JwtSecret string `yaml:"jwtSecret"`
	// RuntimeDriver 容器运行时驱动：
	//   - Linux：native（自研引擎，namespaces + cgroups + overlayfs）；
	//   - macOS：none（桌面版因框架冲突不含容器能力，容器由 CLI 的 vm 驱动提供）；
	//   - 均不需要安装 Docker。
	RuntimeDriver string `yaml:"runtimeDriver"`
	// RuntimeEndpoint 运行时端点，留空自动探测。
	RuntimeEndpoint string `yaml:"runtimeEndpoint"`
	// AllowDiskLimit 是否允许限制容器磁盘。
	AllowDiskLimit bool `yaml:"allowDiskLimit"`
	// LogLevel 日志级别。
	LogLevel string `yaml:"logLevel"`
	// Initialized 标记是否完成首次启动引导。
	Initialized bool `yaml:"initialized"`
	// WindowWidth 上次关闭时的窗口宽度，0 表示使用默认值。
	WindowWidth int `yaml:"windowWidth"`
	// WindowHeight 上次关闭时的窗口高度，0 表示使用默认值。
	WindowHeight int `yaml:"windowHeight"`
}

// SettingsPath 返回设置文件路径。
//
// 路径遵循各平台惯例：
//   - Linux: ~/.config/xrepo-desktop/settings.yaml
//   - macOS: ~/Library/Application Support/xrepo-desktop/settings.yaml
func SettingsPath() (string, error) {
	baseDir, err := os.UserConfigDir()
	if err != nil {
		// 极少数环境无法确定配置目录时，退化为家目录下的隐藏目录。
		home, homeErr := os.UserHomeDir()
		if homeErr != nil {
			return "", fmt.Errorf("无法确定配置目录: %w", err)
		}
		return filepath.Join(home, ".xrepo-desktop", "settings.yaml"), nil
	}
	return filepath.Join(baseDir, "xrepo-desktop", "settings.yaml"), nil
}

// DefaultSettings 返回默认设置。
func DefaultSettings() *Settings {
	dataDir, err := os.UserConfigDir()
	if err != nil {
		dataDir = "."
	}

	return &Settings{
		// 默认窗口 1100×720：在 13 寸笔记本（1440×900）上留出明显边距，
		// 同时保证 7 列表格不被压缩。
		WindowWidth:    1100,
		WindowHeight:   720,
		Port:           19090,
		DataDir:        filepath.Join(dataDir, "xrepo-desktop", "data"),
		RegistryHost:   "",
		AdminUsername:  "admin",
		AdminPassword:  "Xrepo@123456",
		RuntimeDriver:  defaultRuntimeDriver(),
		AllowDiskLimit: true,
		LogLevel:       "info",
	}
}

// LoadSettings 读取设置文件；文件不存在时返回默认设置（initialized=false）。
func LoadSettings(path string) (*Settings, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return DefaultSettings(), nil
		}
		return nil, fmt.Errorf("读取桌面配置失败: %w", err)
	}

	settings := DefaultSettings()
	if err := yaml.Unmarshal(content, settings); err != nil {
		return nil, fmt.Errorf("解析桌面配置失败: %w", err)
	}
	// 补齐可能缺失的字段。
	if settings.Port <= 0 {
		settings.Port = 19090
	}
	if settings.DataDir == "" {
		settings.DataDir = DefaultSettings().DataDir
	}
	if settings.AdminUsername == "" {
		settings.AdminUsername = "admin"
	}
	if settings.LogLevel == "" {
		settings.LogLevel = "info"
	}
	// 窗口尺寸缺失或异常时回退默认值。
	if settings.WindowWidth < 900 || settings.WindowWidth > 4096 {
		settings.WindowWidth = 1100
	}
	if settings.WindowHeight < 600 || settings.WindowHeight > 2160 {
		settings.WindowHeight = 720
	}
	return settings, nil
}

// Save 写入设置文件，权限 0600（含签名密钥与初始密码）。
func (s *Settings) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("创建配置目录失败: %w", err)
	}

	content, err := yaml.Marshal(s)
	if err != nil {
		return fmt.Errorf("序列化桌面配置失败: %w", err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		return fmt.Errorf("写入桌面配置失败: %w", err)
	}
	return nil
}

// Validate 校验设置合法性。
func (s *Settings) Validate() error {
	if s.Port <= 0 || s.Port > 65535 {
		return fmt.Errorf("端口必须在 1~65535 之间，当前为 %d", s.Port)
	}
	if s.DataDir == "" {
		return fmt.Errorf("数据目录不能为空")
	}
	if s.AdminUsername == "" {
		return fmt.Errorf("管理员用户名不能为空")
	}
	if len(s.JwtSecret) < 32 {
		return fmt.Errorf("签名密钥长度不足 32 位")
	}
	switch s.RuntimeDriver {
	case "", "none", "docker", "native", "vm":
	default:
		return fmt.Errorf("运行时驱动仅支持 docker / native / vm / none，当前为 %s", s.RuntimeDriver)
	}
	return nil
}

// BuildConfig 把桌面设置转换为服务端完整配置。
func (s *Settings) BuildConfig() (*config.Config, error) {
	cfg := config.Default()

	cfg.Server.Host = "127.0.0.1"
	cfg.Server.Port = s.Port
	// 桌面版只在本机使用，绑定回环地址避免暴露到局域网。
	cfg.Server.RegistryHost = s.RegistryHost
	if cfg.Server.RegistryHost == "" {
		cfg.Server.RegistryHost = fmt.Sprintf("127.0.0.1:%d", s.Port)
	}

	cfg.Database.Path = filepath.Join(s.DataDir, "xrepo.db")

	cfg.Storage.RootDir = filepath.Join(s.DataDir, "storage")
	cfg.Storage.TempDir = filepath.Join(s.DataDir, "storage", "tmp")
	cfg.Storage.ArchiveDir = filepath.Join(s.DataDir, "storage", "archive")

	cfg.Auth.JwtSecret = s.JwtSecret
	cfg.Auth.AdminUsername = s.AdminUsername
	cfg.Auth.AdminPassword = s.AdminPassword

	// 桌面版开启本机免登录：
	// 服务只监听 127.0.0.1 且数据目录属于当前用户，
	// 「能访问到服务」即等同于「已认证」，因此不提供登录页。
	// 配置校验会拒绝在非回环地址上开启该选项。
	cfg.Auth.LocalNoAuth = true

	cfg.Runtime.Driver = s.RuntimeDriver
	cfg.Runtime.Endpoint = s.RuntimeEndpoint
	cfg.Runtime.AllowDiskLimit = s.AllowDiskLimit

	cfg.Log.Level = s.LogLevel
	// 桌面版日志输出到文件，避免污染终端；由调用方重定向。
	cfg.Log.Format = "text"
	cfg.Log.Output = "stdout"

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ProbePort 探测端口是否可用。
//
// 返回 nil 表示可绑定；否则返回错误（通常是端口被占用），
// 桌面端据此在首启动引导中提示用户更换端口。
func ProbePort(port int) error {
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return fmt.Errorf("端口 %d 不可用：%w", port, err)
	}
	return listener.Close()
}

// FindFreePort 从起始端口向上查找可用端口。
func FindFreePort(start int) (int, error) {
	if start <= 0 {
		start = 19090
	}
	for port := start; port < start+100 && port <= 65535; port++ {
		if err := ProbePort(port); err == nil {
			return port, nil
		}
	}
	return 0, fmt.Errorf("从 %d 开始未找到可用端口（已尝试 100 个）", start)
}

// GenerateSecret 生成 48 字节随机密钥的十六进制表示。
func GenerateSecret() (string, error) {
	buf := make([]byte, 48)
	if _, err := cryptoRead(buf); err != nil {
		return "", fmt.Errorf("生成签名密钥失败: %w", err)
	}
	const hexChars = "0123456789abcdef"
	out := make([]byte, len(buf)*2)
	for i, b := range buf {
		out[i*2] = hexChars[b>>4]
		out[i*2+1] = hexChars[b&0x0f]
	}
	return string(out), nil
}

// EnsureInitialized 确保设置完成首次初始化（生成密钥、探测端口）。
//
// 返回 true 表示执行了初始化，调用方应保存设置并可能展示引导页。
func (s *Settings) EnsureInitialized() (bool, error) {
	changed := false

	if s.JwtSecret == "" {
		secret, err := GenerateSecret()
		if err != nil {
			return false, err
		}
		s.JwtSecret = secret
		changed = true
	}

	if s.Port <= 0 {
		s.Port = 19090
		changed = true
	}

	// 端口被占用时自动后移，避免用户第一次打开就看到报错。
	if err := ProbePort(s.Port); err != nil {
		free, findErr := FindFreePort(s.Port + 1)
		if findErr != nil {
			return changed, findErr
		}
		s.Port = free
		s.RegistryHost = ""
		changed = true
	}

	if !s.Initialized {
		s.Initialized = true
		changed = true
	}
	return changed, nil
}

// WindowSize 返回上次保存的窗口尺寸，未保存时返回默认值。
func (s *Settings) WindowSize() (int, int) {
	width, height := s.WindowWidth, s.WindowHeight
	if width < 900 || width > 4096 {
		width = 1100
	}
	if height < 600 || height > 2160 {
		height = 720
	}
	return width, height
}

// FormatAddr 返回展示用地址。
func (s *Settings) FormatAddr() string {
	return "http://127.0.0.1:" + strconv.Itoa(s.Port)
}

// Uptime 计算从给定时间到现在的时长描述。
func Uptime(start time.Time) string {
	duration := time.Since(start)
	if duration < time.Minute {
		return fmt.Sprintf("%d 秒", int(duration.Seconds()))
	}
	if duration < time.Hour {
		return fmt.Sprintf("%d 分钟", int(duration.Minutes()))
	}
	return fmt.Sprintf("%d 小时 %d 分钟", int(duration.Hours()), int(duration.Minutes())%60)
}
