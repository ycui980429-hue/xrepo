// Command xrepo-desktop 是 xrepo 的桌面客户端。
//
// 形态：一体化应用 —— 双击启动后内置完整服务端（API + Registry + SQLite），
// 同时打开原生窗口加载控制台界面，无需另装服务，也不需要浏览器。
//
// 与 CLI 的关系：
//   - 两者共用同一套 internal 包与同一份前端产物；
//   - CLI 版面向服务器部署（systemd），桌面版面向单机运维与演示；
//   - 桌面版数据与 CLI 版隔离，存放在用户配置目录下。
//
// 构建：
//
//	./scripts/build-desktop.sh           # 同步前端并构建当前平台
//	wails build                          # 需先在 desktop/ 目录安装依赖
package main

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/xrepo/xrepo/internal/desktop"
	"github.com/xrepo/xrepo/internal/runtime/native"
	"github.com/xrepo/xrepo/internal/version"
)

//go:embed all:frontend/dist
var embeddedAssets embed.FS

//go:embed build/appicon.png
var appIcon []byte

func main() {
	// 容器 init 阶段：桌面版二进制也可能被引擎选为 re-exec 目标，
	// 因此同样需要先判断。命中时直接进入容器初始化，不启动窗口。
	if native.IsInitStage(os.Args) {
		if err := native.RunInitStage(os.Args); err != nil {
			fmt.Fprintf(os.Stderr, "容器初始化失败: %v\n", err)
			os.Exit(126)
		}
		return
	}

	// 单实例锁：避免重复启动导致端口与数据库争抢。
	lock, err := desktop.AcquireLock()
	if err != nil {
		failWith("无法启动", err)
	}
	defer lock.Release()

	app, err := desktop.NewApp()
	if err != nil {
		failWith("初始化桌面应用失败", err)
	}

	if err := app.EnsureDataDir(); err != nil {
		failWith("准备数据目录失败", err)
	}

	assetRoot, err := fs.Sub(embeddedAssets, "frontend/dist")
	if err != nil {
		failWith("加载前端资源失败", err)
	}

	// 必须在 Start 之前注入：路由在构造服务时一次性注册，
	// 事后注入会导致首页 404。
	app.SetWebAssets(assetRoot)

	// 服务启动失败不直接退出：窗口仍需打开，让用户在界面上看到错误并改端口重试。
	if err := app.Start(); err != nil {
		log.Printf("警告：内置服务启动失败（可在界面中修改端口后重试）: %v", err)
	}
	defer func() { _ = app.Stop() }()

	settings := app.Settings()
	// 恢复上次的窗口尺寸；首次启动使用配置里的默认值。
	windowWidth, windowHeight := settings.WindowSize()

	err = wails.Run(&options.App{
		Title:  fmt.Sprintf("xrepo 镜像仓库 %s", version.Version),
		Width:  windowWidth,
		Height: windowHeight,
		// 最小尺寸：保证侧边栏与表格在压缩时仍可用。
		MinWidth:  820,
		MinHeight: 540,
		OnBeforeClose: func(ctx context.Context) bool {
			// 记录窗口尺寸，下次启动恢复；保存失败不阻塞退出。
			if width, height := runtime.WindowGetSize(ctx); width > 0 && height > 0 {
				if err := app.SaveWindowSize(width, height); err != nil {
					log.Printf("保存窗口尺寸失败: %v", err)
				}
			}
			return false
		},
		// 原生菜单栏：桌面软件的标配，提供应用/编辑/窗口/帮助四级菜单。
		Menu: buildAppMenu(app),
		// 窗口居中显示，避免每次打开落在屏幕角落。
		WindowStartState: options.Normal,
		// 不使用系统提供的最大化初始状态，保持紧凑的默认尺寸。
		Frameless: false,
		AssetServer: &assetserver.Options{
			Assets: assetRoot,
			// 未命中静态文件的请求（/api/*、/v2/*）代理到内置服务端。
			//
			// 这样前端代码与 Web 版完全一致：都用相对路径请求，
			// 桌面端不需要为「没有独立 HTTP 服务」做任何适配。
			Handler: newBackendProxy(settings.FormatAddr()),
		},
		Mac: &mac.Options{
			// 使用系统标准标题栏：与应用菜单、红绿灯按钮形成原生观感。
			TitleBar: mac.TitleBarDefault(),
			About: &mac.AboutInfo{
				Title: "xrepo 镜像仓库",
				Message: fmt.Sprintf("信创离线容器镜像仓库 %s\n\n服务地址：%s\n数据目录：%s",
					version.Version, settings.FormatAddr(), settings.DataDir),
				Icon: appIcon,
			},
		},
		Linux: &linux.Options{
			// 麒麟/统信下使用系统 WebKit，无需额外运行时。
			ProgramName:         "xrepo-desktop",
			WindowIsTranslucent: false,
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "窗口运行失败: %v\n", err)
		os.Exit(1)
	}
}

// newBackendProxy 构造指向内置服务端的反向代理。
//
// 注意事项：
//   - Registry 使用 PUT/PATCH/DELETE，必须原样透传方法；
//   - 大镜像层上传下载依赖流式转发，因此不缓冲响应；
//   - 内置服务不可用时返回可读的 JSON 错误，而不是空白页。
func newBackendProxy(target string) http.Handler {
	parsed, err := url.Parse(target)
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "内置服务地址无效", http.StatusInternalServerError)
		})
	}

	proxy := httputil.NewSingleHostReverseProxy(parsed)
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, proxyErr error) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprintf(w, `{"code":20002,"message":"内置服务不可用：%s"}`, proxyErr.Error())
	}
	return proxy
}

// failWith 输出错误并以非零码退出。
func failWith(prefix string, err error) {
	fmt.Fprintf(os.Stderr, "%s: %v\n", prefix, err)
	os.Exit(1)
}
