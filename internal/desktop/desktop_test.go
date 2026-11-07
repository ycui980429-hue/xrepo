package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestDefaultSettings 验证默认设置合理。
func TestDefaultSettings(t *testing.T) {
	settings := DefaultSettings()

	if settings.Port != 19090 {
		t.Fatalf("默认端口应为 19090，实际 %d", settings.Port)
	}
	if settings.AdminUsername != "admin" {
		t.Fatalf("默认管理员名错误: %s", settings.AdminUsername)
	}
	// macOS 桌面版默认 none（Wails 与 Virtualization.framework 符号冲突）。
	// Linux 上默认 native（自研引擎）。
	// 两者都不依赖 Docker。
	var expectedDriver string
	switch runtime.GOOS {
	case "darwin":
		expectedDriver = "none"
	case "linux":
		expectedDriver = "native"
	}
	if settings.RuntimeDriver != expectedDriver {
		t.Fatalf("默认驱动应为 %s，实际 %s", expectedDriver, settings.RuntimeDriver)
	}
	if !strings.Contains(settings.DataDir, "xrepo-desktop") {
		t.Fatalf("数据目录应包含应用名: %s", settings.DataDir)
	}
}

// TestSettingsRoundTrip 验证设置保存与读取。
func TestSettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.yaml")

	settings := DefaultSettings()
	settings.Port = 19191
	settings.DataDir = filepath.Join(dir, "data")
	settings.JwtSecret = strings.Repeat("a", 64)
	settings.AllowDiskLimit = false
	settings.LogLevel = "debug"
	settings.Initialized = true

	if err := settings.Save(path); err != nil {
		t.Fatalf("保存失败: %v", err)
	}

	// 文件权限必须是 0600（含密钥）。
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("配置文件不存在: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("配置文件权限应为 0600，实际 %o", mode)
	}

	loaded, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if loaded.Port != 19191 {
		t.Fatalf("端口未保留: %d", loaded.Port)
	}
	if loaded.AllowDiskLimit {
		t.Fatal("磁盘限制开关未保留")
	}
	if loaded.LogLevel != "debug" {
		t.Fatalf("日志级别未保留: %s", loaded.LogLevel)
	}
}

// TestLoadSettingsMissingFile 验证文件不存在时返回默认值。
func TestLoadSettingsMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-exist.yaml")

	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	if settings.Initialized {
		t.Fatal("新设置不应标记为已初始化")
	}
	if settings.JwtSecret != "" {
		t.Fatal("新设置不应有签名密钥")
	}
}

// TestEnsureInitialized 验证首次初始化生成密钥与端口。
func TestEnsureInitialized(t *testing.T) {
	settings := DefaultSettings()
	// 用高位端口降低与真实服务冲突的概率。
	settings.Port = 39090

	changed, err := settings.EnsureInitialized()
	if err != nil {
		t.Fatalf("初始化失败: %v", err)
	}
	if !changed {
		t.Fatal("首次初始化应返回 changed=true")
	}
	if len(settings.JwtSecret) < 32 {
		t.Fatalf("签名密钥长度不足: %d", len(settings.JwtSecret))
	}
	if !settings.Initialized {
		t.Fatal("应标记为已初始化")
	}

	// 二次调用不应再变更密钥。
	originalSecret := settings.JwtSecret
	changed, err = settings.EnsureInitialized()
	if err != nil {
		t.Fatalf("二次初始化失败: %v", err)
	}
	if settings.JwtSecret != originalSecret {
		t.Fatal("二次调用不应重新生成密钥")
	}
	_ = changed
}

// TestValidate 验证设置校验。
func TestValidate(t *testing.T) {
	base := func() *Settings {
		s := DefaultSettings()
		s.JwtSecret = strings.Repeat("a", 64)
		return s
	}

	cases := []struct {
		name    string
		mutate  func(*Settings)
		wantErr string
	}{
		{name: "合法设置"},
		{
			name:    "端口越界",
			mutate:  func(s *Settings) { s.Port = 70000 },
			wantErr: "端口",
		},
		{
			name:    "数据目录为空",
			mutate:  func(s *Settings) { s.DataDir = "" },
			wantErr: "数据目录",
		},
		{
			name:    "密钥过短",
			mutate:  func(s *Settings) { s.JwtSecret = "short" },
			wantErr: "签名密钥",
		},
		{
			name:    "非法运行时驱动",
			mutate:  func(s *Settings) { s.RuntimeDriver = "containerd" },
			wantErr: "运行时驱动",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := base()
			if tc.mutate != nil {
				tc.mutate(settings)
			}
			err := settings.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("期望通过，实际报错: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("期望校验失败")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("错误信息应包含 %q，实际: %v", tc.wantErr, err)
			}
		})
	}
}

