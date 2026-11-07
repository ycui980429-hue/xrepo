// Package hashx 提供镜像摘要与文件哈希计算工具。
//
// 容器镜像生态使用 OCI 摘要格式 "算法:十六进制"，本项目统一支持 sha256 与 sha512，
// 默认使用 sha256（与 Docker Registry / OCI 规范一致）。
package hashx

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"regexp"
	"strings"
)

// Algorithm 摘要算法类型。
type Algorithm string

const (
	// SHA256 默认摘要算法。
	SHA256 Algorithm = "sha256"
	// SHA512 国密合规场景可选的强摘要算法。
	SHA512 Algorithm = "sha512"
)

// digestPattern 摘要格式校验正则：算法:小写十六进制。
var digestPattern = regexp.MustCompile(`^([a-z0-9]+):([a-f0-9]{32,128})$`)

// algorithmLengthMap 记录各算法摘要十六进制长度，用于格式校验。
var algorithmLengthMap = map[Algorithm]int{
	SHA256: 64,
	SHA512: 128,
}

// ParseAlgorithm 解析算法名，非法值返回错误。
func ParseAlgorithm(name string) (Algorithm, error) {
	algo := Algorithm(strings.ToLower(strings.TrimSpace(name)))
	switch algo {
	case SHA256, SHA512:
		return algo, nil
	default:
		return "", fmt.Errorf("不支持的摘要算法: %s", name)
	}
}

// New 创建指定算法的 hash 实例。
func New(algo Algorithm) (hash.Hash, error) {
	switch algo {
	case SHA256, "":
		return sha256.New(), nil
	case SHA512:
		return sha512.New(), nil
	default:
		return nil, fmt.Errorf("不支持的摘要算法: %s", algo)
	}
}

// FromBytes 计算字节切片摘要，返回 "算法:十六进制" 格式字符串。
func FromBytes(algo Algorithm, data []byte) (string, error) {
	h, err := New(algo)
	if err != nil {
		return "", err
	}
	_, _ = h.Write(data)
	return format(algo, h.Sum(nil)), nil
}

// FromReader 计算 reader 全文摘要，读取完成后返回；不关闭 reader。
func FromReader(algo Algorithm, r io.Reader) (string, error) {
	h, err := New(algo)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(h, r); err != nil {
		return "", fmt.Errorf("读取内容失败: %w", err)
	}
	return format(algo, h.Sum(nil)), nil
}

// FromFile 计算文件摘要，内部以流式读取避免大镜像层占满内存。
func FromFile(algo Algorithm, path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("打开文件失败: %w", err)
	}
	defer func() { _ = file.Close() }()
	return FromReader(algo, file)
}

// AlgorithmOf 从摘要字符串中提取算法，无法识别时返回默认 SHA256。
func AlgorithmOf(digest string) Algorithm {
	parts := strings.SplitN(strings.TrimSpace(digest), ":", 2)
	if len(parts) == 2 {
		if algo, err := ParseAlgorithm(parts[0]); err == nil {
			return algo
		}
	}
	return SHA256
}

// HexOf 从摘要字符串中提取十六进制部分，格式非法时返回原串。
func HexOf(digest string) string {
	parts := strings.SplitN(strings.TrimSpace(digest), ":", 2)
	if len(parts) == 2 {
		return parts[1]
	}
	return strings.TrimSpace(digest)
}

// Validate 校验摘要字符串格式是否合法，含算法长度约束。
func Validate(digest string) error {
	matches := digestPattern.FindStringSubmatch(strings.TrimSpace(digest))
	if matches == nil {
		return fmt.Errorf("摘要格式不合法: %s", digest)
	}
	algo, err := ParseAlgorithm(matches[1])
	if err != nil {
		return err
	}
	if expect, ok := algorithmLengthMap[algo]; ok && len(matches[2]) != expect {
		return fmt.Errorf("摘要长度不合法: %s，期望 %d 位十六进制", digest, expect)
	}
	return nil
}

// IsValid 判断摘要是否合法，供参数校验快速分支使用。
func IsValid(digest string) bool {
	return Validate(digest) == nil
}

// Equal 比较两个摘要是否一致，忽略大小写与首尾空白。
func Equal(left, right string) bool {
	return strings.EqualFold(strings.TrimSpace(left), strings.TrimSpace(right))
}

// format 拼装摘要字符串。
func format(algo Algorithm, sum []byte) string {
	if algo == "" {
		algo = SHA256
	}
	return string(algo) + ":" + hex.EncodeToString(sum)
}

// Short 返回摘要的短格式，用于日志与列表展示（保留前 12 位）。
func Short(digest string) string {
	hexPart := HexOf(digest)
	if len(hexPart) <= 12 {
		return hexPart
	}
	return hexPart[:12]
}
