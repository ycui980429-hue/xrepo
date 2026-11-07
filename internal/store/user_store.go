package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xrepo/xrepo/internal/model"
)

// UserStore 用户仓储。
type UserStore struct {
	db *sql.DB
}

// userColumns 查询列清单，保持与 scanUser 顺序一致。
const userColumns = `id, username, password_hash, display_name, role, enabled,
	fail_count, locked_until, last_login_at, created_at, updated_at`

// Create 新增用户。
func (s *UserStore) Create(ctx context.Context, user *model.User) error {
	now := time.Now().UTC()
	user.CreatedAt = now
	user.UpdatedAt = now

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO t_user (id, username, password_hash, display_name, role, enabled,
			fail_count, locked_until, last_login_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		user.Id, user.Username, user.PasswordHash, user.DisplayName, user.Role, boolToInt(user.Enabled),
		user.FailCount, nullTimePtr(user.LockedUntil), nullTimePtr(user.LastLoginAt), user.CreatedAt, user.UpdatedAt,
	)
	if err != nil {
		return wrapDbError(err, "新增用户失败")
	}
	return nil
}

// GetById 按主键查询用户，不存在时返回 nil 且 error 为 nil。
func (s *UserStore) GetById(ctx context.Context, id string) (*model.User, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM t_user WHERE id = ?`, id)
	return scanUser(row)
}

// GetByUsername 按用户名查询用户，不存在时返回 nil 且 error 为 nil。
func (s *UserStore) GetByUsername(ctx context.Context, username string) (*model.User, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM t_user WHERE username = ?`, username)
	return scanUser(row)
}

// Update 更新用户可变字段（不含密码），整体覆盖写入。
func (s *UserStore) Update(ctx context.Context, user *model.User) error {
	user.UpdatedAt = time.Now().UTC()

	res, err := s.db.ExecContext(ctx, `
		UPDATE t_user SET display_name = ?, role = ?, enabled = ?, fail_count = ?,
			locked_until = ?, last_login_at = ?, updated_at = ?
		WHERE id = ?`,
		user.DisplayName, user.Role, boolToInt(user.Enabled), user.FailCount,
		nullTimePtr(user.LockedUntil), nullTimePtr(user.LastLoginAt), user.UpdatedAt, user.Id,
	)
	if err != nil {
		return wrapDbError(err, "更新用户失败")
	}
	return ensureAffected(res, "用户不存在")
}

// UpdatePassword 更新密码哈希，同时重置失败计数与锁定状态。
func (s *UserStore) UpdatePassword(ctx context.Context, id, passwordHash string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE t_user SET password_hash = ?, fail_count = 0, locked_until = NULL, updated_at = ? WHERE id = ?`,
		passwordHash, time.Now().UTC(), id,
	)
	if err != nil {
		return wrapDbError(err, "更新密码失败")
	}
	return ensureAffected(res, "用户不存在")
}

// Delete 删除用户。
func (s *UserStore) Delete(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM t_user WHERE id = ?`, id)
	if err != nil {
		return wrapDbError(err, "删除用户失败")
	}
	return ensureAffected(res, "用户不存在")
}

// List 分页查询用户，keyword 按用户名与显示名模糊匹配。
func (s *UserStore) List(ctx context.Context, keyword string, page, pageSize int) ([]*model.User, int64, error) {
	where, args := buildUserWhere(keyword)

	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM t_user`+where, args...).Scan(&total); err != nil {
		return nil, 0, wrapDbError(err, "统计用户数量失败")
	}

	args = append(args, pageSize, (page-1)*pageSize)
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+userColumns+` FROM t_user`+where+` ORDER BY created_at ASC LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, 0, wrapDbError(err, "查询用户列表失败")
	}
	defer func() { _ = rows.Close() }()

	users := make([]*model.User, 0, pageSize)
	for rows.Next() {
		user, err := scanUser(rows)
		if err != nil {
			return nil, 0, err
		}
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, wrapDbError(err, "遍历用户列表失败")
	}
	return users, total, nil
}

// CountAll 统计用户总数，用于判断是否首次启动。
func (s *UserStore) CountAll(ctx context.Context) (int64, error) {
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM t_user`).Scan(&total); err != nil {
		return 0, wrapDbError(err, "统计用户数量失败")
	}
	return total, nil
}

// buildUserWhere 构造用户列表查询条件。
func buildUserWhere(keyword string) (string, []any) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return "", nil
	}
	return ` WHERE (username LIKE ? OR display_name LIKE ?)`,
		[]any{"%" + keyword + "%", "%" + keyword + "%"}
}

// scanUser 从行结果扫描用户实体。
func scanUser(scanner interface{ Scan(dest ...any) error }) (*model.User, error) {
	var (
		user        = &model.User{}
		enabled     int
		lockedUntil sql.NullTime
		lastLoginAt sql.NullTime
	)
	err := scanner.Scan(
		&user.Id, &user.Username, &user.PasswordHash, &user.DisplayName, &user.Role, &enabled,
		&user.FailCount, &lockedUntil, &lastLoginAt, &user.CreatedAt, &user.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrapDbError(err, "扫描用户数据失败")
	}
	user.Enabled = enabled == 1
	if lockedUntil.Valid {
		value := lockedUntil.Time.UTC()
		user.LockedUntil = &value
	}
	if lastLoginAt.Valid {
		value := lastLoginAt.Time.UTC()
		user.LastLoginAt = &value
	}
	user.CreatedAt = user.CreatedAt.UTC()
	user.UpdatedAt = user.UpdatedAt.UTC()
	return user, nil
}

// boolToInt 将布尔值转换为 SQLite 整型。
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// wrapDbError 包装数据库错误并附带上下文。
func wrapDbError(err error, context string) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", context, err)
}

// ensureAffected 校验影响行数，未命中时返回业务语义错误。
func ensureAffected(res sql.Result, notFoundMsg string) error {
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("获取影响行数失败: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("%s", notFoundMsg)
	}
	return nil
}
