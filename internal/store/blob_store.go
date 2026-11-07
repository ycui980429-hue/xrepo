package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/xrepo/xrepo/internal/model"
)

// BlobStore 数据块仓储，维护内容寻址对象与引用关系。
type BlobStore struct {
	db *sql.DB
}

// blobColumns 数据块查询列清单。
const blobColumns = `id, digest, media_type, size_bytes, kind, ref_count, created_at`

// blobColumnsAliased 带表别名的数据块查询列清单，用于联表查询。
const blobColumnsAliased = `b.id, b.digest, b.media_type, b.size_bytes, b.kind, b.ref_count, b.created_at`

// BlobRef 数据块引用关系，描述 owner 指向 ref 的边。
type BlobRef struct {
	// OwnerDigest 引用方摘要（manifest 或 index）。
	OwnerDigest string `json:"ownerDigest" db:"owner_digest"`
	// RefDigest 被引用摘要（层或子 manifest）。
	RefDigest string `json:"refDigest" db:"ref_digest"`
	// MediaType 被引用对象的媒体类型。
	MediaType string `json:"mediaType" db:"media_type"`
	// SizeBytes 被引用对象体积。
	SizeBytes int64 `json:"sizeBytes" db:"size_bytes"`
}

// Create 新增数据块记录，摘要重复时直接返回 nil（内容寻址天然幂等）。
func (s *BlobStore) Create(ctx context.Context, blob *model.Blob) error {
	now := time.Now().UTC()
	blob.CreatedAt = now
	if blob.Id == "" {
		blob.Id = newId()
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO t_blob (id, digest, media_type, size_bytes, kind, ref_count, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(digest) DO UPDATE SET
			media_type = CASE WHEN t_blob.media_type = '' THEN excluded.media_type ELSE t_blob.media_type END,
			kind = CASE WHEN t_blob.kind = '' THEN excluded.kind ELSE t_blob.kind END`,
		blob.Id, blob.Digest, blob.MediaType, blob.SizeBytes, blob.Kind, blob.RefCount, blob.CreatedAt,
	)
	if err != nil {
		return wrapDbError(err, "新增数据块失败")
	}
	return nil
}

// GetByDigest 按摘要查询数据块，不存在时返回 nil。
func (s *BlobStore) GetByDigest(ctx context.Context, digest string) (*model.Blob, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+blobColumns+` FROM t_blob WHERE digest = ?`, digest)
	return scanBlob(row)
}

// Exists 判断数据块是否已存在。
func (s *BlobStore) Exists(ctx context.Context, digest string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM t_blob WHERE digest = ?`, digest).Scan(&count)
	if err != nil {
		return false, wrapDbError(err, "查询数据块是否存在失败")
	}
	return count > 0, nil
}

// AddRefs 批量写入引用关系，同一事务内完成。
func (s *BlobStore) AddRefs(ctx context.Context, refs []BlobRef) error {
	if len(refs) == 0 {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapDbError(err, "开启事务失败")
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO t_blob_ref (owner_digest, ref_digest, media_type, size_bytes, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(owner_digest, ref_digest) DO UPDATE SET
			media_type = excluded.media_type, size_bytes = excluded.size_bytes`)
	if err != nil {
		return wrapDbError(err, "准备引用写入语句失败")
	}
	defer func() { _ = stmt.Close() }()

	for _, ref := range refs {
		if _, err := stmt.ExecContext(ctx, ref.OwnerDigest, ref.RefDigest, ref.MediaType, ref.SizeBytes, now); err != nil {
			return wrapDbError(err, "写入引用关系失败")
		}
	}
	if err := tx.Commit(); err != nil {
		return wrapDbError(err, "提交事务失败")
	}
	return nil
}

// ListRefsByOwner 查询某个 owner 的直接引用列表。
func (s *BlobStore) ListRefsByOwner(ctx context.Context, ownerDigest string) ([]*BlobRef, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT owner_digest, ref_digest, media_type, size_bytes FROM t_blob_ref WHERE owner_digest = ?`,
		ownerDigest)
	if err != nil {
		return nil, wrapDbError(err, "查询引用关系失败")
	}
	defer func() { _ = rows.Close() }()

	refs := make([]*BlobRef, 0, 8)
	for rows.Next() {
		ref := &BlobRef{}
		if err := rows.Scan(&ref.OwnerDigest, &ref.RefDigest, &ref.MediaType, &ref.SizeBytes); err != nil {
			return nil, wrapDbError(err, "扫描引用关系失败")
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapDbError(err, "遍历引用关系失败")
	}
	return refs, nil
}

// DeleteRefsByOwner 删除某个 owner 发出的全部引用边。
func (s *BlobStore) DeleteRefsByOwner(ctx context.Context, ownerDigest string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM t_blob_ref WHERE owner_digest = ?`, ownerDigest)
	if err != nil {
		return wrapDbError(err, "删除引用关系失败")
	}
	return nil
}

// Unreachable 计算不可达数据块摘要列表。
//
// 可达集合 = 所有标签指向的摘要 + 沿 t_blob_ref 递归展开的子摘要。
// 该查询为 GC 的核心逻辑，使用递归 CTE 一次算完。
func (s *BlobStore) Unreachable(ctx context.Context, olderThan time.Time) ([]*model.Blob, error) {
	rows, err := s.db.QueryContext(ctx, `
		WITH RECURSIVE reachable(digest) AS (
			SELECT digest FROM t_tag
			UNION
			SELECT r.ref_digest FROM t_blob_ref r JOIN reachable ON r.owner_digest = reachable.digest
		)
		SELECT `+blobColumnsAliased+` FROM t_blob b
		WHERE b.digest NOT IN (SELECT digest FROM reachable)
		  AND (? IS NULL OR b.created_at < ?)
		ORDER BY b.created_at ASC`, nullableTime(olderThan), nullableTime(olderThan))
	if err != nil {
		return nil, wrapDbError(err, "查询不可达数据块失败")
	}
	defer func() { _ = rows.Close() }()

	blobs := make([]*model.Blob, 0, 64)
	for rows.Next() {
		blob, err := scanBlob(rows)
		if err != nil {
			return nil, err
		}
		blobs = append(blobs, blob)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapDbError(err, "遍历不可达数据块失败")
	}
	return blobs, nil
}

// nullableTime 将零值时间转换为 SQL NULL，用于跳过时间窗口过滤。
func nullableTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC()
}

// Delete 删除数据块记录及其引用边。
func (s *BlobStore) Delete(ctx context.Context, digest string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapDbError(err, "开启事务失败")
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM t_blob_ref WHERE owner_digest = ? OR ref_digest = ?`, digest, digest); err != nil {
		return wrapDbError(err, "删除引用关系失败")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM t_blob WHERE digest = ?`, digest); err != nil {
		return wrapDbError(err, "删除数据块失败")
	}
	if err := tx.Commit(); err != nil {
		return wrapDbError(err, "提交事务失败")
	}
	return nil
}

// Stats 汇总存储统计信息。
type Stats struct {
	// BlobCount 数据块数量。
	BlobCount int64 `json:"blobCount"`
	// TotalBytes 数据块总占用（字节）。
	TotalBytes int64 `json:"totalBytes"`
	// LayerCount 镜像层数量。
	LayerCount int64 `json:"layerCount"`
}

// Stats 统计存储占用。
func (s *BlobStore) Stats(ctx context.Context) (*Stats, error) {
	stats := &Stats{}
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(1), COALESCE(SUM(size_bytes), 0),
			COALESCE(SUM(CASE WHEN kind = 'imageLayer' THEN 1 ELSE 0 END), 0)
		FROM t_blob`).Scan(&stats.BlobCount, &stats.TotalBytes, &stats.LayerCount)
	if err != nil {
		return nil, wrapDbError(err, "统计存储信息失败")
	}
	return stats, nil
}

// scanBlob 扫描数据块实体。
func scanBlob(scanner interface{ Scan(dest ...any) error }) (*model.Blob, error) {
	blob := &model.Blob{}
	err := scanner.Scan(
		&blob.Id, &blob.Digest, &blob.MediaType, &blob.SizeBytes, &blob.Kind,
		&blob.RefCount, &blob.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrapDbError(err, "扫描数据块失败")
	}
	blob.CreatedAt = blob.CreatedAt.UTC()
	return blob, nil
}
