// Package web 内置控制台的静态资源。
//
// 用 go:embed 把单文件前端编进二进制：任何部署形态（deb/rpm、
// launchd、手动 serve）都自带控制台，不再依赖工作目录与磁盘路径。
// 开发时如需热改页面，把 web/ 目录放到可执行文件同级即可覆盖内嵌版本。
package web

import (
	"embed"
	"io/fs"
)

//go:embed index.html
var files embed.FS

// FS 返回控制台静态资源的只读视图。
func FS() fs.FS { return files }
