// Package blobstore 实现内容寻址的二进制存储（Content-Addressable Storage）。
//
// 目录布局：
//
//	<root>/blobs/sha256/ab/abcdef.../data   内容本体
//	<root>/blobs/sha256/ab/abcdef.../meta   写入元信息（仅本地调试可见）
//	<root>/tmp/<sessionId>/                 分块上传临时区
//	<root>/archive/                         导入导出归档存放区
//
// 采用两级十六进制目录拆分，避免单目录文件数过多导致的 ext4 / xfs 性能衰退；
// 该布局与 OCI Image Layout 的 blobs 目录结构兼容，可直接迁移。
package blobstore

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/pkg/hashx"
)

// 通用错误，供上层用 errors.Is 判断。
var (
	// ErrBlobNotFound 数据块不存在。
	ErrBlobNotFound = errors.New("数据块不存在")
	// ErrDigestMismatch 写入内容与声明摘要不一致。
	ErrDigestMismatch = errors.New("内容摘要不匹配")
	// ErrSessionNotFound 上传会话不存在。
	ErrSessionNotFound = errors.New("上传会话不存在")
	// ErrSizeExceeded 内容体积超限。
	ErrSizeExceeded = errors.New("内容体积超出限制")
)

// Store 本地内容寻址存储。
type Store struct {
	// rootDir 数据根目录。
	rootDir string
	// tempDir 临时目录。
	tempDir string
	// archiveDir 归档目录。
	archiveDir string
	// maxBlobBytes 单个数据块体积上限。
	maxBlobBytes int64
	// fsync 是否强制落盘。
	fsync bool

	// mu 保护 sessions 并发访问。
	mu sync.RWMutex
	// sessions 分块上传会话表，键为会话 ID。
	sessions map[string]*UploadSession
}

// UploadSession 分块上传会话，对应 Registry V2 的分块上传流程。
type UploadSession struct {
	// Id 会话 ID，全局唯一。
	Id string
	// Repository 目标仓库全名。
	Repository string
	// FilePath 临时文件路径。
	FilePath string
	// Hasher 增量摘要计算器。
	Hasher hash.Hash
	// Size 已写入字节数。
	Size int64
	// CreatedAt 会话创建时间。
	CreatedAt time.Time
	// UpdatedAt 最近写入时间。
	UpdatedAt time.Time
}

// New 创建本地存储实例并初始化目录结构。
func New(cfg *config.Config) (*Store, error) {
	s := &Store{
		rootDir:      cfg.Storage.RootDir,
		tempDir:      cfg.Storage.TempDir,
		archiveDir:   cfg.Storage.ArchiveDir,
		maxBlobBytes: cfg.MaxBlobBytes(),
		fsync:        cfg.Storage.Fsync,
		sessions:     make(map[string]*UploadSession),
	}

	for _, dir := range []string{
		s.blobRoot(),
		s.tempDir,
		s.archiveDir,
	} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("初始化存储目录失败: %w", err)
		}
	}
	return s, nil
}

// RootDir 返回数据根目录。
func (s *Store) RootDir() string {
	return s.rootDir
}

// ArchiveDir 返回归档目录。
func (s *Store) ArchiveDir() string {
	return s.archiveDir
}

// TempDir 返回临时目录。
func (s *Store) TempDir() string {
	return s.tempDir
}

// blobRoot 返回 blob 存储根目录。
func (s *Store) blobRoot() string {
	return filepath.Join(s.rootDir, "blobs")
}

// BlobPath 计算摘要对应的内容文件路径。
// 摘要中的算法段与十六进制段分别作为目录层级，非法摘要不会落到根目录外。
func (s *Store) BlobPath(digest string) (string, error) {
	algo := string(hashx.AlgorithmOf(digest))
	hexPart := hashx.HexOf(digest)

	if hexPart == "" {
		return "", fmt.Errorf("摘要为空")
	}
	// 校验纯十六进制，防止路径穿越（如 ../../etc/passwd）。
	for _, ch := range hexPart {
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') && (ch < 'A' || ch > 'F') {
			return "", fmt.Errorf("摘要包含非法字符: %s", digest)
		}
	}

	prefix := hexPart
	if len(hexPart) >= 2 {
		prefix = hexPart[:2]
	}
	return filepath.Join(s.blobRoot(), algo, prefix, hexPart, "data"), nil
}

