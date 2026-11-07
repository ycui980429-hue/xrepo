package oci

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/xrepo/xrepo/internal/pkg/hashx"
)

// digestRegexp 摘要格式校验：算法 + 小写十六进制。
var digestRegexp = regexp.MustCompile(`^[a-z0-9]+:[a-f0-9]{32,128}$`)

// digestOfBytes 计算字节内容摘要，固定使用 sha256。
func digestOfBytes(data []byte) (string, error) {
	digest, err := hashx.FromBytes(hashx.SHA256, data)
	if err != nil {
		return "", fmt.Errorf("计算内容摘要失败: %w", err)
	}
	return digest, nil
}

// digestOfFile 计算文件摘要与体积，流式读取避免大层占满内存。
func digestOfFile(path string) (string, int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", 0, err
	}
	digest, err := hashx.FromFile(hashx.SHA256, path)
	if err != nil {
		return "", 0, err
	}
	return digest, info.Size(), nil
}

// validateDigest 校验摘要格式，防止拼路径时被注入非法字符。
func validateDigest(digest string) error {
	if !digestRegexp.MatchString(strings.TrimSpace(digest)) {
		return fmt.Errorf("摘要格式不合法: %s", digest)
	}
	return nil
}
