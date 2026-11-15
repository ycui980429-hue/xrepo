package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/xrepo/xrepo/internal/model"
)

// ContainerStore 容器部署记录仓储。
//
// 职责边界：本仓储只保存「部署意图」（用户声明要什么），
// 运行时的真实状态由 service 层同步后回写，避免两处状态互相覆盖。
type ContainerStore struct {
	db *sql.DB
}

// containerColumns 容器记录查询列清单。
const containerColumns = `id, name, runtime_id, image, repository, tag, state, status,
	cpu_limit, memory_limit_mb, disk_limit_mb, pids_limit,
	ports_json, mounts_json, env_json, command_json,
	restart_policy, network_mode, auto_remove, operator, created_at, updated_at`

// Create 新增容器记录。
func (s *ContainerStore) Create(ctx context.Context, container *model.Container) error {
	now := time.Now().UTC()
	container.CreatedAt = now
	container.UpdatedAt = now

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO t_container (id, name, runtime_id, image, repository, tag, state, status,
			cpu_limit, memory_limit_mb, disk_limit_mb, pids_limit,
			ports_json, mounts_json, env_json, command_json,
			restart_policy, network_mode, auto_remove, operator, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		container.Id, container.Name, container.RuntimeId, container.Image,
		container.Repository, container.Tag, container.State, container.Status,
		container.CpuLimit, container.MemoryLimitMb, container.DiskLimitMb, container.PidsLimit,
		container.PortsJson, container.MountsJson, container.EnvJson, container.CommandJson,
		container.RestartPolicy, container.NetworkMode, boolToInt(container.AutoRemove),
		container.Operator, container.CreatedAt, container.UpdatedAt,
	)
	if err != nil {
		return wrapDbError(err, "创建容器记录失败")
	}
	return nil
}

// GetByName 按容器名查询记录，不存在时返回 nil。
func (s *ContainerStore) GetByName(ctx context.Context, name string) (*model.Container, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+containerColumns+` FROM t_container WHERE name = ?`, name)
	return scanContainer(row)
}

// GetById 按主键查询记录。
func (s *ContainerStore) GetById(ctx context.Context, id string) (*model.Container, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+containerColumns+` FROM t_container WHERE id = ?`, id)
	return scanContainer(row)
}

// GetByRuntimeId 按运行时容器 ID 查询记录。
func (s *ContainerStore) GetByRuntimeId(ctx context.Context, runtimeId string) (*model.Container, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+containerColumns+` FROM t_container WHERE runtime_id = ?`, runtimeId)
	return scanContainer(row)
}

// UpdateRuntime 更新运行时相关字段（ID、状态、可读状态）。
func (s *ContainerStore) UpdateRuntime(ctx context.Context, id, runtimeId, state, status string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE t_container SET runtime_id = ?, state = ?, status = ?, updated_at = ?
		WHERE id = ?`,
		runtimeId, state, status, time.Now().UTC(), id)
	if err != nil {
		return wrapDbError(err, "更新容器状态失败")
	}
	return ensureAffected(res, "容器记录不存在")
}

// UpdateState 只更新状态字段，供同步任务批量调用。
func (s *ContainerStore) UpdateState(ctx context.Context, id, state, status string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE t_container SET state = ?, status = ?, updated_at = ? WHERE id = ?`,
		state, status, time.Now().UTC(), id)
	if err != nil {
		return wrapDbError(err, "更新容器状态失败")
	}
	return ensureAffected(res, "容器记录不存在")
}

// Delete 删除容器记录。
// UpdateName 更新容器名（rename 场景）。
func (s *ContainerStore) UpdateName(ctx context.Context, id, name string) error {
	_, err := s.db.ExecContext(ctx,
		"UPDATE t_container SET name = ? WHERE id = ?", name, id)
	return err
}