// TestBuildConfig 验证桌面设置转换为服务端配置。
func TestBuildConfig(t *testing.T) {
	dir := t.TempDir()
	settings := DefaultSettings()
	settings.Port = 19090
	settings.DataDir = dir
	settings.JwtSecret = strings.Repeat("a", 64)
	settings.AdminUsername = "admin"
	settings.AdminPassword = "Xrepo@123456"
	settings.RuntimeDriver = "none"

	cfg, err := settings.BuildConfig()
	if err != nil {
		t.Fatalf("构建配置失败: %v", err)
	}

	// 桌面版必须只绑定回环地址，避免暴露到局域网。
	if cfg.Server.Host != "127.0.0.1" {
		t.Fatalf("应只绑定回环地址，实际 %s", cfg.Server.Host)
	}
	if cfg.Server.Port != 19090 {
		t.Fatalf("端口错误: %d", cfg.Server.Port)
	}
	if cfg.Server.RegistryHost != "127.0.0.1:19090" {
		t.Fatalf("仓库地址应自动补全: %s", cfg.Server.RegistryHost)
	}
	if cfg.Database.Path != filepath.Join(dir, "xrepo.db") {
		t.Fatalf("数据库路径错误: %s", cfg.Database.Path)
	}
	if cfg.Storage.RootDir != filepath.Join(dir, "storage") {
		t.Fatalf("存储路径错误: %s", cfg.Storage.RootDir)
	}
	if cfg.Runtime.Driver != "none" {
		t.Fatalf("运行时驱动错误: %s", cfg.Runtime.Driver)
	}
}

// TestProbePortAndFindFree 验证端口探测。
func TestProbePortAndFindFree(t *testing.T) {
	// 选一个高位端口探测可用性。
	if err := ProbePort(39191); err != nil {
		t.Logf("端口 39191 不可用（可能被占用）: %v", err)
	}

	// 查找可用端口应能成功。
	port, err := FindFreePort(39192)
	if err != nil {
		t.Fatalf("未找到可用端口: %v", err)
	}
	if port < 39192 {
		t.Fatalf("端口应不小于起始值: %d", port)
	}
}

// TestGenerateSecret 验证密钥生成。
func TestGenerateSecret(t *testing.T) {
	first, err := GenerateSecret()
	if err != nil {
		t.Fatalf("生成失败: %v", err)
	}
	// 48 字节 → 96 位十六进制。
	if len(first) != 96 {
		t.Fatalf("密钥长度应为 96，实际 %d", len(first))
	}
	if strings.Trim(first, "0123456789abcdef") != "" {
		t.Fatalf("密钥应为十六进制: %s", first)
	}

	second, _ := GenerateSecret()
	if first == second {
		t.Fatal("两次生成不应相同")
	}
}

// TestAcquireLockRejectsDuplicate 验证单实例锁。
func TestAcquireLockRejectsDuplicate(t *testing.T) {
	// 该测试依赖真实配置目录，第二次获取应被拒绝。
	first, err := AcquireLock()
	if err != nil {
		t.Skipf("无法获取首个锁（环境限制）: %v", err)
	}
	defer first.Release()

	if _, err := AcquireLock(); err == nil {
		t.Fatal("第二次获取锁应失败")
	}

	first.Release()
	// 释放后可再次获取。
	second, err := AcquireLock()
	if err != nil {
		t.Fatalf("释放后应可重新获取: %v", err)
	}
	second.Release()
}

