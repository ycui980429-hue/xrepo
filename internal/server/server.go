// Package server 负责 HTTP 服务的装配与生命周期管理。
package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/api"
	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/netforward"
	"github.com/xrepo/xrepo/internal/pkg/logx"
	"github.com/xrepo/xrepo/internal/registry"
	"github.com/xrepo/xrepo/internal/service"
	"github.com/xrepo/xrepo/web"
)

// Server HTTP 服务。
type Server struct {
	// cfg 配置。
	cfg *config.Config
	// services 服务容器。
	services *service.Container
	// engine gin 引擎。
	engine *gin.Engine
	// httpServer 底层 HTTP 服务。
	httpServer *http.Server
	// vsockServer AF_VSOCK 通道的 HTTP 服务（配置 vsockPort 时启用）。
	vsockServer *http.Server
	// stopBackground 停止后台任务。
	stopBackground func()
	// started 标记服务是否已启动，避免重复启动。
	started bool
	// webAssets 嵌入的前端资源，为 nil 时从磁盘查找。
	webAssets fs.FS
}

// SetWebAssets 注入嵌入的前端资源。
//
// 注意：仅影响后续注册；路由已在 New 中注册完毕，
// 因此推荐通过 WithWebAssets 选项在构造时指定。
// 保留该方法是为了测试与特殊场景下的动态替换。
func (s *Server) SetWebAssets(assets fs.FS) {
	s.webAssets = assets
}

// registerEmbeddedWebUIFrom 挂载前端静态资源。
//
// 路由形态：/ 与 /index.html 返回入口页（React SPA，hash 路由无子路径）；
// /assets/* 直接回静态文件（Vite 产物，文件名带内容摘要可长缓存）。
// SPA 兜底：其余未知路径若 Accept 偏向 HTML 也回入口页，避免刷新 404。
func (s *Server) registerEmbeddedWebUIFrom(assets fs.FS) {
	fileServer := http.FileServer(http.FS(assets))

	// CSP：控制台无内联脚本（Vite 产物为外部文件），样式因组件库
	// 使用内联 style 属性而放行 unsafe-inline；API 响应不受影响
	//（仅挂在 UI 路由上）。
	csp := "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'"
	uiHeaders := func(c *gin.Context) {
		c.Writer.Header().Set("Content-Security-Policy", csp)
		c.Writer.Header().Set("X-Content-Type-Options", "nosniff")
		c.Writer.Header().Set("X-Frame-Options", "DENY")
	}

	s.engine.GET("/", func(c *gin.Context) {
		uiHeaders(c)
		serveIndexFromFS(c, assets, fileServer)
	})
	s.engine.GET("/index.html", func(c *gin.Context) {
		uiHeaders(c)
		serveIndexFromFS(c, assets, fileServer)
	})
	s.engine.GET("/assets/:file", func(c *gin.Context) {
		uiHeaders(c)
		c.Writer.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		fileServer.ServeHTTP(c.Writer, c.Request)
	})
	// 探针/健康检查常用 HEAD：与 GET 同处理（net/http 自动省 body）。
	s.engine.HEAD("/", func(c *gin.Context) {
		uiHeaders(c)
		serveIndexFromFS(c, assets, fileServer)
	})
	logx.Info("已挂载内置控制台")
}

// devWebAssets 开发覆盖：可执行文件同级存在 web/index.html 时返回
// 磁盘文件系统，改前端不重编二进制；否则返回 nil（走内嵌资源）。
func devWebAssets() fs.FS {
	execPath, err := os.Executable()
	if err != nil {
		return nil
	}
	dir := filepath.Join(filepath.Dir(execPath), "web")
	if _, err := os.Stat(filepath.Join(dir, "index.html")); err != nil {
		return nil
	}
	return os.DirFS(dir)
}

// serveIndexFromFS 从嵌入资源返回首页。
func serveIndexFromFS(c *gin.Context, assets fs.FS, fileServer http.Handler) {
	content, err := fs.ReadFile(assets, "index.html")
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"code": 10004, "message": "内置控制台资源缺失",
		})
		return
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", content)
	_ = fileServer
}

