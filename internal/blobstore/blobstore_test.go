package blobstore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xrepo/xrepo/internal/config"
)

// newTestStore 构造使用临时目录的存储实例。
func newTestStore(t *testing.T) *Store {
	t.Helper()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.RootDir = filepath.Join(dir, "storage")
	cfg.Storage.TempDir = filepath.Join(dir, "storage", "tmp")
	cfg.Storage.ArchiveDir = filepath.Join(dir, "storage", "archive")
	cfg.Storage.MaxBlobSizeMb = 8
	cfg.Auth.JwtSecret = "0123456789abcdef0123456789abcdef"

	store, err := New(cfg)
	if err != nil {
		t.Fatalf("创建存储失败: %v", err)
	}
	return store
}

// TestPutAndOpen 验证写入后可按摘要读取。
func TestPutAndOpen(t *testing.T) {
	store := newTestStore(t)
	payload := []byte("xrepo layer content for test")

	digest, size, err := store.Put(bytes.NewReader(payload), "")
	if err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if size != int64(len(payload)) {
		t.Fatalf("体积错误: 期望 %d，实际 %d", len(payload), size)
	}
	if !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("摘要前缀错误: %s", digest)
	}

	reader, err := store.Open(digest)
	if err != nil {
		t.Fatalf("打开失败: %v", err)
	}
	defer func() { _ = reader.Close() }()

	got := make([]byte, len(payload))
	if _, err := reader.Read(got); err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("内容不一致: %q", string(got))
	}
}

// TestPutIsIdempotent 验证相同内容重复写入不会出错。
func TestPutIsIdempotent(t *testing.T) {
	store := newTestStore(t)
	payload := []byte("duplicate content")

	first, _, err := store.Put(bytes.NewReader(payload), "")
	if err != nil {
		t.Fatalf("首次写入失败: %v", err)
	}
	second, _, err := store.Put(bytes.NewReader(payload), "")
	if err != nil {
		t.Fatalf("重复写入失败: %v", err)
	}
	if first != second {
		t.Fatalf("相同内容摘要应一致: %s vs %s", first, second)
	}

	digests, err := store.List()
	if err != nil {
		t.Fatalf("列举失败: %v", err)
	}
	if len(digests) != 1 {
		t.Fatalf("相同内容应只存一份，实际 %d 份", len(digests))
	}
}

// TestPutRejectsDigestMismatch 验证声明摘要与实际不一致时拒绝。
func TestPutRejectsDigestMismatch(t *testing.T) {
	store := newTestStore(t)

	wrongDigest := "sha256:" + strings.Repeat("a", 64)
	_, _, err := store.Put(bytes.NewReader([]byte("content")), wrongDigest)
	if !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("期望 ErrDigestMismatch，实际 %v", err)
	}
}

// TestPutRejectsOversize 验证超过体积上限时拒绝。
func TestPutRejectsOversize(t *testing.T) {
	store := newTestStore(t)
	// 配置上限 8MB，写入 9MB。
	payload := make([]byte, 9<<20)

	if _, _, err := store.Put(bytes.NewReader(payload), ""); !errors.Is(err, ErrSizeExceeded) {
		t.Fatalf("期望 ErrSizeExceeded，实际 %v", err)
	}
}

// TestBlobPathRejectsTraversal 验证恶意摘要不会穿越目录。
func TestBlobPathRejectsTraversal(t *testing.T) {
	store := newTestStore(t)

	for _, digest := range []string{
		"sha256:../../etc/passwd",
		"sha256:abc/def",
		"sha256:",
	} {
		if _, err := store.BlobPath(digest); err == nil {
			t.Fatalf("非法摘要应被拒绝: %s", digest)
		}
	}
}

// TestDelete 验证删除后不可再读取。
func TestDelete(t *testing.T) {
	store := newTestStore(t)
	digest, _, err := store.Put(bytes.NewReader([]byte("to be deleted")), "")
	if err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	if err := store.Delete(digest); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if _, err := store.Open(digest); !errors.Is(err, ErrBlobNotFound) {
		t.Fatalf("删除后应返回 ErrBlobNotFound，实际 %v", err)
	}
	// 重复删除应返回 ErrBlobNotFound。
	if err := store.Delete(digest); !errors.Is(err, ErrBlobNotFound) {
		t.Fatalf("重复删除应返回 ErrBlobNotFound，实际 %v", err)
	}
}

