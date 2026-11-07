package cli

import (
	"crypto/rand"
	"fmt"
	"io"
)

// readCryptoRandom 读取密码学安全随机数。
func readCryptoRandom(buf []byte) (int, error) {
	return io.ReadFull(rand.Reader, buf)
}

// 保证 fmt 在无其他引用时仍可用（本文件后续会扩展输出格式化）。
var _ = fmt.Sprintf