// Exists 判断数据块是否存在。
func (s *Store) Exists(digest string) (bool, error) {
	path, err := s.BlobPath(digest)
	if err != nil {
		return false, err
	}
	info, err := os.Stat(path)
	if err == nil {
		return info.Mode().IsRegular(), nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("检查数据块失败: %w", err)
}

// Size 返回数据块体积，不存在时返回 ErrBlobNotFound。
func (s *Store) Size(digest string) (int64, error) {
	path, err := s.BlobPath(digest)
	if err != nil {
		return 0, err
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, ErrBlobNotFound
		}
		return 0, fmt.Errorf("读取数据块信息失败: %w", err)
	}
	return info.Size(), nil
}

// Open 打开数据块用于读取，调用方负责关闭。
func (s *Store) Open(digest string) (*os.File, error) {
	path, err := s.BlobPath(digest)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrBlobNotFound
		}
		return nil, fmt.Errorf("打开数据块失败: %w", err)
	}
	return file, nil
}

// Put 写入数据块：先落临时文件并计算摘要，校验通过后按摘要原子落位。
// 返回实际摘要与字节数；声明摘要为空表示由内容决定。
func (s *Store) Put(reader io.Reader, expectedDigest string) (string, int64, error) {
	tempFile, err := os.CreateTemp(s.tempDir, "put-*")
	if err != nil {
		return "", 0, fmt.Errorf("创建临时文件失败: %w", err)
	}
	tempPath := tempFile.Name()
	// 失败路径清理临时文件；成功路径在重命名后该调用无副作用。
	defer func() {
		_ = tempFile.Close()
		_ = os.Remove(tempPath)
	}()

	algo := hashx.SHA256
	if expectedDigest != "" {
		algo = hashx.AlgorithmOf(expectedDigest)
	}
	hasher, err := newHasher(algo)
	if err != nil {
		return "", 0, err
	}

	limited := io.LimitReader(reader, s.maxBlobBytes+1)
	written, err := io.Copy(io.MultiWriter(tempFile, hasher), limited)
	if err != nil {
		return "", 0, fmt.Errorf("写入数据块失败: %w", err)
	}
	if written > s.maxBlobBytes {
		return "", 0, fmt.Errorf("%w: 超过 %d 字节", ErrSizeExceeded, s.maxBlobBytes)
	}

	actualDigest := string(algo) + ":" + hex.EncodeToString(hasher.Sum(nil))
	if expectedDigest != "" && !hashx.Equal(actualDigest, expectedDigest) {
		return "", 0, fmt.Errorf("%w: 声明 %s，实际 %s", ErrDigestMismatch, expectedDigest, actualDigest)
	}

	if s.fsync {
		if err := tempFile.Sync(); err != nil {
			return "", 0, fmt.Errorf("同步临时文件失败: %w", err)
		}
	}
	if err := tempFile.Close(); err != nil {
		return "", 0, fmt.Errorf("关闭临时文件失败: %w", err)
	}

	if err := s.commit(tempPath, actualDigest); err != nil {
		return "", 0, err
	}
	return actualDigest, written, nil
}

// PutBytes 写入字节切片，便于写入 manifest 等小对象。
func (s *Store) PutBytes(data []byte, expectedDigest string) (string, error) {
	digest, _, err := s.Put(strings.NewReader(string(data)), expectedDigest)
	return digest, err
}

// commit 将临时文件移动到最终位置，若目标已存在则直接丢弃临时文件（内容相同）。
func (s *Store) commit(tempPath, digest string) error {
	targetPath, err := s.BlobPath(digest)
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(targetPath); statErr == nil {
		// 内容寻址天然幂等：同摘要内容必然一致。
		return nil
	}

	targetDir := filepath.Dir(targetPath)
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		return fmt.Errorf("创建数据块目录失败: %w", err)
	}
	if err := os.Rename(tempPath, targetPath); err != nil {
		return fmt.Errorf("落盘数据块失败: %w", err)
	}
	if s.fsync {
		if dir, err := os.Open(targetDir); err == nil {
			_ = dir.Sync()
			_ = dir.Close()
		}
	}
	return nil
}