// TestUploadSessionLifecycle 验证分块上传全流程。
func TestUploadSessionLifecycle(t *testing.T) {
	store := newTestStore(t)
	sessionId := "session-test-001"

	if _, err := store.StartUpload("library/nginx", sessionId); err != nil {
		t.Fatalf("创建会话失败: %v", err)
	}

	part1 := []byte("first-part-")
	part2 := []byte("second-part")
	if _, err := store.AppendUpload(sessionId, bytes.NewReader(part1), 0); err != nil {
		t.Fatalf("追加第一段失败: %v", err)
	}
	size, err := store.AppendUpload(sessionId, bytes.NewReader(part2), int64(len(part1)))
	if err != nil {
		t.Fatalf("追加第二段失败: %v", err)
	}
	if size != int64(len(part1)+len(part2)) {
		t.Fatalf("累计体积错误: %d", size)
	}

	// 计算完整内容摘要用于校验。
	expected, _, err := store.Put(bytes.NewReader(append(append([]byte{}, part1...), part2...)), "")
	if err != nil {
		t.Fatalf("预计算摘要失败: %v", err)
	}

	digest, total, err := store.FinishUpload(sessionId, expected)
	if err != nil {
		t.Fatalf("完成上传失败: %v", err)
	}
	if digest != expected {
		t.Fatalf("摘要不一致: %s vs %s", digest, expected)
	}
	if total != int64(len(part1)+len(part2)) {
		t.Fatalf("总体积错误: %d", total)
	}

	// 会话结束后应不存在。
	if _, err := store.GetUpload(sessionId); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("会话应已清理，实际 %v", err)
	}
}

// TestAppendUploadRejectsGap 验证偏移不连续时拒绝写入。
func TestAppendUploadRejectsGap(t *testing.T) {
	store := newTestStore(t)
	sessionId := "session-gap"

	if _, err := store.StartUpload("library/nginx", sessionId); err != nil {
		t.Fatalf("创建会话失败: %v", err)
	}

	// 首次写入后，声明一个超前的偏移应失败。
	if _, err := store.AppendUpload(sessionId, bytes.NewReader([]byte("abc")), 0); err != nil {
		t.Fatalf("首次追加失败: %v", err)
	}
	if _, err := store.AppendUpload(sessionId, bytes.NewReader([]byte("def")), 100); err == nil {
		t.Fatal("偏移跳跃应被拒绝")
	}
}

// TestCancelUpload 验证取消后清理临时文件。
func TestCancelUpload(t *testing.T) {
	store := newTestStore(t)
	sessionId := "session-cancel"

	session, err := store.StartUpload("library/nginx", sessionId)
	if err != nil {
		t.Fatalf("创建会话失败: %v", err)
	}
	if _, err := store.AppendUpload(sessionId, bytes.NewReader([]byte("data")), 0); err != nil {
		t.Fatalf("追加失败: %v", err)
	}

	if err := store.CancelUpload(sessionId); err != nil {
		t.Fatalf("取消失败: %v", err)
	}
	if _, err := os.Stat(session.FilePath); !os.IsNotExist(err) {
		t.Fatal("取消后临时文件应被删除")
	}
}

// TestCleanupSessions 验证超时会话被清理。
func TestCleanupSessions(t *testing.T) {
	store := newTestStore(t)
	sessionId := "session-stale"

	session, err := store.StartUpload("library/nginx", sessionId)
	if err != nil {
		t.Fatalf("创建会话失败: %v", err)
	}
	// 人为把最后活动时间调到很久以前。
	session.UpdatedAt = time.Now().Add(-3 * time.Hour)

	removed := store.CleanupSessions(time.Hour)
	if removed != 1 {
		t.Fatalf("应清理 1 个会话，实际 %d", removed)
	}
	if _, err := store.GetUpload(sessionId); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("会话应已清理，实际 %v", err)
	}
}

// TestPutFileWithHardLink 验证文件纳入存储后内容一致。
func TestPutFileWithHardLink(t *testing.T) {
	store := newTestStore(t)
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "layer.tar")
	payload := []byte("layer content for put file test")
	if err := os.WriteFile(sourcePath, payload, 0o600); err != nil {
		t.Fatalf("写入源文件失败: %v", err)
	}

	digest, size, err := store.PutFile(sourcePath, "")
	if err != nil {
		t.Fatalf("纳入存储失败: %v", err)
	}
	if size != int64(len(payload)) {
		t.Fatalf("体积错误: %d", size)
	}

	reader, err := store.Open(digest)
	if err != nil {
		t.Fatalf("打开失败: %v", err)
	}
	defer func() { _ = reader.Close() }()

	got := make([]byte, len(payload))
	if _, err := reader.Read(got); err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("内容不一致: %q", string(got))
	}
}

// TestSizeAndExists 验证体积查询与存在性判断。
func TestSizeAndExists(t *testing.T) {
	store := newTestStore(t)
	payload := []byte("size check")
	digest, _, err := store.Put(bytes.NewReader(payload), "")
	if err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	exists, err := store.Exists(digest)
	if err != nil || !exists {
		t.Fatalf("应存在: exists=%v err=%v", exists, err)
	}
	size, err := store.Size(digest)
	if err != nil || size != int64(len(payload)) {
		t.Fatalf("体积错误: %d err=%v", size, err)
	}

	missing := "sha256:" + strings.Repeat("0", 64)
	exists, err = store.Exists(missing)
	if err != nil || exists {
		t.Fatalf("不应存在: exists=%v err=%v", exists, err)
	}
	if _, err := store.Size(missing); !errors.Is(err, ErrBlobNotFound) {
		t.Fatalf("不存在时应返回 ErrBlobNotFound，实际 %v", err)
	}
}
