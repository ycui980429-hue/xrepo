// Package web 内置控制台的静态资源。
//
// 用 go:embed 把 Vite 构建产物（web/dist）编进二进制：任何部署形态
//（deb/rpm、launchd、手动 serve）都自带控制台，不依赖工作目录。
// 前端源码在本目录 src/，改页面后执行 web/ 内 npm run build 再重编。
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var files embed.FS

// FS 返回控制台静态资源的只读视图（已剥离 dist 前缀，根即 index.html）。
func FS() fs.FS {
	sub, err := fs.Sub(files, "dist")
	if err != nil {
		panic("web: dist 前缀剥离失败: " + err.Error())
	}
	return sub
}
