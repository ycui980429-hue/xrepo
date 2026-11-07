// Package config 负责加载与校验服务端配置。
//
// 配置来源优先级（后者覆盖前者）：
//  1. 内置默认值；
//  2. 配置文件（YAML / JSON）；
//  3. 环境变量（XREPO_ 前缀，双下划线表示层级，如 XREPO_SERVER__PORT=9091）；
//  4. 命令行参数（由 cmd 层显式覆盖）。
//
// 信创内网通常无外网依赖，配置以单文件 + 环境变量方式交付，避免引入配置中心。
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config 服务端完整配置。
type Config struct {
	// Server HTTP 服务配置。
	Server ServerConfig `json:"server" yaml:"server"`
	// Database 元数据存储配置。
	Database DatabaseConfig `json:"database" yaml:"database"`
	// Storage 镜像数据存储配置。
	Storage StorageConfig `json:"storage" yaml:"storage"`
	// Auth 鉴权配置。
	Auth AuthConfig `json:"auth" yaml:"auth"`
	// Log 日志配置。
	Log LogConfig `json:"log" yaml:"log"`
	// Task 后台任务配置。
	Task TaskConfig `json:"task" yaml:"task"`
	// Runtime 容器运行时配置。
	Runtime RuntimeConfig `json:"runtime" yaml:"runtime"`
}

// RuntimeConfig 容器运行时配置。
//
// 设计说明：xrepo 自身不内置容器运行时，而是通过 Engine API 对接宿主机上
// 已有的 Docker / Podman 服务。这样既保持单二进制交付，又能复用成熟的
// cgroup、网络与存储驱动能力；运行时缺失时镜像仓库功能不受影响。
type RuntimeConfig struct {
	// Driver 运行时驱动：
	//   - docker：对接宿主机 docker/podman 守护进程；
	//   - native：自研引擎（namespaces + cgroups + overlayfs，仅 Linux）；
	//   - vm：macOS 内嵌 Linux 虚拟机（Virtualization.framework，
	//     VM 内运行自研引擎——与 Docker Desktop 同构，仅 macOS）；
	//   - none：仅镜像仓库，不提供容器能力。
	Driver string `json:"driver" yaml:"driver"`
	// Endpoint 运行时端点，留空时按标准路径自动探测。
	// 支持 unix:///var/run/docker.sock 与 tcp://127.0.0.1:2375 两种形式。
	Endpoint string `json:"endpoint" yaml:"endpoint"`
	// RequestTimeoutSeconds 调用运行时的单次请求超时（秒），默认 30。
	// 镜像拉取等长耗时操作会单独使用更长超时。
	RequestTimeoutSeconds int `json:"requestTimeoutSeconds" yaml:"requestTimeoutSeconds"`
	// PullTimeoutMinutes 拉取镜像的超时（分钟），默认 30。
	PullTimeoutMinutes int `json:"pullTimeoutMinutes" yaml:"pullTimeoutMinutes"`
	// DefaultCpuLimit 未指定时的 CPU 上限（核数），0 表示不限制。
	DefaultCpuLimit float64 `json:"defaultCpuLimit" yaml:"defaultCpuLimit"`
	// DefaultMemoryLimitMb 未指定时的内存上限（MB），0 表示不限制。
	DefaultMemoryLimitMb int `json:"defaultMemoryLimitMb" yaml:"defaultMemoryLimitMb"`
	// AllowDiskLimit 是否允许设置容器可写层上限。
	// 该能力依赖宿主机存储驱动（overlay2 + xfs pquota 或 devicemapper），
	// 不支持时会明确报错而非静默忽略。
	AllowDiskLimit bool `json:"allowDiskLimit" yaml:"allowDiskLimit"`
	// DefaultRestartPolicy 未指定时的重启策略：no / on-failure / always / unless-stopped。
	DefaultRestartPolicy string `json:"defaultRestartPolicy" yaml:"defaultRestartPolicy"`
	// MaxContainers 单实例最多管理的容器数，0 表示不限制。
	MaxContainers int `json:"maxContainers" yaml:"maxContainers"`
}