// TestFormatBytes 验证体积格式化。
func TestFormatBytes(t *testing.T) {
	cases := []struct {
		size int64
		want string
	}{
		{size: 0, want: "0 B"},
		{size: 512, want: "512 B"},
		{size: 1024, want: "1.00 KB"},
		{size: 1024 * 1024, want: "1.00 MB"},
		{size: 3 * 1024 * 1024 * 1024, want: "3.00 GB"},
	}
	for _, tc := range cases {
		if got := FormatBytes(tc.size); got != tc.want {
			t.Fatalf("%d 期望 %s，实际 %s", tc.size, tc.want, got)
		}
	}
}

// TestFormatAddr 验证地址格式化。
func TestFormatAddr(t *testing.T) {
	settings := DefaultSettings()
	settings.Port = 19090
	if got := settings.FormatAddr(); got != "http://127.0.0.1:19090" {
		t.Fatalf("地址格式错误: %s", got)
	}
}

// TestSettingsPathNotEmpty 验证配置路径非空且含应用名。
func TestSettingsPathNotEmpty(t *testing.T) {
	path, err := SettingsPath()
	if err != nil {
		t.Fatalf("获取路径失败: %v", err)
	}
	if path == "" {
		t.Fatal("路径不应为空")
	}
	if !strings.Contains(path, "xrepo-desktop") {
		t.Fatalf("路径应包含应用名: %s", path)
	}
}

// TestDefaultWindowSize 验证默认窗口尺寸紧凑但不拥挤。
func TestDefaultWindowSize(t *testing.T) {
	settings := DefaultSettings()
	width, height := settings.WindowSize()

	// 默认值应在 13 寸笔记本（1440×900）上留出明显边距。
	if width != 1100 {
		t.Fatalf("默认宽度应为 1100，实际 %d", width)
	}
	if height != 720 {
		t.Fatalf("默认高度应为 720，实际 %d", height)
	}
	if width > 1280 || height > 800 {
		t.Fatalf("默认尺寸过大，不符合紧凑要求: %dx%d", width, height)
	}
}

// TestWindowSizeFallback 验证异常尺寸回退到默认值。
func TestWindowSizeFallback(t *testing.T) {
	cases := []struct {
		name   string
		width  int
		height int
	}{
		{name: "零值", width: 0, height: 0},
		{name: "过小", width: 320, height: 200},
		{name: "过大", width: 8000, height: 5000},
		{name: "负数", width: -100, height: -100},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := DefaultSettings()
			settings.WindowWidth = tc.width
			settings.WindowHeight = tc.height

			width, height := settings.WindowSize()
			if width != 1100 || height != 720 {
				t.Fatalf("异常尺寸应回退默认值，实际 %dx%d", width, height)
			}
		})
	}
}

// TestWindowSizePersistence 验证窗口尺寸可保存并恢复。
func TestWindowSizePersistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.yaml")

	settings := DefaultSettings()
	settings.JwtSecret = strings.Repeat("a", 64)
	settings.WindowWidth = 1000
	settings.WindowHeight = 650

	if err := settings.Save(path); err != nil {
		t.Fatalf("保存失败: %v", err)
	}

	loaded, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	width, height := loaded.WindowSize()
	if width != 1000 || height != 650 {
		t.Fatalf("尺寸未恢复，实际 %dx%d", width, height)
	}
}

// TestSaveWindowSizeRejectsInvalid 验证非法尺寸被忽略而非写入坏数据。
func TestSaveWindowSizeValidation(t *testing.T) {
	app := &App{
		settings:     DefaultSettings(),
		settingsPath: filepath.Join(t.TempDir(), "settings.yaml"),
	}
	app.settings.JwtSecret = strings.Repeat("a", 64)

	// 过小应被忽略。
	if err := app.SaveWindowSize(100, 100); err != nil {
		t.Fatalf("过小尺寸不应返回错误: %v", err)
	}
	if app.settings.WindowWidth == 100 {
		t.Fatal("过小尺寸不应被保存")
	}

	// 合理尺寸应保存。
	if err := app.SaveWindowSize(1000, 650); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	if app.settings.WindowWidth != 1000 || app.settings.WindowHeight != 650 {
		t.Fatalf("尺寸未保存: %dx%d", app.settings.WindowWidth, app.settings.WindowHeight)
	}
}