// Option 服务装配选项。
type Option func(*Server)

// WithWebAssets 指定嵌入的前端资源。
//
// 说明：必须在装配路由前确定，因此通过 Option 传入而不是事后设置，
// 避免路由已注册后再改导致 404。
func WithWebAssets(assets fs.FS) Option {
	return func(s *Server) {
		s.webAssets = assets
	}
}

// New 创建服务实例，完成路由装配。
func New(cfg *config.Config, services *service.Container, options ...Option) *Server {
	gin.SetMode(gin.ReleaseMode)

	engine := gin.New()
	engine.Use(
		api.RequestId(),
		api.Recovery(),
		api.AccessLog(),
		api.Cors(nil),
	)

	// 上传体积上限：镜像归档导入需要较大配额。
	engine.MaxMultipartMemory = 32 << 20

	s := &Server{cfg: cfg, services: services, engine: engine}
	for _, option := range options {
		if option != nil {
			option(s)
		}
	}
	s.registerRoutes()
	s.httpServer = &http.Server{
		Addr:         cfg.Addr(),
		Handler:      engine,
		ReadTimeout:  cfg.ReadTimeout(),
		WriteTimeout: cfg.WriteTimeout(),
		IdleTimeout:  cfg.IdleTimeout(),
	}
	return s
}

// registerRoutes 装配全部路由。
func (s *Server) registerRoutes() {
	// 管理端 REST 接口统一挂在 /api/v1 下。
	apiGroup := s.engine.Group("/api/v1", api.MaxBodySize(s.cfg.MaxUploadBytes()))
	api.NewHandler(s.services).Register(apiGroup)

	// Registry V2 协议接口挂在根路径，保持与标准客户端兼容。
	registry.NewHandler(s.services).Register(s.engine.Group(""))

	// 内置 Web 控制台静态资源：
	// 默认使用编进二进制的 web.FS()——deb/rpm、launchd、手动 serve
	// 全形态自带控制台，不依赖工作目录；桌面版可通过 SetWebAssets
	// 注入自己的资源；开发覆盖：可执行文件同级存在 web/index.html
	// 时优先读磁盘，改前端不重编。
	assets := s.webAssets
	if assets == nil {
		// 开发覆盖命中才走磁盘，否则一律用内嵌资源。
		assets = devWebAssets()
		if assets == nil {
			assets = web.FS()
		}
	}
	s.registerEmbeddedWebUIFrom(assets)

	// 统一 404 响应。
	s.engine.NoRoute(func(c *gin.Context) {
		c.JSON(http.StatusNotFound, gin.H{
			"code":      10004,
			"message":   "接口不存在",
			"requestId": c.GetHeader(api.RequestIdHeader),
			"timestamp": time.Now().UnixMilli(),
		})
	})
}

// Start 启动服务并阻塞，收到 SIGINT/SIGTERM 后优雅关闭。
func (s *Server) Start() error {
	s.stopBackground = s.services.StartBackground()
	s.startVsockChannel()

	errCh := make(chan error, 1)
	go func() {
		logx.Info("xrepo 服务启动", "addr", s.httpServer.Addr,
			"registryHost", s.cfg.Server.RegistryHost,
			"dataDir", s.cfg.Storage.RootDir)
		if err := s.httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		return fmt.Errorf("服务启动失败: %w", err)
	case sig := <-quit:
		logx.Info("收到退出信号，开始优雅关闭", "signal", sig.String())
	}

	return s.Shutdown()
}

