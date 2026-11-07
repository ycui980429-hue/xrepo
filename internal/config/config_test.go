package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// defaultConfig 构造带合法密钥的默认配置，供各测试复用。
func defaultConfig() *Config {
	cfg := Default()
	cfg.Auth.JwtSecret = "0123456789abcdef0123456789abcdef"
	return cfg
}

// TestDefaultConfigIsValid 验证内置默认配置可通过校验。
func TestDefaultConfigIsValid(t *testing.T) {
	cfg := defaultConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("默认配置应合法，实际报错: %v", err)
	}
}

// TestValidateRejectsShortSecret 验证过短密钥被拒绝。
func TestValidateRejectsShortSecret(t *testing.T) {
	cfg := defaultConfig()
	cfg.Auth.JwtSecret = "tooshort"

	if err := cfg.Validate(); err == nil {
		t.Fatal("短密钥应校验失败，实际通过")
	}
}

// TestValidateFillsDerivedPaths 验证派生目录按根目录补全。
func TestValidateFillsDerivedPaths(t *testing.T) {
	cfg := defaultConfig()
	cfg.Storage.RootDir = "/data/xrepo"
	cfg.Storage.TempDir = ""
	cfg.Storage.ArchiveDir = ""

	if err := cfg.Validate(); err != nil {
		t.Fatalf("校验失败: %v", err)
	}
	if cfg.Storage.TempDir != "/data/xrepo/tmp" {
		t.Fatalf("临时目录应补全为 /data/xrepo/tmp，实际 %s", cfg.Storage.TempDir)
	}
	if cfg.Storage.ArchiveDir != "/data/xrepo/archive" {
		t.Fatalf("归档目录应补全为 /data/xrepo/archive，实际 %s", cfg.Storage.ArchiveDir)
	}
}

// TestLoadFromYamlAndEnv 验证 YAML 文件与环境变量覆盖顺序。
func TestLoadFromYamlAndEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
server:
  host: 127.0.0.1
  port: 9091
storage:
  rootDir: ` + dir + `/storage
database:
  path: ` + dir + `/xrepo.db
auth:
  jwtSecret: 0123456789abcdef0123456789abcdef
  adminUsername: root
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("写入配置失败: %v", err)
	}

	t.Setenv("XREPO_SERVER__PORT", "9092")
	t.Setenv("XREPO_AUTH__ADMINUSERNAME", "fromEnv")
	t.Setenv("XREPO_STORAGE__FSYNC", "false")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}

	if cfg.Server.Host != "127.0.0.1" {
		t.Fatalf("host 应来自文件，实际 %s", cfg.Server.Host)
	}
	if cfg.Server.Port != 9092 {
		t.Fatalf("port 应被环境变量覆盖为 9092，实际 %d", cfg.Server.Port)
	}
	if cfg.Auth.AdminUsername != "fromEnv" {
		t.Fatalf("管理员用户名应被环境变量覆盖，实际 %s", cfg.Auth.AdminUsername)
	}
	if cfg.Storage.Fsync {
		t.Fatal("fsync 应被环境变量覆盖为 false")
	}
}

// TestLoadRejectsUnsupportedDriver 验证不支持的驱动被拒绝。
func TestLoadRejectsUnsupportedDriver(t *testing.T) {
	cfg := defaultConfig()
	cfg.Database.Driver = "postgres"

	if err := cfg.Validate(); err == nil {
		t.Fatal("不支持的驱动应校验失败")
	}
}

// TestAddrAndTimeouts 验证地址拼接与超时换算。
func TestAddrAndTimeouts(t *testing.T) {
	cfg := defaultConfig()
	cfg.Server.Host = "0.0.0.0"
	cfg.Server.Port = 9090
	cfg.Server.ReadTimeoutSeconds = 60

	if got := cfg.Addr(); got != "0.0.0.0:9090" {
		t.Fatalf("地址拼接错误: %s", got)
	}
	if got := cfg.ReadTimeout().Seconds(); got != 60 {
		t.Fatalf("读超时换算错误: %v", got)
	}
	if got := cfg.MaxUploadBytes(); got != int64(cfg.Server.MaxUploadSizeMb)*1024*1024 {
		t.Fatalf("上传上限换算错误: %d", got)
	}
}

// TestNormalizeConvertsToAbsolute 验证相对路径被转换为绝对路径。
func TestNormalizeConvertsToAbsolute(t *testing.T) {
	cfg := defaultConfig()
	cfg.Database.Path = "./data/xrepo.db"
	cfg.Storage.RootDir = "./data/storage"
	cfg.Storage.TempDir = "./data/tmp"
	cfg.Storage.ArchiveDir = "./data/archive"

	if err := cfg.Normalize(); err != nil {
		t.Fatalf("路径规范化失败: %v", err)
	}
	if !filepath.IsAbs(cfg.Database.Path) {
		t.Fatalf("数据库路径应转为绝对路径: %s", cfg.Database.Path)
	}
	if !filepath.IsAbs(cfg.Storage.RootDir) {
		t.Fatalf("存储根目录应转为绝对路径: %s", cfg.Storage.RootDir)
	}
}

// TestLocalNoAuthRequiresLoopback 验证免登录模式必须绑定回环地址。
//
// 安全约束：本地免登录等于放弃鉴权，若监听 0.0.0.0 会让内网任何人
// 直接获得管理员权限，必须在配置校验阶段拦截。
func TestLocalNoAuthRequiresLoopback(t *testing.T) {
	cases := []struct {
		name    string
		host    string
		wantErr bool
	}{
		{name: "回环 127.0.0.1", host: "127.0.0.1"},
		{name: "回环 localhost", host: "localhost"},
		{name: "回环 ::1", host: "::1"},
		{name: "全网卡 0.0.0.0", host: "0.0.0.0", wantErr: true},
		{name: "内网地址", host: "10.0.0.10", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := defaultConfig()
			cfg.Server.Host = tc.host
			cfg.Auth.LocalNoAuth = true

			err := cfg.Validate()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("监听 %s 时开启免登录应被拒绝", tc.host)
				}
				if !strings.Contains(err.Error(), "localNoAuth") {
					t.Fatalf("错误信息应指明配置项: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("回环地址应允许开启免登录: %v", err)
			}
		})
	}
}
