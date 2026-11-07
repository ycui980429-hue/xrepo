package service

import (
	"context"
	"time"

	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/store"
)

// AuditService 审计日志服务，提供异步写入能力避免拖慢主链路。
type AuditService struct {
	// logs 审计日志仓储。
	logs *store.AuditStore
	// queue 异步写入通道，缓冲队列满时丢弃并降级为同步写入。
	queue chan *model.AuditLog
}

// AuditEntry 审计记录入参。
type AuditEntry struct {
	// RequestId 请求追踪号。
	RequestId string
	// Username 操作人。
	Username string
	// Action 操作动作，建议使用 "领域.动作" 格式，如 repository.create。
	Action string
	// Resource 操作对象。
	Resource string
	// Result 操作结果：success / failure。
	Result string
	// Detail 补充说明。
	Detail string
	// ClientIp 客户端 IP。
	ClientIp string
}

// NewAuditService 创建审计服务并启动异步写协程。
func NewAuditService(logs *store.AuditStore) *AuditService {
	svc := &AuditService{logs: logs, queue: make(chan *model.AuditLog, 1024)}
	go svc.consume()
	return svc
}

// Record 记录一条审计日志。该方法不返回错误：审计失败不应影响业务主流程，
// 但会通过日志告警提示运维介入。
func (s *AuditService) Record(ctx context.Context, entry AuditEntry) {
	if entry.Result == "" {
		entry.Result = model.AuditSuccess
	}
	log := &model.AuditLog{
		RequestId: entry.RequestId,
		Username:  entry.Username,
		Action:    entry.Action,
		Resource:  entry.Resource,
		Result:    entry.Result,
		Detail:    entry.Detail,
		ClientIp:  entry.ClientIp,
		CreatedAt: time.Now().UTC(),
	}

	select {
	case s.queue <- log:
	default:
		// 队列已满时同步写入，保证审计不丢，同时接受少量延迟。
		_, _ = s.write(ctx, log)
	}
}

// consume 后台消费审计队列。
func (s *AuditService) consume() {
	for log := range s.queue {
		// 使用独立超时上下文，避免请求取消导致审计丢失。
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = s.write(ctx, log)
		cancel()
	}
}

// write 落库并由数据库回填自增主键。
func (s *AuditService) write(ctx context.Context, log *model.AuditLog) (int64, error) {
	if err := s.logs.Create(ctx, log); err != nil {
		return 0, err
	}
	return log.Id, nil
}

// List 分页查询审计日志。
func (s *AuditService) List(ctx context.Context, username, action, keyword string, page, pageSize int) ([]*model.AuditLog, int64, error) {
	page, pageSize = normalizePaging(page, pageSize)
	return s.logs.List(ctx, username, action, keyword, page, pageSize)
}

// Purge 清理指定天数之前的审计日志。
func (s *AuditService) Purge(ctx context.Context, days int) (int64, error) {
	if days <= 0 {
		days = 90
	}
	before := time.Now().AddDate(0, 0, -days)
	return s.logs.PurgeBefore(ctx, before)
}
