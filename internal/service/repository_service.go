package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/store"
)

// RepositoryService 仓库管理服务。
type RepositoryService struct {
	// repos 仓库仓储。
	repos *store.RepositoryStore
	// audit 审计服务。
	audit *AuditService
}

// NewRepositoryService 创建仓库服务。
func NewRepositoryService(repos *store.RepositoryStore, audit *AuditService) *RepositoryService {
	return &RepositoryService{repos: repos, audit: audit}
}

// CreateRepositoryRequest 创建仓库请求参数。
type CreateRepositoryRequest struct {
	// Name 仓库全名，支持 library/nginx 或单段 nginx。
	Name string `json:"name" binding:"required"`
	// Description 描述。
	Description string `json:"description"`
	// Visibility 可见性：private / public，默认 private。
	Visibility string `json:"visibility"`
}

// Create 创建仓库。
func (s *RepositoryService) Create(ctx context.Context, req CreateRepositoryRequest, operator string, clientIp string) (*model.Repository, error) {
	name, err := normalizeRepositoryName(req.Name)
	if err != nil {
		return nil, err
	}

	visibility := req.Visibility
	if visibility == "" {
		visibility = model.VisibilityPrivate
	}
	if visibility != model.VisibilityPrivate && visibility != model.VisibilityPublic {
		return nil, errs.Newf(codes.ParamInvalid, "visibility 取值仅支持 private 或 public")
	}

	existing, err := s.repos.GetByName(ctx, name)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	if existing != nil {
		return nil, errs.Newf(codes.Conflict, "仓库 %s 已存在", name)
	}

	repo := &model.Repository{
		Id:          uuid.NewString(),
		Name:        name,
		Namespace:   namespaceOfName(name),
		Description: strings.TrimSpace(req.Description),
		Visibility:  visibility,
		CreatedBy:   operator,
	}
	if err := s.repos.Create(ctx, repo); err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}

	s.audit.Record(ctx, AuditEntry{
		Username: operator, Action: "repository.create", Resource: name,
		Result: model.AuditSuccess, ClientIp: clientIp,
	})
	return repo, nil
}

// UpdateRepositoryRequest 更新仓库请求参数。
type UpdateRepositoryRequest struct {
	// Description 描述，空字符串表示清空。
	Description *string `json:"description"`
	// Visibility 可见性。
	Visibility string `json:"visibility"`
}

// Update 更新仓库描述与可见性。
func (s *RepositoryService) Update(ctx context.Context, name string, req UpdateRepositoryRequest, operator, clientIp string) (*model.Repository, error) {
	repo, err := s.Get(ctx, name)
	if err != nil {
		return nil, err
	}

	if req.Description != nil {
		repo.Description = strings.TrimSpace(*req.Description)
	}
	if req.Visibility != "" {
		if req.Visibility != model.VisibilityPrivate && req.Visibility != model.VisibilityPublic {
			return nil, errs.Newf(codes.ParamInvalid, "visibility 取值仅支持 private 或 public")
		}
		repo.Visibility = req.Visibility
	}
	if err := s.repos.Update(ctx, repo); err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}

	s.audit.Record(ctx, AuditEntry{
		Username: operator, Action: "repository.update", Resource: name, ClientIp: clientIp,
	})
	return repo, nil
}

// Delete 删除仓库及其全部标签。
func (s *RepositoryService) Delete(ctx context.Context, name, operator, clientIp string) error {
	repo, err := s.Get(ctx, name)
	if err != nil {
		return err
	}
	if err := s.repos.Delete(ctx, repo.Id); err != nil {
		return errs.Wrap(codes.DatabaseError, err)
	}

	s.audit.Record(ctx, AuditEntry{
		Username: operator, Action: "repository.delete", Resource: name, ClientIp: clientIp,
	})
	return nil
}

// Get 查询仓库。
func (s *RepositoryService) Get(ctx context.Context, name string) (*model.Repository, error) {
	normalized, err := normalizeRepositoryName(name)
	if err != nil {
		return nil, err
	}
	repo, err := s.repos.GetByName(ctx, normalized)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	if repo == nil {
		return nil, errs.Newf(codes.NotFound, "仓库 %s 不存在", normalized)
	}
	return repo, nil
}

// GetOrNil 查询仓库，不存在时返回 nil 且不报错，用于推送链路的惰性创建。
func (s *RepositoryService) GetOrNil(ctx context.Context, name string) (*model.Repository, error) {
	normalized, err := normalizeRepositoryName(name)
	if err != nil {
		return nil, err
	}
	repo, err := s.repos.GetByName(ctx, normalized)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	return repo, nil
}

// Ensure 确保仓库存在，不存在时自动创建，用于镜像推送与导入。
func (s *RepositoryService) Ensure(ctx context.Context, name, operator string) (*model.Repository, error) {
	normalized, err := normalizeRepositoryName(name)
	if err != nil {
		return nil, err
	}
	repo, err := s.repos.Ensure(ctx, normalized, operator)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	return repo, nil
}