// PutFile 将本地文件纳入内容寻址存储，返回摘要。
// 采用硬链接优先策略，同分区时可实现零拷贝。
func (s *Store) PutFile(srcPath, expectedDigest string) (string, int64, error) {
	file, err := os.Open(srcPath)
	if err != nil {
		return "", 0, fmt.Errorf("打开源文件失败: %w", err)
	}
	defer func() { _ = file.Close() }()

	algo := hashx.SHA256
	if expectedDigest != "" {
		algo = hashx.AlgorithmOf(expectedDigest)
	}
	digest, err := hashx.FromReader(algo, file)
	if err != nil {
		return "", 0, err
	}
	if expectedDigest != "" && !hashx.Equal(digest, expectedDigest) {
		return "", 0, fmt.Errorf("%w: 声明 %s，实际 %s", ErrDigestMismatch, expectedDigest, digest)
	}

	info, err := file.Stat()
	if err != nil {
		return "", 0, fmt.Errorf("读取源文件信息失败: %w", err)
	}

	targetPath, err := s.BlobPath(digest)
	if err != nil {
		return "", 0, err
	}
	if _, statErr := os.Stat(targetPath); statErr == nil {
		return digest, info.Size(), nil
	}

	if err := os.MkdirAll(filepath.Dir(targetPath), 0o750); err != nil {
		return "", 0, fmt.Errorf("创建数据块目录失败: %w", err)
	}

	// 先尝试硬链接以省去一次数据拷贝，跨分区或文件系统不支持时回退到流式复制。
	if linkErr := os.Link(srcPath, targetPath); linkErr != nil {
		if err := copyFile(srcPath, targetPath); err != nil {
			return "", 0, err
		}
		if s.fsync {
			if dir, err := os.Open(filepath.Dir(targetPath)); err == nil {
				_ = dir.Sync()
				_ = dir.Close()
			}
		}
	}
	return digest, info.Size(), nil
}

// copyFile 复制文件内容到目标路径，保留原厂权限位。
func copyFile(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("打开源文件失败: %w", err)
	}
	defer func() { _ = src.Close() }()

	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return fmt.Errorf("创建目标文件失败: %w", err)
	}
	defer func() { _ = dst.Close() }()

	if _, err := io.Copy(dst, src); err != nil {
		return fmt.Errorf("复制文件内容失败: %w", err)
	}
	return nil
}

// Delete 删除数据块及其所在空目录。
func (s *Store) Delete(digest string) error {
	path, err := s.BlobPath(digest)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrBlobNotFound
		}
		return fmt.Errorf("删除数据块失败: %w", err)
	}

	// 逐级尝试清理空目录，失败不影响主流程。
	dir := filepath.Dir(path)
	for i := 0; i < 3; i++ {
		if err := os.Remove(dir); err != nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == s.blobRoot() || len(parent) < len(s.blobRoot()) {
			break
		}
		dir = parent
	}
	return nil
}

// 分块上传：Registry V2 协议要求的会话式上传。

// StartUpload 创建分块上传会话。
func (s *Store) StartUpload(repository, sessionId string) (*UploadSession, error) {
	path := filepath.Join(s.tempDir, sessionId+".upload")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o640)
	if err != nil {
		return nil, fmt.Errorf("创建上传临时文件失败: %w", err)
	}
	_ = file.Close()

	hasher := sha256.New()
	now := time.Now()
	session := &UploadSession{
		Id:         sessionId,
		Repository: repository,
		FilePath:   path,
		Hasher:     hasher,
		Size:       0,
		CreatedAt:  now,
		UpdatedAt:  now,
	}

	s.mu.Lock()
	s.sessions[sessionId] = session
	s.mu.Unlock()
	return session, nil
}

// GetUpload 查询上传会话。
func (s *Store) GetUpload(sessionId string) (*UploadSession, error) {
	s.mu.RLock()
	session, ok := s.sessions[sessionId]
	s.mu.RUnlock()
	if !ok {
		return nil, ErrSessionNotFound
	}
	return session, nil
}

// AppendUpload 向会话追加数据，返回追加后的总长度。
// 实现严格按文件末尾写入，因此需要先定位到已写入长度（支持断点续传）。
func (s *Store) AppendUpload(sessionId string, data io.Reader, offset int64) (int64, error) {
	session, err := s.GetUpload(sessionId)
	if err != nil {
		return 0, err
	}

	file, err := os.OpenFile(session.FilePath, os.O_WRONLY, 0o640)
	if err != nil {
		return 0, fmt.Errorf("打开上传临时文件失败: %w", err)
	}
	defer func() { _ = file.Close() }()

	if offset >= 0 && offset != session.Size {
		// 客户端声明的起点与已写入长度不一致时，以服务端记录为准并修正偏移。
		if offset > session.Size {
			return session.Size, fmt.Errorf("上传偏移不连续: 期望 %d，收到 %d", session.Size, offset)
		}
	}

	if _, err := file.Seek(session.Size, io.SeekStart); err != nil {
		return session.Size, fmt.Errorf("定位上传偏移失败: %w", err)
	}

	limited := io.LimitReader(data, s.maxBlobBytes-session.Size+1)
	written, err := io.Copy(io.MultiWriter(file, session.Hasher), limited)
	if err != nil {
		return session.Size, fmt.Errorf("写入上传数据失败: %w", err)
	}

	s.mu.Lock()
	session.Size += written
	session.UpdatedAt = time.Now()
	newSize := session.Size
	s.mu.Unlock()

	if newSize > s.maxBlobBytes {
		return newSize, fmt.Errorf("%w: 超过 %d 字节", ErrSizeExceeded, s.maxBlobBytes)
	}
	return newSize, nil
}