// ServerConfig HTTP 服务配置。
type ServerConfig struct {
	// Host 监听地址，默认 0.0.0.0。
	Host string `json:"host" yaml:"host"`
	// Port 监听端口，默认 9090。
	Port int `json:"port" yaml:"port"`
	// ReadTimeoutSeconds 读超时（秒），默认 60；镜像上传场景需留足余量。
	ReadTimeoutSeconds int `json:"readTimeoutSeconds" yaml:"readTimeoutSeconds"`
	// WriteTimeoutSeconds 写超时（秒），默认 900，覆盖大层下载。
	WriteTimeoutSeconds int `json:"writeTimeoutSeconds" yaml:"writeTimeoutSeconds"`
	// IdleTimeoutSeconds 空闲连接超时（秒），默认 120。
	IdleTimeoutSeconds int `json:"idleTimeoutSeconds" yaml:"idleTimeoutSeconds"`
	// MaxUploadSizeMb 单次请求体积上限（MB），默认 4096。
	MaxUploadSizeMb int `json:"maxUploadSizeMb" yaml:"maxUploadSizeMb"`
	// TrustedProxies 可信反向代理地址列表，用于正确解析客户端 IP。
	TrustedProxies []string `json:"trustedProxies" yaml:"trustedProxies"`
	// RegistryHost 对外暴露的镜像仓库地址（含端口），CLI 与 Web 展示使用。
	RegistryHost string `json:"registryHost" yaml:"registryHost"`
	// VsockPort AF_VSOCK 监听端口（0 表示不启用，默认 0）。
	//
	// 专用于 macOS 宿主机内嵌 Linux VM 的场景：宿主机驱动经虚拟机
	// 监控器直连通道（virtio-vsock）访问 VM 内引擎，不依赖 IP 网络。
	// 与 TCP 端口同时监听，互为备份。
	VsockPort int `json:"vsockPort" yaml:"vsockPort"`
}

// DatabaseConfig 元数据存储配置。
type DatabaseConfig struct {
	// Driver 驱动类型，当前仅支持 sqlite（纯 Go 实现，免 CGO 交叉编译）。
	Driver string `json:"driver" yaml:"driver"`
	// Path SQLite 数据文件路径。
	Path string `json:"path" yaml:"path"`
	// MaxOpenConns 最大连接数，SQLite 建议 1~4 并配合 WAL。
	MaxOpenConns int `json:"maxOpenConns" yaml:"maxOpenConns"`
	// BusyTimeoutMs 写锁等待时间（毫秒），默认 5000。
	BusyTimeoutMs int `json:"busyTimeoutMs" yaml:"busyTimeoutMs"`
	// AutoMigrate 启动时是否自动建表。
	AutoMigrate bool `json:"autoMigrate" yaml:"autoMigrate"`
}

// StorageConfig 镜像数据存储配置。
type StorageConfig struct {
	// Driver 存储驱动，当前支持 local（本地内容寻址目录）。
	Driver string `json:"driver" yaml:"driver"`
	// RootDir 数据根目录，内部再分 blobs / tmp / archive。
	RootDir string `json:"rootDir" yaml:"rootDir"`
	// TempDir 临时目录，留空时使用 RootDir/tmp。
	TempDir string `json:"tempDir" yaml:"tempDir"`
	// ArchiveDir 导入导出的归档目录，留空时使用 RootDir/archive。
	ArchiveDir string `json:"archiveDir" yaml:"archiveDir"`
	// MaxBlobSizeMb 单个 blob 体积上限（MB），默认 8192。
	MaxBlobSizeMb int `json:"maxBlobSizeMb" yaml:"maxBlobSizeMb"`
	// Fsync 落盘后是否 fsync，机械盘下可关闭以提升吞吐。
	Fsync bool `json:"fsync" yaml:"fsync"`
}