// Shutdown 优雅关闭服务：先停止接收新请求，再等待在途请求完成。
func (s *Server) Shutdown() error {
	if s.stopBackground != nil {
		s.stopBackground()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := s.httpServer.Shutdown(ctx); err != nil {
		return fmt.Errorf("关闭服务失败: %w", err)
	}
	if s.vsockServer != nil {
		_ = s.vsockServer.Shutdown(ctx)
	}
	if err := s.services.Close(); err != nil {
		return fmt.Errorf("关闭数据库失败: %w", err)
	}
	logx.Info("服务已停止")
	return nil
}

// startVsockChannel 启动 AF_VSOCK 通道（配置 server.vsockPort 时）。
//
// 失败只记日志不阻断：该通道服务于 macOS 内嵌 VM 场景，
// 未配置或环境不支持（非 Linux、内核无 vsock）时静默跳过，
// TCP 主通道不受影响。
func (s *Server) startVsockChannel() {
	port := s.cfg.Server.VsockPort
	if port <= 0 {
		return
	}

	listener, err := listenVsock(port)
	if err != nil {
		logx.Info("vsock 通道未启用", "port", port, "原因", err.Error())
		return
	}

	s.vsockServer = &http.Server{
		Handler:           s.engine,
		ReadHeaderTimeout: 30 * time.Second,
	}
	go func() {
		if serveErr := s.vsockServer.Serve(listener); serveErr != nil &&
			!errors.Is(serveErr, http.ErrServerClosed) {
			logx.Error("vsock 通道异常退出", serveErr)
		}
	}()
	logx.Info("vsock 通道已启用（宿主机直连，不经 IP）", "port", port)

	// 非 root 执行诊断：容器内进程常以非 root 运行（如 nginx 的
	// worker 用户），若 VM 根环境就拒绝非 root exec，用户看到的是
	// 应用层的 403/拒绝，极难定位到引擎——这里在启动时给出结论。
	if runtime.GOOS == "linux" {
		go func() {
			cmd := exec.Command("/bin/busybox", "echo", "ok")
			cmd.SysProcAttr = &syscall.SysProcAttr{
				Credential: &syscall.Credential{Uid: 65534, Gid: 65534},
			}
			out, err := cmd.CombinedOutput()
			if err != nil {
				logx.Warn("VM 非 root 执行诊断：非 root 用户无法执行文件"+
					"（容器内 worker 类进程将无法工作），err 输出见字段",
					"err", err, "输出", string(out))
				return
			}
			logx.Info("VM 非 root 执行诊断：正常", "输出", string(out))
		}()
	}

	// 容器端口转发复用通道（连接头带目标端口，规则热更新）。
	if err := netforward.StartMux(); err != nil {
		logx.Info("端口转发通道未启用", "原因", err.Error())
		return
	}
	logx.Info("端口转发复用通道已启用", "port", netforward.MuxPort)
}

// Engine 返回 gin 引擎，供测试注入 httptest。
func (s *Server) Engine() *gin.Engine {
	return s.engine
}

// Addr 返回监听地址。
func (s *Server) Addr() string {
	return s.httpServer.Addr
}

// Serve 以非阻塞方式启动服务，供桌面应用等外部程序嵌入。
//
// 与 Start 的区别：
//   - 不监听操作系统信号，生命周期由调用方控制；
//   - 立即返回，通过 Shutdown 停止；
//   - 监听失败时返回错误（如端口被占用），便于桌面端提示用户换端口。
//
// 实现要点：先用 net.Listen 绑定端口，确认可用后再交给 http.Server，
// 这样端口冲突能同步返回，而不是在后台 goroutine 里静默失败。
func (s *Server) Serve() error {
	if s.started {
		return fmt.Errorf("服务已启动")
	}

	listener, err := net.Listen("tcp", s.httpServer.Addr)
	if err != nil {
		return fmt.Errorf("监听 %s 失败: %w", s.httpServer.Addr, err)
	}

	s.stopBackground = s.services.StartBackground()
	s.startVsockChannel()
	s.started = true

	logx.Info("xrepo 服务已启动（嵌入模式）", "addr", s.httpServer.Addr,
		"registryHost", s.cfg.Server.RegistryHost)

	go func() {
		if serveErr := s.httpServer.Serve(listener); serveErr != nil &&
			!errors.Is(serveErr, http.ErrServerClosed) {
			logx.Error("HTTP 服务异常退出", serveErr)
		}
	}()
	return nil
}

// Services 返回服务容器，供桌面端查询运行时信息等。
func (s *Server) Services() *service.Container {
	return s.services
}

// Config 返回当前配置。
func (s *Server) Config() *config.Config {
	return s.cfg
}