// List 分页查询仓库。
func (s *RepositoryService) List(ctx context.Context, keyword, visibility string, page, pageSize int) ([]*model.Repository, int64, error) {
	page, pageSize = normalizePaging(page, pageSize)
	repos, total, err := s.repos.List(ctx, keyword, visibility, page, pageSize)
	if err != nil {
		return nil, 0, errs.Wrap(codes.DatabaseError, err)
	}
	return repos, total, nil
}

// RefreshStats 刷新仓库统计信息。
func (s *RepositoryService) RefreshStats(ctx context.Context, repositoryId string) error {
	if err := s.repos.RefreshStats(ctx, repositoryId); err != nil {
		return errs.Wrap(codes.DatabaseError, err)
	}
	return nil
}

// ListTags 分页查询仓库标签。
func (s *RepositoryService) ListTags(ctx context.Context, name string, page, pageSize int) ([]*model.Tag, int64, error) {
	normalized, err := normalizeRepositoryName(name)
	if err != nil {
		return nil, 0, err
	}
	page, pageSize = normalizePaging(page, pageSize)
	tags, total, err := s.repos.ListTags(ctx, normalized, page, pageSize)
	if err != nil {
		return nil, 0, errs.Wrap(codes.DatabaseError, err)
	}
	return tags, total, nil
}

// DeleteTag 删除标签，并刷新仓库统计。
func (s *RepositoryService) DeleteTag(ctx context.Context, name, tag, operator, clientIp string) error {
	normalized, err := normalizeRepositoryName(name)
	if err != nil {
		return err
	}
	repo, err := s.Get(ctx, normalized)
	if err != nil {
		return err
	}

	existing, err := s.repos.GetTag(ctx, normalized, tag)
	if err != nil {
		return errs.Wrap(codes.DatabaseError, err)
	}
	if existing == nil {
		return errs.Newf(codes.NotFound, "标签 %s:%s 不存在", normalized, tag)
	}

	if err := s.repos.DeleteTag(ctx, normalized, tag); err != nil {
		return errs.Wrap(codes.DatabaseError, err)
	}
	_ = s.repos.RefreshStats(ctx, repo.Id)

	s.audit.Record(ctx, AuditEntry{
		Username: operator, Action: "tag.delete", Resource: normalized + ":" + tag, ClientIp: clientIp,
	})
	return nil
}

// normalizeRepositoryName 校验并规范化仓库名。
//
// 规则：
//   - 允许 a-z0-9 与分隔符 . _ - / ；
//   - 最多两级（namespace/name），单段名称补 library 前缀；
//   - 长度不超过 128，段长度不超过 64。
func normalizeRepositoryName(name string) (string, error) {
	trimmed := strings.Trim(strings.TrimSpace(name), "/")
	if trimmed == "" {
		return "", errs.Newf(codes.ParamInvalid, "仓库名不能为空")
	}
	if len(trimmed) > 128 {
		return "", errs.Newf(codes.ParamInvalid, "仓库名长度不能超过 128 位")
	}

	segments := strings.Split(trimmed, "/")
	if len(segments) > 2 {
		return "", errs.Newf(codes.ParamInvalid, "仓库名最多支持两级命名空间，如 library/nginx")
	}
	for _, segment := range segments {
		if segment == "" {
			return "", errs.Newf(codes.ParamInvalid, "仓库名不能包含连续的斜杠")
		}
		if len(segment) > 64 {
			return "", errs.Newf(codes.ParamInvalid, "仓库名单段长度不能超过 64 位")
		}
		if !isValidPathSegment(segment) {
			return "", errs.Newf(codes.ParamInvalid,
				"仓库名 %s 含非法字符，仅允许小写字母、数字及 . _ -", segment)
		}
	}

	if len(segments) == 1 {
		return "library/" + segments[0], nil
	}
	return trimmed, nil
}

// isValidPathSegment 校验单段路径合法性：小写字母数字开头结尾，中间可含 . _ -。
func isValidPathSegment(segment string) bool {
	if segment == "" {
		return false
	}
	for i, ch := range segment {
		switch {
		case ch >= 'a' && ch <= 'z':
		case ch >= '0' && ch <= '9':
		case ch == '.' || ch == '_' || ch == '-':
			// 分隔符不能出现在首尾。
			if i == 0 || i == len(segment)-1 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// namespaceOfName 从仓库全名取命名空间。
func namespaceOfName(name string) string {
	parts := strings.SplitN(name, "/", 2)
	if len(parts) < 2 {
		return "library"
	}
	return parts[0]
}

// normalizePaging 规范化分页参数：页码从 1 开始，每页上限 100。
func normalizePaging(page, pageSize int) (int, int) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	return page, pageSize
}

// newEntityId 生成实体主键。
func newEntityId() string {
	return uuid.NewString()
}

// String 辅助生成便于排查的字符串描述。
func describeRepository(repo *model.Repository) string {
	return fmt.Sprintf("%s(%s)", repo.Name, repo.Visibility)
}
