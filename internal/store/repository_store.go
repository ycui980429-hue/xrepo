package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/xrepo/xrepo/internal/model"
)

// RepositoryStore 仓库与标签仓储。二者关联紧密，合并到同一仓储便于事务操作。
type RepositoryStore struct {
	db *sql.DB
}

// repoColumns 仓库查询列清单。
const repoColumns = `id, name, namespace, description, visibility, pull_count,
	tags_count, size_bytes, created_by, created_at, updated_at`

// tagColumns 标签查询列清单。
const tagColumns = `id, repository_id, repository_name, name, digest, media_type,
	size_bytes, platform, architecture, os, pushed_by, created_at, updated_at`

// Create 新增仓库。
func (s *RepositoryStore) Create(ctx context.Context, repo *model.Repository) error {
	now := time.Now().UTC()
	repo.CreatedAt = now
	repo.UpdatedAt = now

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO t_repository (id, name, namespace, description, visibility, pull_count,
			tags_count, size_bytes, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		repo.Id, repo.Name, repo.Namespace, repo.Description, repo.Visibility, repo.PullCount,
		repo.TagsCount, repo.SizeBytes, repo.CreatedBy, repo.CreatedAt, repo.UpdatedAt,
	)
	if err != nil {
		return wrapDbError(err, "新增仓库失败")
	}
	return nil
}

// GetByName 按仓库全名查询，不存在时返回 nil。
func (s *RepositoryStore) GetByName(ctx context.Context, name string) (*model.Repository, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+repoColumns+` FROM t_repository WHERE name = ?`, name)
	return scanRepository(row)
}

// GetById 按主键查询仓库，不存在时返回 nil。
func (s *RepositoryStore) GetById(ctx context.Context, id string) (*model.Repository, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+repoColumns+` FROM t_repository WHERE id = ?`, id)
	return scanRepository(row)
}

// Ensure 保证仓库存在：已存在则直接返回，不存在则创建。
// 该方法用于镜像推送链路，需保证并发安全（依赖唯一索引 + 冲突后重查）。
func (s *RepositoryStore) Ensure(ctx context.Context, name, createdBy string) (*model.Repository, error) {
	repo, err := s.GetByName(ctx, name)
	if err != nil {
		return nil, err
	}
	if repo != nil {
		return repo, nil
	}

	repo = &model.Repository{
		Id:         newId(),
		Name:       name,
		Namespace:  namespaceOf(name),
		Visibility: model.VisibilityPrivate,
		CreatedBy:  createdBy,
	}
	if err := s.Create(ctx, repo); err != nil {
		// 并发创建时唯一索引冲突，重查一次即可。
		existing, getErr := s.GetByName(ctx, name)
		if getErr == nil && existing != nil {
			return existing, nil
		}
		return nil, err
	}
	return repo, nil
}

// Update 更新仓库可编辑字段（描述、可见性）。
func (s *RepositoryStore) Update(ctx context.Context, repo *model.Repository) error {
	repo.UpdatedAt = time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`UPDATE t_repository SET description = ?, visibility = ?, updated_at = ? WHERE id = ?`,
		repo.Description, repo.Visibility, repo.UpdatedAt, repo.Id,
	)
	if err != nil {
		return wrapDbError(err, "更新仓库失败")
	}
	return ensureAffected(res, "仓库不存在")
}

// Delete 删除仓库及其全部标签，事务保证一致性。
func (s *RepositoryStore) Delete(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapDbError(err, "开启事务失败")
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM t_tag WHERE repository_id = ?`, id); err != nil {
		return wrapDbError(err, "删除仓库标签失败")
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM t_repository WHERE id = ?`, id)
	if err != nil {
		return wrapDbError(err, "删除仓库失败")
	}
	if err := ensureAffected(res, "仓库不存在"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return wrapDbError(err, "提交事务失败")
	}
	return nil
}

