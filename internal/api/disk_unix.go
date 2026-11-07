//go:build linux || darwin

package api

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// statfs 通过 statfs 系统调用获取磁盘容量。
// linux 与 darwin 的 Statfs_t 字段名一致（Bavail / Blocks / Bsize），可共用实现。
func statfs(path string) (*DiskUsage, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return nil, fmt.Errorf("读取磁盘容量失败: %w", err)
	}

	blockSize := int64(stat.Bsize)
	return &DiskUsage{
		Total: int64(stat.Blocks) * blockSize,
		Free:  int64(stat.Bavail) * blockSize,
	}, nil
}
