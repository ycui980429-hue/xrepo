//go:build !linux && !darwin

package api

import "errors"

// statfs 在暂不支持的平台上返回错误，接口层会降级为不返回磁盘容量。
func statfs(path string) (*DiskUsage, error) {
	return nil, errors.New("当前平台不支持读取磁盘容量")
}