// List 分页查询仓库，支持关键词与可见性过滤。
func (s *RepositoryStore) List(ctx context.Context, keyword, visibility string, page, pageSize int) ([]*model.Repository, int64, error) {
	where, args := buildRepoWhere(keyword, visibility)

	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM t_repository`+where, args...).Scan(&total); err != nil {
		return nil, 0, wrapDbError(err, "统计仓库数量失败")
	}

	queryArgs := append(append([]any{}, args...), pageSize, (page-1)*pageSize)
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+repoColumns+` FROM t_repository`+where+` ORDER BY updated_at DESC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, 0, wrapDbError(err, "查询仓库列表失败")
	}
	defer func() { _ = rows.Close() }()

	repos := make([]*model.Repository, 0, pageSize)
	for rows.Next() {
		repo, err := scanRepository(rows)
		if err != nil {
			return nil, 0, err
		}
		repos = append(repos, repo)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, wrapDbError(err, "遍历仓库列表失败")
	}
	return repos, total, nil
}

// IncrementPullCount 拉取计数自增，用于热度统计。
func (s *RepositoryStore) IncrementPullCount(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE t_repository SET pull_count = pull_count + 1 WHERE id = ?`, id)
	if err != nil {
		return wrapDbError(err, "更新拉取计数失败")
	}
	return nil
}

// RefreshStats 重新计算仓库的标签数量与占用空间。
// 占用空间按“标签可达的 blob 去重汇总”计算：先取仓库全部标签摘要，
// 再沿 t_blob_ref 递归展开子 blob，最后求和，避免重复计算共享层。
func (s *RepositoryStore) RefreshStats(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE t_repository SET
			tags_count = (SELECT COUNT(1) FROM t_tag WHERE repository_id = ?),
			size_bytes = (
				WITH RECURSIVE reachable(digest) AS (
					SELECT digest FROM t_tag WHERE repository_id = ?
					UNION
					SELECT r.ref_digest FROM t_blob_ref r JOIN reachable ON r.owner_digest = reachable.digest
				)
				SELECT COALESCE(SUM(b.size_bytes), 0) FROM t_blob b
				JOIN reachable ON b.digest = reachable.digest
			)
		WHERE id = ?`, id, id, id)
	if err != nil {
		return wrapDbError(err, "刷新仓库统计失败")
	}
	return nil
}

// UpsertTag 新增或更新标签指向，保证同一仓库内标签唯一。
func (s *RepositoryStore) UpsertTag(ctx context.Context, tag *model.Tag) error {
	now := time.Now().UTC()

	var existingId string
	var createdAt time.Time
	err := s.db.QueryRowContext(ctx,
		`SELECT id, created_at FROM t_tag WHERE repository_id = ? AND name = ?`,
		tag.RepositoryId, tag.Name).Scan(&existingId, &createdAt)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		tag.CreatedAt = now
		tag.UpdatedAt = now
		_, err = s.db.ExecContext(ctx, `
			INSERT INTO t_tag (id, repository_id, repository_name, name, digest, media_type,
				size_bytes, platform, architecture, os, pushed_by, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			tag.Id, tag.RepositoryId, tag.RepositoryName, tag.Name, tag.Digest, tag.MediaType,
			tag.SizeBytes, tag.Platform, tag.Architecture, tag.Os, tag.PushedBy, tag.CreatedAt, tag.UpdatedAt,
		)
		if err != nil {
			return wrapDbError(err, "新增标签失败")
		}
		return nil
	case err != nil:
		return wrapDbError(err, "查询标签失败")
	}

	tag.Id = existingId
	tag.CreatedAt = createdAt.UTC()
	tag.UpdatedAt = now
	_, err = s.db.ExecContext(ctx, `
		UPDATE t_tag SET digest = ?, media_type = ?, size_bytes = ?, platform = ?,
			architecture = ?, os = ?, pushed_by = ?, updated_at = ?
		WHERE id = ?`,
		tag.Digest, tag.MediaType, tag.SizeBytes, tag.Platform,
		tag.Architecture, tag.Os, tag.PushedBy, tag.UpdatedAt, tag.Id,
	)
	if err != nil {
		return wrapDbError(err, "更新标签失败")
	}
	return nil
}

// GetTag 按仓库名与标签名查询标签，不存在时返回 nil。
func (s *RepositoryStore) GetTag(ctx context.Context, repositoryName, tagName string) (*model.Tag, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+tagColumns+` FROM t_tag WHERE repository_name = ? AND name = ?`, repositoryName, tagName)
	return scanTag(row)
}

// GetTagByDigest 按仓库名与摘要查询标签，用于 digest 拉取与去重判断。
func (s *RepositoryStore) GetTagByDigest(ctx context.Context, repositoryName, digest string) (*model.Tag, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+tagColumns+` FROM t_tag WHERE repository_name = ? AND digest = ? LIMIT 1`,
		repositoryName, digest)
	return scanTag(row)
}

// ListTags 分页查询某仓库下的标签。
func (s *RepositoryStore) ListTags(ctx context.Context, repositoryName string, page, pageSize int) ([]*model.Tag, int64, error) {
	var total int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM t_tag WHERE repository_name = ?`, repositoryName).Scan(&total); err != nil {
		return nil, 0, wrapDbError(err, "统计标签数量失败")
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT `+tagColumns+` FROM t_tag WHERE repository_name = ?
		 ORDER BY updated_at DESC LIMIT ? OFFSET ?`,
		repositoryName, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, wrapDbError(err, "查询标签列表失败")
	}
	defer func() { _ = rows.Close() }()

	tags := make([]*model.Tag, 0, pageSize)
	for rows.Next() {
		tag, err := scanTag(rows)
		if err != nil {
			return nil, 0, err
		}
		tags = append(tags, tag)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, wrapDbError(err, "遍历标签列表失败")
	}
	return tags, total, nil
}

// DeleteTag 删除指定标签。
func (s *RepositoryStore) DeleteTag(ctx context.Context, repositoryName, tagName string) error {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM t_tag WHERE repository_name = ? AND name = ?`, repositoryName, tagName)
	if err != nil {
		return wrapDbError(err, "删除标签失败")
	}
	return ensureAffected(res, "标签不存在")
}