// AuthConfig 鉴权配置。
type AuthConfig struct {
	// JwtSecret 令牌签名密钥，长度不足 32 位时启动报错。
	JwtSecret string `json:"jwtSecret" yaml:"jwtSecret"`
	// TokenTtlMinutes 令牌有效期（分钟），默认 720（12 小时）。
	TokenTtlMinutes int `json:"tokenTtlMinutes" yaml:"tokenTtlMinutes"`
	// AdminUsername 初始化管理员用户名，仅首次启动建库时生效。
	AdminUsername string `json:"adminUsername" yaml:"adminUsername"`
	// AdminPassword 初始化管理员密码，首次启动后建议立即修改。
	AdminPassword string `json:"adminPassword" yaml:"adminPassword"`
	// AllowAnonymousPull 是否允许匿名拉取公开仓库。
	AllowAnonymousPull bool `json:"allowAnonymousPull" yaml:"allowAnonymousPull"`
	// LoginFailLimit 登录失败次数阈值，达到后临时锁定账号，0 表示不限制。
	LoginFailLimit int `json:"loginFailLimit" yaml:"loginFailLimit"`
	// LoginLockMinutes 账号锁定时长（分钟），默认 15。
	LoginLockMinutes int `json:"loginLockMinutes" yaml:"loginLockMinutes"`
	// LocalNoAuth 本机免登录模式。
	//
	// 仅供桌面版使用：服务只监听回环地址且数据目录属于当前用户，
	// 因此可以把「能访问到服务」本身视为已认证，无需登录页。
	// 服务端部署（监听 0.0.0.0）绝不应开启，否则等于放弃鉴权。
	LocalNoAuth bool `json:"localNoAuth" yaml:"localNoAuth"`
}

// LogConfig 日志配置。
type LogConfig struct {
	// Level 日志级别。
	Level string `json:"level" yaml:"level"`
	// Format 输出格式：json / text。
	Format string `json:"format" yaml:"format"`
	// Output 输出目标：stdout / stderr / 文件路径。
	Output string `json:"output" yaml:"output"`
}

// TaskConfig 后台任务配置。
type TaskConfig struct {
	// GcCronEnabled 是否启用定时垃圾回收。
	GcCronEnabled bool `json:"gcCronEnabled" yaml:"gcCronEnabled"`
	// GcCronExpr 垃圾回收 cron 表达式（分 时 日 月 周），默认每天 3 点。
	GcCronExpr string `json:"gcCronExpr" yaml:"gcCronExpr"`
	// GcRetainHours 无引用 blob 的保留小时数，避免误删正在上传的层。
	GcRetainHours int `json:"gcRetainHours" yaml:"gcRetainHours"`
	// GcDryRun 试运行模式：只统计不删除，首次上线建议开启。
	GcDryRun bool `json:"gcDryRun" yaml:"gcDryRun"`
}

// Default 返回内置默认配置；默认值面向单机离线交付场景。
func Default() *Config {
	return &Config{
		Server: ServerConfig{
			Host:                "0.0.0.0",
			Port:                9090,
			ReadTimeoutSeconds:  60,
			WriteTimeoutSeconds: 900,
			IdleTimeoutSeconds:  120,
			MaxUploadSizeMb:     4096,
			TrustedProxies:      []string{},
			RegistryHost:        "127.0.0.1:9090",
			VsockPort:           0,
		},
		Database: DatabaseConfig{
			Driver:        "sqlite",
			Path:          "./data/xrepo.db",
			MaxOpenConns:  4,
			BusyTimeoutMs: 5000,
			AutoMigrate:   true,
		},
		Storage: StorageConfig{
			Driver:        "local",
			RootDir:       "./data/storage",
			TempDir:       "",
			ArchiveDir:    "",
			MaxBlobSizeMb: 8192,
			Fsync:         true,
		},
		Auth: AuthConfig{
			JwtSecret:          "",
			TokenTtlMinutes:    720,
			AdminUsername:      "admin",
			AdminPassword:      "Xrepo@123456",
			AllowAnonymousPull: false,
			LoginFailLimit:     5,
			LoginLockMinutes:   15,
			LocalNoAuth:        false,
		},
		Log: LogConfig{
			Level:  "info",
			Format: "json",
			Output: "stdout",
		},
		Task: TaskConfig{
			GcCronEnabled: true,
			GcCronExpr:    "0 3 * * *",
			GcRetainHours: 24,
			GcDryRun:      false,
		},
		Runtime: RuntimeConfig{
			Driver:                "docker",
			Endpoint:              "",
			RequestTimeoutSeconds: 30,
			PullTimeoutMinutes:    30,
			DefaultCpuLimit:       0,
			DefaultMemoryLimitMb:  0,
			AllowDiskLimit:        true,
			DefaultRestartPolicy:  "no",
			MaxContainers:         0,
		},
	}
}