func (s *ContainerStore) Delete(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM t_container WHERE id = ?`, id)
	if err != nil {
		return wrapDbError(err, "删除容器记录失败")
	}
	return ensureAffected(res, "容器记录不存在")
}

// List 分页查询容器记录，支持状态与关键词过滤。
func (s *ContainerStore) List(ctx context.Context, state, keyword string, page, pageSize int) ([]*model.Container, int64, error) {
	where, args := buildContainerWhere(state, keyword)

	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM t_container`+where, args...).Scan(&total); err != nil {
		return nil, 0, wrapDbError(err, "统计容器数量失败")
	}

	queryArgs := append(append([]any{}, args...), pageSize, (page-1)*pageSize)
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+containerColumns+` FROM t_container`+where+
			` ORDER BY created_at DESC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, 0, wrapDbError(err, "查询容器列表失败")
	}
	defer func() { _ = rows.Close() }()

	containers := make([]*model.Container, 0, pageSize)
	for rows.Next() {
		container, err := scanContainer(rows)
		if err != nil {
			return nil, 0, err
		}
		containers = append(containers, container)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, wrapDbError(err, "遍历容器列表失败")
	}
	return containers, total, nil
}

// ListAll 返回全部容器记录，供同步任务遍历。
func (s *ContainerStore) ListAll(ctx context.Context) ([]*model.Container, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+containerColumns+` FROM t_container ORDER BY created_at DESC`)
	if err != nil {
		return nil, wrapDbError(err, "查询全部容器失败")
	}
	defer func() { _ = rows.Close() }()

	containers := make([]*model.Container, 0, 16)
	for rows.Next() {
		container, err := scanContainer(rows)
		if err != nil {
			return nil, err
		}
		containers = append(containers, container)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapDbError(err, "遍历容器失败")
	}
	return containers, nil
}

// CountAll 统计容器记录总数。
func (s *ContainerStore) CountAll(ctx context.Context) (int64, error) {
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM t_container`).Scan(&total); err != nil {
		return 0, wrapDbError(err, "统计容器数量失败")
	}
	return total, nil
}

// CountByState 按状态统计容器数量，用于概览面板。
func (s *ContainerStore) CountByState(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT state, COUNT(1) FROM t_container GROUP BY state`)
	if err != nil {
		return nil, wrapDbError(err, "统计容器状态失败")
	}
	defer func() { _ = rows.Close() }()

	result := make(map[string]int64, 6)
	for rows.Next() {
		var state string
		var count int64
		if err := rows.Scan(&state, &count); err != nil {
			return nil, wrapDbError(err, "扫描容器状态统计失败")
		}
		result[state] = count
	}
	if err := rows.Err(); err != nil {
		return nil, wrapDbError(err, "遍历容器状态统计失败")
	}
	return result, nil
}

// buildContainerWhere 构造容器列表查询条件。
func buildContainerWhere(state, keyword string) (string, []any) {
	conditions := make([]string, 0, 2)
	args := make([]any, 0, 2)

	if v := strings.TrimSpace(state); v != "" {
		conditions = append(conditions, `state = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(keyword); v != "" {
		conditions = append(conditions, `(name LIKE ? OR image LIKE ? OR repository LIKE ?)`)
		args = append(args, "%"+v+"%", "%"+v+"%", "%"+v+"%")
	}
	if len(conditions) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conditions, " AND "), args
}

// scanContainer 扫描容器记录。
func scanContainer(scanner interface{ Scan(dest ...any) error }) (*model.Container, error) {
	container := &model.Container{}
	var autoRemove int

	err := scanner.Scan(
		&container.Id, &container.Name, &container.RuntimeId, &container.Image,
		&container.Repository, &container.Tag, &container.State, &container.Status,
		&container.CpuLimit, &container.MemoryLimitMb, &container.DiskLimitMb, &container.PidsLimit,
		&container.PortsJson, &container.MountsJson, &container.EnvJson, &container.CommandJson,
		&container.RestartPolicy, &container.NetworkMode, &autoRemove,
		&container.Operator, &container.CreatedAt, &container.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrapDbError(err, "扫描容器数据失败")
	}
	container.AutoRemove = autoRemove == 1
	container.CreatedAt = container.CreatedAt.UTC()
	container.UpdatedAt = container.UpdatedAt.UTC()
	return container, nil
}
