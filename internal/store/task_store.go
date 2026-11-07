package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/xrepo/xrepo/internal/model"
)

// TaskStore 导入任务仓储。
type TaskStore struct {
	db *sql.DB
}

// taskColumns 导入任务查询列清单。
const taskColumns = `id, file_name, file_path, archive_type, target_namespace,
	target_repository, target_tag, overwrite, status, progress,
	total_images, done_images, message, operator, started_at, finished_at, created_at`

// Create 创建导入任务。
func (s *TaskStore) Create(ctx context.Context, task *model.ImportTask) error {
	if task.CreatedAt.IsZero() {
		task.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO t_import_task (id, file_name, file_path, archive_type, target_namespace,
			target_repository, target_tag, overwrite, status, progress,
			total_images, done_images, message, operator, started_at, finished_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		task.Id, task.FileName, task.FilePath, task.ArchiveType, task.TargetNamespace,
		task.TargetRepository, task.TargetTag, boolToInt(task.Overwrite), task.Status, task.Progress,
		task.TotalImages, task.DoneImages, task.Message, task.Operator,
		nullTimePtr(task.StartedAt), nullTimePtr(task.FinishedAt), task.CreatedAt,
	)
	if err != nil {
		return wrapDbError(err, "创建导入任务失败")
	}
	return nil
}

// Get 按任务号查询。
func (s *TaskStore) Get(ctx context.Context, id string) (*model.ImportTask, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM t_import_task WHERE id = ?`, id)
	return scanTask(row)
}

// UpdateProgress 更新任务进度，供异步导入回调。
func (s *TaskStore) UpdateProgress(ctx context.Context, id string, status string, progress, doneImages int, message string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE t_import_task SET status = ?, progress = ?, done_images = ?, message = ? WHERE id = ?`,
		status, progress, doneImages, message, id)
	if err != nil {
		return wrapDbError(err, "更新任务进度失败")
	}
	return ensureAffected(res, "任务不存在")
}

// MarkStarted 标记任务开始执行。
func (s *TaskStore) MarkStarted(ctx context.Context, id string, totalImages int) error {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
		UPDATE t_import_task SET status = ?, total_images = ?, started_at = ? WHERE id = ?`,
		model.TaskStatusRunning, totalImages, now, id)
	if err != nil {
		return wrapDbError(err, "标记任务开始失败")
	}
	return ensureAffected(res, "任务不存在")
}

// MarkFinished 标记任务结束，并写入成功或失败原因。
func (s *TaskStore) MarkFinished(ctx context.Context, id, status string, progress, doneImages int, message string) error {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
		UPDATE t_import_task SET status = ?, progress = ?, done_images = ?, message = ?,
			finished_at = ? WHERE id = ?`,
		status, progress, doneImages, message, now, id)
	if err != nil {
		return wrapDbError(err, "标记任务结束失败")
	}
	return ensureAffected(res, "任务不存在")
}

// List 分页查询任务，status 为空表示全部。
func (s *TaskStore) List(ctx context.Context, status string, page, pageSize int) ([]*model.ImportTask, int64, error) {
	where := ""
	args := make([]any, 0, 1)
	if status != "" {
		where = " WHERE status = ?"
		args = append(args, status)
	}

	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM t_import_task`+where, args...).Scan(&total); err != nil {
		return nil, 0, wrapDbError(err, "统计任务数量失败")
	}

	queryArgs := append(append([]any{}, args...), pageSize, (page-1)*pageSize)
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+taskColumns+` FROM t_import_task`+where+` ORDER BY created_at DESC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, 0, wrapDbError(err, "查询任务列表失败")
	}
	defer func() { _ = rows.Close() }()

	tasks := make([]*model.ImportTask, 0, pageSize)
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, 0, err
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, wrapDbError(err, "遍历任务列表失败")
	}
	return tasks, total, nil
}

// PendingTasks 查询重启后需要恢复的未完成任务。
func (s *TaskStore) PendingTasks(ctx context.Context) ([]*model.ImportTask, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+taskColumns+` FROM t_import_task WHERE status IN (?, ?)`,
		model.TaskStatusPending, model.TaskStatusRunning)
	if err != nil {
		return nil, wrapDbError(err, "查询未完成任务失败")
	}
	defer func() { _ = rows.Close() }()

	tasks := make([]*model.ImportTask, 0, 4)
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapDbError(err, "遍历未完成任务失败")
	}
	return tasks, nil
}

// scanTask 扫描导入任务实体。
func scanTask(scanner interface{ Scan(dest ...any) error }) (*model.ImportTask, error) {
	task := &model.ImportTask{}
	var (
		startedAt, finishedAt sql.NullTime
		overwrite             int
	)

	err := scanner.Scan(
		&task.Id, &task.FileName, &task.FilePath, &task.ArchiveType, &task.TargetNamespace,
		&task.TargetRepository, &task.TargetTag, &overwrite,
		&task.Status, &task.Progress, &task.TotalImages, &task.DoneImages, &task.Message,
		&task.Operator, &startedAt, &finishedAt, &task.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrapDbError(err, "扫描任务数据失败")
	}
	task.Overwrite = overwrite == 1
	if startedAt.Valid {
		value := startedAt.Time.UTC()
		task.StartedAt = &value
	}
	if finishedAt.Valid {
		value := finishedAt.Time.UTC()
		task.FinishedAt = &value
	}
	task.CreatedAt = task.CreatedAt.UTC()
	return task, nil
}