// Load 按优先级加载配置：默认值 → 文件 → 环境变量。
func Load(path string) (*Config, error) {
	cfg := Default()

	if path != "" {
		if err := loadFile(cfg, path); err != nil {
			return nil, err
		}
	}

	applyEnv(cfg)

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// loadFile 读取配置文件，按扩展名选择解析器。
func loadFile(cfg *Config, path string) error {
	content, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("读取配置文件失败: %w", err)
	}

	switch strings.ToLower(filepath.Ext(path)) {
	case ".json":
		if err := json.Unmarshal(content, cfg); err != nil {
			return fmt.Errorf("解析 JSON 配置失败: %w", err)
		}
	case ".yaml", ".yml", "":
		if err := yaml.Unmarshal(content, cfg); err != nil {
			return fmt.Errorf("解析 YAML 配置失败: %w", err)
		}
	default:
		return fmt.Errorf("不支持的配置文件格式: %s", filepath.Ext(path))
	}
	return nil
}

// applyEnv 以环境变量覆盖配置。变量名格式：XREPO_<段>__<字段>。
func applyEnv(cfg *Config) {
	setString := func(key string, target *string) {
		if v, ok := os.LookupEnv(key); ok && v != "" {
			*target = v
		}
	}
	setInt := func(key string, target *int) {
		if v, ok := os.LookupEnv(key); ok && v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				*target = n
			}
		}
	}
	setBool := func(key string, target *bool) {
		if v, ok := os.LookupEnv(key); ok && v != "" {
			if b, err := strconv.ParseBool(v); err == nil {
				*target = b
			}
		}
	}

	setString("XREPO_SERVER__HOST", &cfg.Server.Host)
	setInt("XREPO_SERVER__PORT", &cfg.Server.Port)
	setString("XREPO_SERVER__REGISTRYHOST", &cfg.Server.RegistryHost)
	setInt("XREPO_SERVER__MAXUPLOADSIZEMB", &cfg.Server.MaxUploadSizeMb)

	setString("XREPO_DATABASE__PATH", &cfg.Database.Path)
	setInt("XREPO_DATABASE__MAXOPENCONNS", &cfg.Database.MaxOpenConns)

	setString("XREPO_STORAGE__ROOTDIR", &cfg.Storage.RootDir)
	setString("XREPO_STORAGE__ARCHIVEDIR", &cfg.Storage.ArchiveDir)
	setInt("XREPO_STORAGE__MAXBLOBSIZEMB", &cfg.Storage.MaxBlobSizeMb)
	setBool("XREPO_STORAGE__FSYNC", &cfg.Storage.Fsync)

	setString("XREPO_AUTH__JWTSECRET", &cfg.Auth.JwtSecret)
	setInt("XREPO_AUTH__TOKENTTLMINUTES", &cfg.Auth.TokenTtlMinutes)
	setString("XREPO_AUTH__ADMINUSERNAME", &cfg.Auth.AdminUsername)
	setString("XREPO_AUTH__ADMINPASSWORD", &cfg.Auth.AdminPassword)
	setBool("XREPO_AUTH__ALLOWANONYMOUSPULL", &cfg.Auth.AllowAnonymousPull)
	setBool("XREPO_AUTH__LOCALNOAUTH", &cfg.Auth.LocalNoAuth)

	setString("XREPO_LOG__LEVEL", &cfg.Log.Level)
	setString("XREPO_LOG__FORMAT", &cfg.Log.Format)
	setString("XREPO_LOG__OUTPUT", &cfg.Log.Output)

	setBool("XREPO_TASK__GCCRONENABLED", &cfg.Task.GcCronEnabled)
	setBool("XREPO_TASK__GCDRYRUN", &cfg.Task.GcDryRun)

	setString("XREPO_RUNTIME__DRIVER", &cfg.Runtime.Driver)
	setString("XREPO_RUNTIME__ENDPOINT", &cfg.Runtime.Endpoint)
	setInt("XREPO_RUNTIME__REQUESTTIMEOUTSECONDS", &cfg.Runtime.RequestTimeoutSeconds)
	setInt("XREPO_RUNTIME__PULLTIMEOUTMINUTES", &cfg.Runtime.PullTimeoutMinutes)
	setBool("XREPO_RUNTIME__ALLOWDISKLIMIT", &cfg.Runtime.AllowDiskLimit)
	setString("XREPO_RUNTIME__DEFAULTRESTARTPOLICY", &cfg.Runtime.DefaultRestartPolicy)
}

