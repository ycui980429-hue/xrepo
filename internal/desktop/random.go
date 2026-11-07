package desktop

import (
	"crypto/rand"
	"io"
)

// cryptoRead 读取密码学安全随机数，抽成变量便于测试替换。
var cryptoRead = func(buf []byte) (int, error) {
	return io.ReadFull(rand.Reader, buf)
}
