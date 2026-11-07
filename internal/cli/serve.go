package cli

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/pkg/logx"
	"github.com/xrepo/xrepo/internal/server"
	"github.com/xrepo/xrepo/internal/service"
)

// runServe 启动服务端。
func (a *App) runServe(args []string) int {
	flags := a.newFlagSet("serve", "启动 xrepo 镜像仓库服务")
	configPath := flags.String("config", "", "配置文件路径（YAML 或 JSON）")
	addr := flags.String("addr", "", "监听地址，覆盖配置文件，如 0.0.0.0:9090")
	registryHost := flags.String("registry-host", "", "对外暴露的仓库地址，如 repo.example.com:9090")
	jwtSecret := flags.String("jwt-secret", "", "令牌签名密钥（至少 32 位），首次启动建议显式指定")
	adminPassword := flags.String("admin-password", "", "初始化管理员密码，仅在无用户时生效")
	dataDir := flags.String("data-dir", "", "数据目录，覆盖配置中的 storage.rootDir")

	if code, ok := a.parseFlags(flags, args); !ok {
		return code
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "加载配置失败：%v\n", err)
		return ExitFailure
	}

	if *addr != "" {
		host, port, splitErr := splitHostPort(*addr)
		if splitErr != nil {
			fmt.Fprintf(a.stderr, "监听地址格式不合法：%v\n", splitErr)
			return ExitUsage
		}
		cfg.Server.Host = host
		cfg.Server.Port = port
	}
	if *registryHost != "" {
		cfg.Server.RegistryHost = *registryHost
	}
	if *jwtSecret != "" {
		cfg.Auth.JwtSecret = *jwtSecret
	}
	if *adminPassword != "" {
		cfg.Auth.AdminPassword = *adminPassword
	}
	if *dataDir != "" {
		cfg.Storage.RootDir = *dataDir
		cfg.Database.Path = *dataDir + "/xrepo.db"
		cfg.Storage.TempDir = ""
		cfg.Storage.ArchiveDir = ""
	}

	// 命令行未提供密钥时，首次启动自动生成并提示用户持久化到配置文件，
	// 避免因默认空密钥导致服务无法启动（信创内网常见的一键试用场景）。
	if cfg.Auth.JwtSecret == "" {
		generated, genErr := randomSecret()
		if genErr != nil {
			fmt.Fprintf(a.stderr, "生成签名密钥失败：%v\n", genErr)
			return ExitFailure
		}
		cfg.Auth.JwtSecret = generated
		fmt.Fprintf(a.stdout, "警告：未配置 jwtSecret，已生成临时密钥。生产环境请将其写入配置文件：\n  auth.jwtSecret: %s\n\n", generated)
	}

	if err := cfg.Normalize(); err != nil {
		fmt.Fprintf(a.stderr, "配置路径解析失败：%v\n", err)
		return ExitFailure
	}

	logx.Init(logx.Options{
		Level:  cfg.Log.Level,
		Format: cfg.Log.Format,
		Output: cfg.Log.Output,
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	services, err := service.NewContainer(ctx, cfg)
	if err != nil {
		fmt.Fprintf(a.stderr, "初始化服务失败：%v\n", err)
		return ExitFailure
	}

	srv := server.New(cfg, services)
	if err := srv.Start(); err != nil {
		logx.Error("服务异常退出", err)
		fmt.Fprintf(a.stderr, "服务异常退出：%v\n", err)
		return ExitFailure
	}
	return ExitOk
}

// splitHostPort 拆分 host:port，容忍省略 host 的写法。
func splitHostPort(addr string) (string, int, error) {
	host := "0.0.0.0"
	portStr := addr

	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == ':' {
			host = addr[:i]
			portStr = addr[i+1:]
			break
		}
	}
	if host == "" {
		host = "0.0.0.0"
	}

	port := 0
	if portStr == "" {
		return "", 0, errors.New("缺少端口")
	}
	for _, ch := range portStr {
		if ch < '0' || ch > '9' {
			return "", 0, fmt.Errorf("端口 %s 不是合法数字", portStr)
		}
		port = port*10 + int(ch-'0')
	}
	if port <= 0 || port > 65535 {
		return "", 0, fmt.Errorf("端口 %d 超出范围", port)
	}
	return host, port, nil
}

// randomSecret 生成 48 字节随机密钥的十六进制表示。
func randomSecret() (string, error) {
	buf := make([]byte, 48)
	if _, err := randomRead(buf); err != nil {
		return "", err
	}
	const hexChars = "0123456789abcdef"
	out := make([]byte, len(buf)*2)
	for i, b := range buf {
		out[i*2] = hexChars[b>>4]
		out[i*2+1] = hexChars[b&0x0f]
	}
	return string(out), nil
}

// randomRead 读取密码学安全随机数，便于替换实现与测试。
var randomRead = func(buf []byte) (int, error) {
	return readCryptoRandom(buf)
}

// ensure os is referenced（供后续扩展文件操作）。
var _ = os.Getenv
