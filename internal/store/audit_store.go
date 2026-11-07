package store

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/xrepo/xrepo/internal/model"
)

// AuditStore 审计日志仓储。
type AuditStore struct {
	db *sql.DB
}

// auditColumns 审计日志查询列清单。
const auditColumns = `id, request_id, username, action, resource, result, detail, client_ip, created_at`

// Create 写入一条审计日志。
func (s *AuditStore) Create(ctx context.Context, log *model.AuditLog) error {
	if log.CreatedAt.IsZero() {
		log.CreatedAt = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO t_audit_log (request_id, username, action, resource, result, detail, client_ip, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		log.RequestId, log.Username, log.Action, log.Resource, log.Result, log.Detail, log.ClientIp, log.CreatedAt,
	)
	if err != nil {
		return wrapDbError(err, "写入审计日志失败")
	}
	id, err := res.LastInsertId()
	if err != nil {
		return wrapDbError(err, "获取审计日志主键失败")
	}
	log.Id = id
	return nil
}

// List 分页查询审计日志，支持用户名、动作与资源关键词过滤。
func (s *AuditStore) List(ctx context.Context, username, action, keyword string, page, pageSize int) ([]*model.AuditLog, int64, error) {
	where, args := buildAuditWhere(username, action, keyword)

	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM t_audit_log`+where, args...).Scan(&total); err != nil {
		return nil, 0, wrapDbError(err, "统计审计日志数量失败")
	}

	queryArgs := append(append([]any{}, args...), pageSize, (page-1)*pageSize)
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+auditColumns+` FROM t_audit_log`+where+` ORDER BY id DESC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, 0, wrapDbError(err, "查询审计日志失败")
	}
	defer func() { _ = rows.Close() }()

	logs := make([]*model.AuditLog, 0, pageSize)
	for rows.Next() {
		item := &model.AuditLog{}
		if err := rows.Scan(&item.Id, &item.RequestId, &item.Username, &item.Action, &item.Resource,
			&item.Result, &item.Detail, &item.ClientIp, &item.CreatedAt); err != nil {
			return nil, 0, wrapDbError(err, "扫描审计日志失败")
		}
		item.CreatedAt = item.CreatedAt.UTC()
		logs = append(logs, item)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, wrapDbError(err, "遍历审计日志失败")
	}
	return logs, total, nil
}

// PurgeBefore 清理指定时间之前的审计日志，返回删除条数。
func (s *AuditStore) PurgeBefore(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM t_audit_log WHERE created_at < ?`, before.UTC())
	if err != nil {
		return 0, wrapDbError(err, "清理审计日志失败")
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, wrapDbError(err, "获取影响行数失败")
	}
	return affected, nil
}

// buildAuditWhere 构造审计日志查询条件。
func buildAuditWhere(username, action, keyword string) (string, []any) {
	conditions := make([]string, 0, 3)
	args := make([]any, 0, 3)

	if v := strings.TrimSpace(username); v != "" {
		conditions = append(conditions, `username = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(action); v != "" {
		conditions = append(conditions, `action = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(keyword); v != "" {
		conditions = append(conditions, `(resource LIKE ? OR detail LIKE ?)`)
		args = append(args, "%"+v+"%", "%"+v+"%")
	}
	if len(conditions) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conditions, " AND "), args
}
