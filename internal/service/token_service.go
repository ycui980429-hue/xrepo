package service

import (
	"context"
	"strings"
	"time"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/cryptox"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/jwtx"
	"github.com/xrepo/xrepo/internal/store"
)

// verifyPassword 校验密码，失败返回统一错误。
func verifyPassword(passwordHash, password string) error {
	return cryptox.Verify(passwordHash, password)
}

// TokenService Registry V2 令牌服务，负责校验 Basic Auth 并签发带 access 声明的短期令牌。
type TokenService struct {
	// cfg 鉴权配置。
	cfg config.AuthConfig
	// users 用户仓储。
	users *store.UserStore
	// repos 仓库仓储。
	repos *store.RepositoryStore
	// signer 令牌签发器，受众固定为 registry。
	signer *jwtx.Signer
}

// NewTokenService 创建 Registry 令牌服务。
func NewTokenService(cfg config.AuthConfig, users *store.UserStore, repos *store.RepositoryStore) *TokenService {
	return &TokenService{
		cfg:    cfg,
		users:  users,
		repos:  repos,
		signer: jwtx.NewSigner(cfg.JwtSecret, "xrepo", "xrepo-registry", 5*time.Minute),
	}
}

// TokenRequest 令牌申请参数，字段对齐 Registry V2 认证规范。
type TokenRequest struct {
	// Username 用户名，可从 Basic Auth 或参数提供。
	Username string
	// Password 密码，仅 Basic Auth 时可用。
	Password string
	// Service 目标服务名，需与 issuer 约定一致。
	Service string
	// Scope 权限范围，格式 repository:<name>:pull,push，可重复。
	Scope []string
	// Account 账号名，无密码时用于匿名令牌。
	Account string
}

// TokenResponse 令牌响应。
type TokenResponse struct {
	// Token 访问令牌。
	Token string `json:"token"`
	// AccessToken 兼容字段，与 Token 相同。
	AccessToken string `json:"access_token"`
	// ExpiresIn 有效秒数。
	ExpiresIn int `json:"expires_in"`
	// IssuedAt 签发时间（RFC3339）。
	IssuedAt string `json:"issued_at"`
}

// Issue 签发 Registry 访问令牌。
//
// 权限推导规则：
//   - 管理员：对请求范围内全部仓库授予全部动作；
//   - 开发者：授予 pull、push；
//   - 只读用户：仅授予 pull；
//   - 匿名与未授权用户：仅当仓库为 public 且允许匿名拉取时授予 pull。
func (s *TokenService) Issue(ctx context.Context, req TokenRequest) (*TokenResponse, error) {
	var (
		user     *model.User
		username = strings.TrimSpace(req.Username)
	)

	if req.Password != "" && username != "" {
		loaded, err := s.users.GetByUsername(ctx, username)
		if err != nil {
			return nil, errs.Wrap(codes.DatabaseError, err)
		}
		if loaded == nil || !loaded.Enabled || loaded.IsLocked(time.Now()) {
			return nil, errs.Newf(codes.Unauthorized, "用户名或密码错误")
		}
		if err := verifyPassword(loaded.PasswordHash, req.Password); err != nil {
			return nil, errs.New(codes.Unauthorized)
		}
		user = loaded
	} else if username != "" {
		// 仅带用户名不带密码：允许公开仓库的匿名只读访问。
		loaded, err := s.users.GetByUsername(ctx, username)
		if err != nil {
			return nil, errs.Wrap(codes.DatabaseError, err)
		}
		user = loaded
	}

	access, err := s.buildAccess(ctx, user, req.Scope)
	if err != nil {
		return nil, err
	}

	ttl := s.signer.TTL()
	token, err := s.signer.Sign(jwtx.Claims{
		Subject:   subjectOf(user, req.Account),
		Role:      roleOf(user),
		ExpiresAt: time.Now().Add(ttl).Unix(),
		Access:    access,
	})
	if err != nil {
		return nil, errs.Wrap(codes.InternalError, err)
	}

	return &TokenResponse{
		Token:       token,
		AccessToken: token,
		ExpiresIn:   int(ttl.Seconds()),
		IssuedAt:    time.Now().UTC().Format(time.RFC3339),
	}, nil
}

