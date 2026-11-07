// Package version 维护构建版本信息，由 -ldflags 注入。
package version

import (
	"fmt"
	"runtime"
)

// 构建信息，可通过以下方式注入：
//
//	go build -ldflags "-X github.com/xrepo/xrepo/internal/version.Version=1.0.0 \
//	  -X github.com/xrepo/xrepo/internal/version.Commit=$(git rev-parse --short HEAD) \
//	  -X github.com/xrepo/xrepo/internal/version.BuildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
var (
	// Version 语义化版本号。
	Version = "1.0.0"
	// Commit 提交哈希。
	Commit = "dev"
	// BuildTime 构建时间。
	BuildTime = "unknown"
)

// Info 返回完整版本信息。
func Info() string {
	return fmt.Sprintf("xrepo %s (commit %s, built %s, %s %s/%s)",
		Version, Commit, BuildTime, runtime.Version(), runtime.GOOS, runtime.GOARCH)
}