// Validate 校验配置合法性，并在必要处补全派生默认值。
func (c *Config) Validate() error {
	if c.Server.Port <= 0 || c.Server.Port > 65535 {
		return fmt.Errorf("server.port 必须在 1~65535 之间，当前为 %d", c.Server.Port)
	}
	if c.Database.Driver != "sqlite" {
		return fmt.Errorf("database.driver 暂仅支持 sqlite，当前为 %s", c.Database.Driver)
	}
	if strings.TrimSpace(c.Database.Path) == "" {
		return fmt.Errorf("database.path 不能为空")
	}
	if c.Storage.Driver != "local" {
		return fmt.Errorf("storage.driver 暂仅支持 local，当前为 %s", c.Storage.Driver)
	}
	if strings.TrimSpace(c.Storage.RootDir) == "" {
		return fmt.Errorf("storage.rootDir 不能为空")
	}
	if c.Storage.TempDir == "" {
		c.Storage.TempDir = filepath.Join(c.Storage.RootDir, "tmp")
	}
	if c.Storage.ArchiveDir == "" {
		c.Storage.ArchiveDir = filepath.Join(c.Storage.RootDir, "archive")
	}
	if c.Auth.TokenTtlMinutes <= 0 {
		c.Auth.TokenTtlMinutes = 720
	}
	if c.Auth.JwtSecret == "" {
		return fmt.Errorf("auth.jwtSecret 不能为空，请通过配置文件或 XREPO_AUTH__JWTSECRET 设置（至少 32 位）")
	}
	if len(c.Auth.JwtSecret) < 32 {
		return fmt.Errorf("auth.jwtSecret 长度不足 32 位，存在被暴力破解风险")
	}
	if c.Auth.AdminUsername == "" {
		return fmt.Errorf("auth.adminUsername 不能为空")
	}
	// 免登录模式只允许配合回环地址监听，防止误配导致局域网裸奔。
	if c.Auth.LocalNoAuth {
		host := strings.TrimSpace(c.Server.Host)
		if host != "127.0.0.1" && host != "localhost" && host != "::1" {
			return fmt.Errorf(
				"auth.localNoAuth 仅允许在监听 127.0.0.1 时开启，当前监听 %s。"+
					"请改为绑定回环地址，或关闭该选项", host)
		}
	}
	if c.Server.RegistryHost == "" {
		c.Server.RegistryHost = fmt.Sprintf("127.0.0.1:%d", c.Server.Port)
	}

	// 运行时配置校验：driver 为空视为禁用容器能力，便于纯镜像仓库部署。
	switch c.Runtime.Driver {
	case "", "none", "docker", "native", "vm":
	default:
		return fmt.Errorf("runtime.driver 仅支持 docker / native / vm / none，当前为 %s", c.Runtime.Driver)
	}
	if c.Runtime.RequestTimeoutSeconds <= 0 {
		c.Runtime.RequestTimeoutSeconds = 30
	}
	if c.Runtime.PullTimeoutMinutes <= 0 {
		c.Runtime.PullTimeoutMinutes = 30
	}
	switch c.Runtime.DefaultRestartPolicy {
	case "", "no", "on-failure", "always", "unless-stopped":
	default:
		return fmt.Errorf("runtime.defaultRestartPolicy 取值不合法: %s", c.Runtime.DefaultRestartPolicy)
	}
	if c.Runtime.DefaultRestartPolicy == "" {
		c.Runtime.DefaultRestartPolicy = "no"
	}
	if c.Runtime.DefaultCpuLimit < 0 {
		return fmt.Errorf("runtime.defaultCpuLimit 不能为负数")
	}
	if c.Runtime.DefaultMemoryLimitMb < 0 {
		return fmt.Errorf("runtime.defaultMemoryLimitMb 不能为负数")
	}
	return nil
}

