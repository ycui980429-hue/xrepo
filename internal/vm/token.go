package vm

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
)

// generateAgentToken 生成 VM 内引擎的访问密钥。
//
// 来源：环境变量 XREPO_AUTH__JWTSECRET 的 SHA-256 摘要（64 位十六进制）。
// 用摘要而非原文有两个原因：
//  1. 服务端配置校验要求签名密钥不少于 32 位，原文可能不满足，
//     此前用短字符串 "vm-local" 导致 VM 内引擎启动即退出；
//  2. 同机同进程场景下派生值确定可复现，宿主机驱动与 VM 内
//     引擎天然一致。
//
// 密钥存于 initramfs 的引擎配置内，不落盘。
func generateAgentToken() string {
	secret := strings.TrimSpace(os.Getenv("XREPO_AUTH__JWTSECRET"))
	sum := sha256.Sum256([]byte("xrepo-vm-agent:" + secret))
	return hex.EncodeToString(sum[:])
}
