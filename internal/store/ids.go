package store

import (
	"strings"

	"github.com/google/uuid"
)

// newId 生成带前缀的 UUID 字符串，便于在日志中区分实体类型。
// 统一采用 "前缀_去横线UUID" 形式，如 repo_3f2a...。
func newId() string {
	return strings.ReplaceAll(uuid.NewString(), "-", "")
}

// namespaceOf 从仓库全名解析命名空间。
// 单段名称（如 nginx）归入默认命名空间 library；多段名称取首段。
func namespaceOf(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "library"
	}
	parts := strings.SplitN(trimmed, "/", 2)
	if len(parts) == 1 {
		return "library"
	}
	return parts[0]
}