// RuntimeEnabled 判断是否启用容器运行时能力。
func (c *Config) RuntimeEnabled() bool {
	return c.Runtime.Driver != "" && c.Runtime.Driver != "none"
}

// RuntimeRequestTimeout 返回调用运行时的单次请求超时。
func (c *Config) RuntimeRequestTimeout() time.Duration {
	return time.Duration(c.Runtime.RequestTimeoutSeconds) * time.Second
}

// RuntimePullTimeout 返回镜像拉取超时。
func (c *Config) RuntimePullTimeout() time.Duration {
	return time.Duration(c.Runtime.PullTimeoutMinutes) * time.Minute
}

// Addr 返回 HTTP 监听地址。
func (c *Config) Addr() string {
	return fmt.Sprintf("%s:%d", c.Server.Host, c.Server.Port)
}

// ReadTimeout 返回读超时时长。
func (c *Config) ReadTimeout() time.Duration {
	return time.Duration(c.Server.ReadTimeoutSeconds) * time.Second
}

// WriteTimeout 返回写超时时长。
func (c *Config) WriteTimeout() time.Duration {
	return time.Duration(c.Server.WriteTimeoutSeconds) * time.Second
}

// IdleTimeout 返回空闲超时时长。
func (c *Config) IdleTimeout() time.Duration {
	return time.Duration(c.Server.IdleTimeoutSeconds) * time.Second
}

// TokenTtl 返回令牌有效期。
func (c *Config) TokenTtl() time.Duration {
	return time.Duration(c.Auth.TokenTtlMinutes) * time.Minute
}

// MaxUploadBytes 返回请求体体积上限（字节）。
func (c *Config) MaxUploadBytes() int64 {
	return int64(c.Server.MaxUploadSizeMb) * 1024 * 1024
}

// MaxBlobBytes 返回单个 blob 体积上限（字节）。
func (c *Config) MaxBlobBytes() int64 {
	return int64(c.Storage.MaxBlobSizeMb) * 1024 * 1024
}

// Normalize 将相对路径转换为绝对路径，服务启动前调用以避免工作目录变化影响。
func (c *Config) Normalize() error {
	abs, err := filepath.Abs(c.Database.Path)
	if err != nil {
		return fmt.Errorf("解析数据库路径失败: %w", err)
	}
	c.Database.Path = abs

	if c.Storage.RootDir, err = filepath.Abs(c.Storage.RootDir); err != nil {
		return fmt.Errorf("解析存储根目录失败: %w", err)
	}
	if c.Storage.TempDir, err = filepath.Abs(c.Storage.TempDir); err != nil {
		return fmt.Errorf("解析临时目录失败: %w", err)
	}
	if c.Storage.ArchiveDir, err = filepath.Abs(c.Storage.ArchiveDir); err != nil {
		return fmt.Errorf("解析归档目录失败: %w", err)
	}
	return nil
}