// buildAccess 根据用户角色与仓库可见性推导授权列表。
func (s *TokenService) buildAccess(ctx context.Context, user *model.User, scopes []string) ([]jwtx.AccessEntry, error) {
	if len(scopes) == 0 {
		// 未指定范围时，登录用户获得自身身份范围。
		if user == nil {
			return nil, errs.Newf(codes.Unauthorized, "匿名访问需指定 scope")
		}
		return []jwtx.AccessEntry{{
			Type: "registry", Name: "catalog", Actions: actionsOf(user),
		}}, nil
	}

	access := make([]jwtx.AccessEntry, 0, len(scopes))
	for _, scope := range scopes {
		resourceType, name, requestedActions, err := parseScope(scope)
		if err != nil {
			return nil, err
		}
		if resourceType != "repository" {
			// 非仓库范围（如 registry:catalog:*）按角色授予。
			if user == nil {
				continue
			}
			access = append(access, jwtx.AccessEntry{
				Type: resourceType, Name: name, Actions: actionsOf(user),
			})
			continue
		}

		granted, err := s.grantedActions(ctx, user, name, requestedActions)
		if err != nil {
			return nil, err
		}
		if len(granted) == 0 {
			continue
		}
		access = append(access, jwtx.AccessEntry{Type: "repository", Name: name, Actions: granted})
	}

	if len(access) == 0 {
		return nil, errs.Newf(codes.Forbidden, "没有可授予的访问权限")
	}
	return access, nil
}

// grantedActions 计算对指定仓库可授予的动作集合。
func (s *TokenService) grantedActions(ctx context.Context, user *model.User, repository string, requested []string) ([]string, error) {
	normalized, err := normalizeRepositoryName(repository)
	if err != nil {
		return nil, err
	}

	repo, err := s.repos.GetByName(ctx, normalized)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}

	allowed := make(map[string]bool)
	switch {
	case user != nil && user.IsAdmin():
		allowed["pull"] = true
		allowed["push"] = true
		allowed["delete"] = true
	case user != nil && user.CanPush():
		allowed["pull"] = true
		allowed["push"] = true
	case user != nil:
		allowed["pull"] = true
	case repo != nil && repo.IsPublic() && s.cfg.AllowAnonymousPull:
		allowed["pull"] = true
	}

	// 私有仓库对未授权用户不可见：即使请求 pull 也不授予。
	if repo != nil && !repo.IsPublic() && user == nil {
		return nil, nil
	}

	// 只返回客户端实际请求且被允许的动作；未请求动作时返回全部允许动作。
	if len(requested) == 0 {
		out := make([]string, 0, len(allowed))
		for action := range allowed {
			out = append(out, action)
		}
		return out, nil
	}

	granted := make([]string, 0, len(requested))
	for _, action := range requested {
		if action == "*" {
			for allowedAction := range allowed {
				granted = append(granted, allowedAction)
			}
			continue
		}
		if allowed[action] {
			granted = append(granted, action)
		}
	}
	return dedupeStrings(granted), nil
}

// parseScope 解析 repository:name:actions 形式的权限范围。
func parseScope(scope string) (resourceType, name string, actions []string, err error) {
	parts := strings.Split(scope, ":")
	if len(parts) < 2 {
		return "", "", nil, errs.Newf(codes.ParamInvalid, "scope 格式不合法: %s", scope)
	}

	resourceType = strings.TrimSpace(parts[0])
	if resourceType == "repository" && len(parts) >= 3 {
		// 仓库名可能包含多段：前两段为类型与名称，其余为动作。
		actions = strings.Split(parts[len(parts)-1], ",")
		name = strings.Join(parts[1:len(parts)-1], ":")
	} else {
		name = parts[1]
		if len(parts) >= 3 {
			actions = strings.Split(parts[2], ",")
		}
	}

	cleaned := make([]string, 0, len(actions))
	for _, action := range actions {
		if trimmed := strings.TrimSpace(action); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	return resourceType, name, cleaned, nil
}

// actionsOf 返回用户角色默认动作集合。
func actionsOf(user *model.User) []string {
	if user == nil {
		return []string{"pull"}
	}
	if user.IsAdmin() {
		return []string{"pull", "push", "delete"}
	}
	if user.CanPush() {
		return []string{"pull", "push"}
	}
	return []string{"pull"}
}

// subjectOf 生成令牌主体名。
func subjectOf(user *model.User, account string) string {
	if user != nil {
		return user.Username
	}
	if account != "" {
		return account
	}
	return "anonymous"
}

// roleOf 返回用户角色，匿名返回空串。
func roleOf(user *model.User) string {
	if user == nil {
		return ""
	}
	return user.Role
}

// dedupeStrings 去重并保持顺序。
func dedupeStrings(items []string) []string {
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}