// DeleteTagsByDigest 删除指向指定摘要的全部标签，用于删除整个镜像。
func (s *RepositoryStore) DeleteTagsByDigest(ctx context.Context, repositoryName, digest string) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM t_tag WHERE repository_name = ? AND digest = ?`, repositoryName, digest)
	if err != nil {
		return 0, wrapDbError(err, "删除镜像标签失败")
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, wrapDbError(err, "获取影响行数失败")
	}
	return affected, nil
}

// CountAll 统计仓库总数。
func (s *RepositoryStore) CountAll(ctx context.Context) (int64, error) {
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM t_repository`).Scan(&total); err != nil {
		return 0, wrapDbError(err, "统计仓库数量失败")
	}
	return total, nil
}

// buildRepoWhere 构造仓库列表查询条件。
func buildRepoWhere(keyword, visibility string) (string, []any) {
	conditions := make([]string, 0, 2)
	args := make([]any, 0, 2)

	if kw := strings.TrimSpace(keyword); kw != "" {
		conditions = append(conditions, `(name LIKE ? OR description LIKE ?)`)
		args = append(args, "%"+kw+"%", "%"+kw+"%")
	}
	if v := strings.TrimSpace(visibility); v != "" {
		conditions = append(conditions, `visibility = ?`)
		args = append(args, v)
	}
	if len(conditions) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conditions, " AND "), args
}

// scanRepository 扫描仓库实体。
func scanRepository(scanner interface{ Scan(dest ...any) error }) (*model.Repository, error) {
	repo := &model.Repository{}
	err := scanner.Scan(
		&repo.Id, &repo.Name, &repo.Namespace, &repo.Description, &repo.Visibility,
		&repo.PullCount, &repo.TagsCount, &repo.SizeBytes, &repo.CreatedBy,
		&repo.CreatedAt, &repo.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrapDbError(err, "扫描仓库数据失败")
	}
	repo.CreatedAt = repo.CreatedAt.UTC()
	repo.UpdatedAt = repo.UpdatedAt.UTC()
	return repo, nil
}

// scanTag 扫描标签实体。
func scanTag(scanner interface{ Scan(dest ...any) error }) (*model.Tag, error) {
	tag := &model.Tag{}
	err := scanner.Scan(
		&tag.Id, &tag.RepositoryId, &tag.RepositoryName, &tag.Name, &tag.Digest, &tag.MediaType,
		&tag.SizeBytes, &tag.Platform, &tag.Architecture, &tag.Os, &tag.PushedBy,
		&tag.CreatedAt, &tag.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrapDbError(err, "扫描标签数据失败")
	}
	tag.CreatedAt = tag.CreatedAt.UTC()
	tag.UpdatedAt = tag.UpdatedAt.UTC()
	return tag, nil
}