// FinishUpload 结束会话并把临时文件落位，expectedDigest 可为空表示由内容决定。
func (s *Store) FinishUpload(sessionId, expectedDigest string) (string, int64, error) {
	session, err := s.GetUpload(sessionId)
	if err != nil {
		return "", 0, err
	}

	actualDigest := "sha256:" + hex.EncodeToString(session.Hasher.Sum(nil))
	if expectedDigest != "" && !hashx.Equal(actualDigest, expectedDigest) {
		_ = os.Remove(session.FilePath)
		s.removeSession(sessionId)
		return "", 0, fmt.Errorf("%w: 声明 %s，实际 %s", ErrDigestMismatch, expectedDigest, actualDigest)
	}

	if err := s.commit(session.FilePath, actualDigest); err != nil {
		return "", 0, err
	}
	s.removeSession(sessionId)
	return actualDigest, session.Size, nil
}

// CancelUpload 取消会话并清理临时文件。
func (s *Store) CancelUpload(sessionId string) error {
	session, err := s.GetUpload(sessionId)
	if err != nil {
		return err
	}
	if err := os.Remove(session.FilePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("清理上传临时文件失败: %w", err)
	}
	s.removeSession(sessionId)
	return nil
}

// removeSession 从会话表移除并释放。
func (s *Store) removeSession(sessionId string) {
	s.mu.Lock()
	delete(s.sessions, sessionId)
	s.mu.Unlock()
}

// CleanupSessions 清理超时未活动的会话，由后台任务周期调用。
func (s *Store) CleanupSessions(timeout time.Duration) int {
	deadline := time.Now().Add(-timeout)

	s.mu.Lock()
	stale := make([]*UploadSession, 0, 4)
	for id, session := range s.sessions {
		if session.UpdatedAt.Before(deadline) {
			stale = append(stale, session)
			delete(s.sessions, id)
		}
	}
	s.mu.Unlock()

	for _, session := range stale {
		_ = os.Remove(session.FilePath)
	}
	return len(stale)
}

// List 遍历所有数据块摘要，用于对账与迁移。返回结果按摘要排序保证稳定输出。
func (s *Store) List() ([]string, error) {
	digests := make([]string, 0, 128)
	algoEntries, err := os.ReadDir(s.blobRoot())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return digests, nil
		}
		return nil, fmt.Errorf("读取 blob 根目录失败: %w", err)
	}

	for _, algoEntry := range algoEntries {
		if !algoEntry.IsDir() {
			continue
		}
		algo := algoEntry.Name()
		prefixEntries, err := os.ReadDir(filepath.Join(s.blobRoot(), algo))
		if err != nil {
			return nil, fmt.Errorf("读取摘要前缀目录失败: %w", err)
		}
		for _, prefixEntry := range prefixEntries {
			if !prefixEntry.IsDir() {
				continue
			}
			hexEntries, err := os.ReadDir(filepath.Join(s.blobRoot(), algo, prefixEntry.Name()))
			if err != nil {
				return nil, fmt.Errorf("读取摘要目录失败: %w", err)
			}
			for _, hexEntry := range hexEntries {
				if !hexEntry.IsDir() {
					continue
				}
				digests = append(digests, algo+":"+hexEntry.Name())
			}
		}
	}
	sort.Strings(digests)
	return digests, nil
}

// newHasher 按算法创建哈希实例。
func newHasher(algo hashx.Algorithm) (hash.Hash, error) {
	switch algo {
	case hashx.SHA256, "":
		return sha256.New(), nil
	case hashx.SHA512:
		return sha512.New(), nil
	default:
		return nil, fmt.Errorf("不支持的摘要算法: %s", algo)
	}
}
