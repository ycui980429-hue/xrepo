package hashx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestFromBytesKnownVector 使用已知向量验证摘要计算正确性。
func TestFromBytesKnownVector(t *testing.T) {
	// 空内容的 sha256 标准值。
	const emptyDigest = "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	got, err := FromBytes(SHA256, []byte(""))
	if err != nil {
		t.Fatalf("计算摘要失败: %v", err)
	}
	if got != emptyDigest {
		t.Fatalf("空内容摘要错误:\n期望 %s\n实际 %s", emptyDigest, got)
	}
}

// TestFromBytesSHA512 验证 sha512 摘要长度与前缀。
func TestFromBytesSHA512(t *testing.T) {
	got, err := FromBytes(SHA512, []byte("xrepo"))
	if err != nil {
		t.Fatalf("计算摘要失败: %v", err)
	}
	if !strings.HasPrefix(got, "sha512:") {
		t.Fatalf("摘要前缀错误: %s", got)
	}
	if len(HexOf(got)) != 128 {
		t.Fatalf("sha512 十六进制长度应为 128，实际 %d", len(HexOf(got)))
	}
}

// TestFromFileMatchesBytes 验证文件摘要与内存摘要一致。
func TestFromFileMatchesBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "content.bin")
	payload := []byte("xrepo image layer content")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatalf("写入文件失败: %v", err)
	}

	fromFile, err := FromFile(SHA256, path)
	if err != nil {
		t.Fatalf("计算文件摘要失败: %v", err)
	}
	fromMem, err := FromBytes(SHA256, payload)
	if err != nil {
		t.Fatalf("计算内存摘要失败: %v", err)
	}
	if fromFile != fromMem {
		t.Fatalf("文件摘要与内存摘要不一致:\n%s\n%s", fromFile, fromMem)
	}
}

// TestValidate 覆盖合法与非法摘要格式。
func TestValidate(t *testing.T) {
	cases := []struct {
		name    string
		digest  string
		wantErr bool
	}{
		{
			name:   "合法 sha256",
			digest: "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		},
		{
			name:    "缺少算法前缀",
			digest:  "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			wantErr: true,
		},
		{
			name:    "长度不足",
			digest:  "sha256:abcd",
			wantErr: true,
		},
		{
			name:    "包含大写十六进制",
			digest:  "sha256:E3B0C44298FC1C149AFBF4C8996FB92427AE41E4649B934CA495991B7852B855",
			wantErr: true,
		},
		{
			name:    "不支持的算法",
			digest:  "md5:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			wantErr: true,
		},
		{
			name:    "空摘要非法",
			digest:  "",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(tc.digest)
			if tc.wantErr && err == nil {
				t.Fatalf("期望校验失败，实际通过: %s", tc.digest)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("期望校验通过，实际报错: %v", err)
			}
		})
	}
}

// TestHexOfAndShort 验证摘要拆分与短格式。
func TestHexOfAndShort(t *testing.T) {
	digest := "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	if got := HexOf(digest); got != strings.TrimPrefix(digest, "sha256:") {
		t.Fatalf("HexOf 结果错误: %s", got)
	}
	if got := Short(digest); got != "e3b0c44298fc" {
		t.Fatalf("Short 结果错误: %s", got)
	}
	if got := AlgorithmOf(digest); got != SHA256 {
		t.Fatalf("AlgorithmOf 结果错误: %s", got)
	}
}

// TestEqualIgnoresCaseAndSpace 验证摘要比较的宽松处理。
func TestEqualIgnoresCaseAndSpace(t *testing.T) {
	left := "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	right := "  SHA256:E3B0C44298FC1C149AFBF4C8996FB92427AE41E4649B934CA495991B7852B855  "

	if !Equal(left, right) {
		t.Fatal("摘要比较应忽略大小写与空白")
	}
	if Equal(left, "sha256:0000") {
		t.Fatal("不同摘要不应判定为相等")
	}
}
