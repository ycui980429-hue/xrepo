package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"

	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/menu/keys"

	"github.com/xrepo/xrepo/internal/desktop"
	"github.com/xrepo/xrepo/internal/version"
)

// buildAppMenu 构造原生应用菜单。
//
// 设计意图：桌面软件应有完整的菜单栏，而不是只依赖页面内按钮。
// 菜单项覆盖：
//   - 应用级：关于、打开数据目录、退出；
//   - 编辑级：撤销/重做/剪切/复制/粘贴/全选（输入框必需）；
//   - 窗口级：最小化、缩放、全屏；
//   - 帮助：版本信息与服务地址。
//
// 说明：菜单回调只做本地动作（打开目录、查询状态），
// 不直接操作业务数据，避免与页面状态不同步。
func buildAppMenu(app *desktop.App) *menu.Menu {
	result := menu.NewMenu()

	// ---- 应用菜单 ----
	//
	// 说明：Wails v2.10 仅保留 AppMenuRole / EditMenuRole / WindowMenuRole，
	// 其余系统角色（quit/hide/copy 等）已移除。因此这里：
	//   - 应用菜单用文本项显式实现；
	//   - 编辑菜单整体使用 EditMenuRole，由系统提供撤销/复制/粘贴/全选，
	//     这是输入框可用的前提；
	//   - 窗口菜单整体使用 WindowMenuRole，由系统提供最小化/缩放。
	appMenu := result.AddSubmenu("xrepo 镜像仓库")
	appMenu.AddText("关于 xrepo 镜像仓库", nil, func(_ *menu.CallbackData) {
		showAbout(app.Status())
	})
	appMenu.AddSeparator()
	appMenu.AddText("打开数据目录", keys.CmdOrCtrl("d"), func(_ *menu.CallbackData) {
		openPath(app.OpenDataDir())
	})
	appMenu.AddText("服务状态…", keys.CmdOrCtrl("i"), func(_ *menu.CallbackData) {
		showServiceStatus(app)
	})
	appMenu.AddSeparator()
	appMenu.AddText("退出 xrepo 镜像仓库", keys.CmdOrCtrl("q"), func(_ *menu.CallbackData) {
		quitApplication(app)
	})

	// ---- 编辑菜单：交由系统角色提供标准编辑项 ----
	result.Append(&menu.MenuItem{Label: "编辑", Role: menu.EditMenuRole})

	// ---- 窗口菜单：交由系统角色提供窗口操作 ----
	result.Append(&menu.MenuItem{Label: "窗口", Role: menu.WindowMenuRole})

	// ---- 帮助菜单 ----
	helpMenu := result.AddSubmenu("帮助")
	helpMenu.AddText("版本信息", nil, func(_ *menu.CallbackData) {
		showAbout(app.Status())
	})
	helpMenu.AddText("容器运行时说明", nil, func(_ *menu.CallbackData) {
		showRuntimeHelp()
	})

	return result
}

// quitApplication 退出应用。
//
// 说明：先停止内置服务再退出，保证 SQLite 连接与后台任务正常收尾，
// 避免下次启动遇到 WAL 未合并或锁文件残留。
func quitApplication(app *desktop.App) {
	_ = app.Stop()
	os.Exit(0)
}

// showAbout 展示关于对话框。
//
// 说明：桌面版不引入系统弹窗依赖（避免额外 CGO 绑定），
// 而是把信息交给前端以原生风格浮层展示；此处打印到日志并在
// 支持的系统上尝试用系统对话框命令。
func showAbout(status desktop.Status) {
	message := fmt.Sprintf("xrepo 镜像仓库 %s\n\n服务地址：%s\n数据目录：%s",
		status.Version, status.Addr, status.DataDir)
	if runtime.GOOS == "darwin" {
		// 使用 osascript 弹原生对话框（macOS 自带，无额外依赖）。
		script := fmt.Sprintf(`display dialog "%s" with title "关于 xrepo 镜像仓库" buttons {"好"} default button 1`,
			escapeAppleScript(message))
		_ = exec.Command("osascript", "-e", script).Run()
		return
	}
	fmt.Println(message)
}

// showServiceStatus 展示服务状态。
func showServiceStatus(app *desktop.App) {
	status := app.Status()
	state := "运行中"
	if !status.Running {
		state = "未运行"
	}
	message := fmt.Sprintf("服务状态：%s\n访问地址：%s\n已运行：%s\n容器运行时：%s",
		state, status.Addr, status.Uptime, status.RuntimeDriver)
	if runtime.GOOS == "darwin" {
		script := fmt.Sprintf(`display dialog "%s" with title "服务状态" buttons {"好"} default button 1`,
			escapeAppleScript(message))
		_ = exec.Command("osascript", "-e", script).Run()
		return
	}
	fmt.Println(message)
}

// showRuntimeHelp 展示容器运行时说明。
func showRuntimeHelp() {
	message := "容器部署需要宿主机安装并运行 Docker 或 Podman。\n\n" +
		"未安装时镜像仓库功能完全正常，仅容器页会提示不可用。\n\n" +
		"常见安装方式：\n" +
		"  dnf install docker-ce && systemctl start docker\n" +
		"  dnf install podman && systemctl start podman"
	if runtime.GOOS == "darwin" {
		script := fmt.Sprintf(`display dialog "%s" with title "容器运行时" buttons {"好"} default button 1`,
			escapeAppleScript(message))
		_ = exec.Command("osascript", "-e", script).Run()
		return
	}
	fmt.Println(message)
}

// openPath 用系统文件管理器打开目录。
func openPath(path string) {
	switch runtime.GOOS {
	case "darwin":
		_ = exec.Command("open", path).Start()
	case "windows":
		_ = exec.Command("explorer", path).Start()
	default:
		_ = exec.Command("xdg-open", path).Start()
	}
}

// escapeAppleScript 转义 AppleScript 字符串中的特殊字符。
//
// 说明：路径可能含引号或反斜杠，直接拼接会导致脚本语法错误，
// 因此必须转义反斜杠与双引号。
func escapeAppleScript(text string) string {
	out := make([]rune, 0, len(text))
	for _, ch := range text {
		switch ch {
		case '\\':
			out = append(out, '\\', '\\')
		case '"':
			out = append(out, '\\', '"')
		case '\n':
			out = append(out, '\\', 'n')
		default:
			out = append(out, ch)
		}
	}
	return string(out)
}

// menuVersionLabel 返回菜单中展示的版本标签。
func menuVersionLabel() string {
	return "版本 " + version.Version
}
