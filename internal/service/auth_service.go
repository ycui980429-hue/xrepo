package service

import (
	"context"
	"errors"
	"fmt"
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

// AuthService 鉴权服务，负责登录、令牌签发与身份校验。
type AuthService struct {
	// users 用户仓储。
	users *store.UserStore
	// cfg 鉴权配置。
	cfg config.AuthConfig
	// signer 令牌签发器。
	signer *jwtx.Signer
	// audit 审计服务。
	audit *AuditService
}

// NewAuthService 创建鉴权服务。
func NewAuthService(users *store.UserStore, cfg config.AuthConfig, audit *AuditService) *AuthService {
	ttl := time.Duration(cfg.TokenTtlMinutes) * time.Minute
	return &AuthService{
		users:  users,
		cfg:    cfg,
		signer: jwtx.NewSigner(cfg.JwtSecret, "xrepo", "xrepo-api", ttl),
		audit:  audit,
	}
}

// Signer 返回令牌签发器，供 Registry 令牌服务复用同一密钥。
func (s *AuthService) Signer() *jwtx.Signer {
	return s.signer
}

// LoginResult 登录结果。
type LoginResult struct {
	// Token 访问令牌。
	Token string `json:"token"`
	// ExpiresAt 过期时间（Unix 秒）。
	ExpiresAt int64 `json:"expiresAt"`
	// User 登录用户信息（已脱敏）。
	User *model.User `json:"user"`
}

// Login 校验账号密码并签发令牌。
// 连续失败达到阈值后锁定账号，锁定期间即使密码正确也拒绝登录。
func (s *AuthService) Login(ctx context.Context, username, password, clientIp string) (*LoginResult, error) {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return nil, errs.Newf(codes.ParamInvalid, "用户名与密码不能为空")
	}

	user, err := s.users.GetByUsername(ctx, username)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	if user == nil {
		// 不区分“用户不存在”与“密码错误”，避免账号枚举。
		s.audit.Record(ctx, AuditEntry{
			Username: username, Action: "user.login", Resource: username,
			Result: model.AuditFailure, Detail: "用户不存在", ClientIp: clientIp,
		})
		return nil, errs.New(codes.Unauthorized)
	}

	now := time.Now()
	if user.IsLocked(now) {
		return nil, errs.Newf(codes.Forbidden, "账号已锁定，请于 %s 后重试",
			user.LockedUntilText())
	}
	if !user.Enabled {
		return nil, errs.Newf(codes.Forbidden, "账号已禁用，请联系管理员")
	}

	if err := cryptox.Verify(user.PasswordHash, password); err != nil {
		s.handleLoginFailure(ctx, user)
		s.audit.Record(ctx, AuditEntry{
			Username: username, Action: "user.login", Resource: username,
			Result: model.AuditFailure, Detail: "密码错误", ClientIp: clientIp,
		})
		return nil, errs.New(codes.Unauthorized)
	}

	// 登录成功：重置失败计数并记录登录时间。
	user.FailCount = 0
	user.LockedUntil = nil
	user.LastLoginAt = &now
	if err := s.users.Update(ctx, user); err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}

	expiresAt := now.Add(s.signer.TTL())
	token, err := s.signer.Sign(jwtx.Claims{
		Subject:   user.Username,
		Role:      user.Role,
		ExpiresAt: expiresAt.Unix(),
		Access:    []jwtx.AccessEntry{{Type: "user", Name: user.Username, Actions: []string{"*"}}},
	})
	if err != nil {
		return nil, errs.Wrap(codes.InternalError, err)
	}

	s.audit.Record(ctx, AuditEntry{
		Username: username, Action: "user.login", Resource: username,
		Result: model.AuditSuccess, ClientIp: clientIp,
	})

	return &LoginResult{Token: token, ExpiresAt: expiresAt.Unix(), User: user}, nil
}

// handleLoginFailure 累加失败次数，达到阈值时锁定账号。
func (s *AuthService) handleLoginFailure(ctx context.Context, user *model.User) {
	user.FailCount++
	if s.cfg.LoginFailLimit > 0 && user.FailCount >= s.cfg.LoginFailLimit {
		lockMinutes := s.cfg.LoginLockMinutes
		if lockMinutes <= 0 {
			lockMinutes = 15
		}
		lockedUntil := time.Now().Add(time.Duration(lockMinutes) * time.Minute)
		user.LockedUntil = &lockedUntil
	}
	_ = s.users.Update(ctx, user)
}

// VerifyToken 校验令牌并返回载荷。
func (s *AuthService) VerifyToken(token string) (*jwtx.Claims, error) {
	claims, err := s.signer.Verify(token)
	if err != nil {
		return nil, translateTokenError(err)
	}
	return claims, nil
}

// Authenticate 校验令牌并加载对应用户，确保用户仍启用（支持即时禁用）。
func (s *AuthService) Authenticate(ctx context.Context, token string) (*model.User, *jwtx.Claims, error) {
	claims, err := s.VerifyToken(token)
	if err != nil {
		return nil, nil, err
	}

	user, err := s.users.GetByUsername(ctx, claims.Subject)
	if err != nil {
		return nil, nil, errs.Wrap(codes.DatabaseError, err)
	}
	if user == nil || !user.Enabled {
		return nil, nil, errs.Newf(codes.Unauthorized, "账号不存在或已被禁用")
	}
	return user, claims, nil
}

// ChangePassword 修改密码，需校验旧密码。
func (s *AuthService) ChangePassword(ctx context.Context, userId, oldPassword, newPassword string) error {
	user, err := s.users.GetById(ctx, userId)
	if err != nil {
		return errs.Wrap(codes.DatabaseError, err)
	}
	if user == nil {
		return errs.New(codes.NotFound)
	}
	if err := cryptox.Verify(user.PasswordHash, oldPassword); err != nil {
		return errs.Newf(codes.Unauthorized, "原密码不正确")
	}
	if err := cryptox.ValidatePolicy(newPassword); err != nil {
		return errs.Wrap(codes.ParamInvalid, err)
	}

	hashed, err := cryptox.Hash(newPassword)
	if err != nil {
		return errs.Wrap(codes.InternalError, err)
	}
	if err := s.users.UpdatePassword(ctx, userId, hashed); err != nil {
		return errs.Wrap(codes.DatabaseError, err)
	}
	return nil
}

// translateTokenError 将令牌错误转换为业务错误。
func translateTokenError(err error) error {
	switch {
	case errors.Is(err, jwtx.ErrTokenExpired):
		return errs.Newf(codes.Unauthorized, "登录已过期，请重新登录")
	case errors.Is(err, jwtx.ErrTokenInvalid), errors.Is(err, jwtx.ErrTokenMalformed),
		errors.Is(err, jwtx.ErrTokenNotYetValid):
		return errs.Newf(codes.Unauthorized, "登录凭证无效")
	default:
		return errs.New(codes.Unauthorized)
	}
}

// UserService 用户管理服务。
type UserService struct {
	// users 用户仓储。
	users *store.UserStore
	// cfg 鉴权配置，用于初始化管理员。
	cfg config.AuthConfig
}

// NewUserService 创建用户服务。
func NewUserService(users *store.UserStore, cfg config.AuthConfig) *UserService {
	return &UserService{users: users, cfg: cfg}
}

// EnsureAdmin 确保存在至少一个管理员账号，仅在首次启动（无任何用户）时创建。
func (s *UserService) EnsureAdmin(ctx context.Context) error {
	total, err := s.users.CountAll(ctx)
	if err != nil {
		return err
	}
	if total > 0 {
		return nil
	}

	password := s.cfg.AdminPassword
	if password == "" {
		return fmt.Errorf("初始化管理员失败：adminPassword 不能为空")
	}
	if err := cryptox.ValidatePolicy(password); err != nil {
		return fmt.Errorf("初始化管理员失败：%w", err)
	}
	hashed, err := cryptox.Hash(password)
	if err != nil {
		return err
	}

	admin := &model.User{
		Id:           newEntityId(),
		Username:     s.cfg.AdminUsername,
		PasswordHash: hashed,
		DisplayName:  "系统管理员",
		Role:         model.RoleAdmin,
		Enabled:      true,
	}
	if err := s.users.Create(ctx, admin); err != nil {
		return fmt.Errorf("初始化管理员失败: %w", err)
	}
	return nil
}

// CreateRequest 创建用户请求参数。
type CreateUserRequest struct {
	// Username 登录名。
	Username string `json:"username" binding:"required"`
	// Password 初始密码。
	Password string `json:"password" binding:"required"`
	// DisplayName 显示名。
	DisplayName string `json:"displayName"`
	// Role 角色，默认 reader。
	Role string `json:"role"`
}

// Create 创建用户。
func (s *UserService) Create(ctx context.Context, req CreateUserRequest) (*model.User, error) {
	username := strings.TrimSpace(req.Username)
	if username == "" {
		return nil, errs.Newf(codes.ParamInvalid, "用户名不能为空")
	}
	if len(username) > 64 {
		return nil, errs.Newf(codes.ParamInvalid, "用户名长度不能超过 64 位")
	}
	if err := cryptox.ValidatePolicy(req.Password); err != nil {
		return nil, errs.Wrap(codes.ParamInvalid, err)
	}

	role := req.Role
	if role == "" {
		role = model.RoleReader
	}
	if !isValidRole(role) {
		return nil, errs.Newf(codes.ParamInvalid, "角色取值不合法: %s", role)
	}

	existing, err := s.users.GetByUsername(ctx, username)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	if existing != nil {
		return nil, errs.Newf(codes.Conflict, "用户名 %s 已存在", username)
	}

	hashed, err := cryptox.Hash(req.Password)
	if err != nil {
		return nil, errs.Wrap(codes.InternalError, err)
	}

	user := &model.User{
		Id:           newEntityId(),
		Username:     username,
		PasswordHash: hashed,
		DisplayName:  strings.TrimSpace(req.DisplayName),
		Role:         role,
		Enabled:      true,
	}
	if user.DisplayName == "" {
		user.DisplayName = username
	}
	if err := s.users.Create(ctx, user); err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	return user, nil
}

// UpdateUserRequest 更新用户请求参数，零值表示不修改。
type UpdateUserRequest struct {
	// DisplayName 显示名。
	DisplayName string `json:"displayName"`
	// Role 角色。
	Role string `json:"role"`
	// Enabled 是否启用，使用指针区分“未传”与“传 false”。
	Enabled *bool `json:"enabled"`
	// Password 重置密码，非空时生效。
	Password string `json:"password"`
}

// Update 更新用户信息。
func (s *UserService) Update(ctx context.Context, userId string, req UpdateUserRequest) (*model.User, error) {
	user, err := s.users.GetById(ctx, userId)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	if user == nil {
		return nil, errs.New(codes.NotFound)
	}

	if req.DisplayName != "" {
		user.DisplayName = strings.TrimSpace(req.DisplayName)
	}
	if req.Role != "" {
		if !isValidRole(req.Role) {
			return nil, errs.Newf(codes.ParamInvalid, "角色取值不合法: %s", req.Role)
		}
		user.Role = req.Role
	}
	if req.Enabled != nil {
		user.Enabled = *req.Enabled
	}
	if err := s.users.Update(ctx, user); err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}

	if req.Password != "" {
		if err := cryptox.ValidatePolicy(req.Password); err != nil {
			return nil, errs.Wrap(codes.ParamInvalid, err)
		}
		hashed, err := cryptox.Hash(req.Password)
		if err != nil {
			return nil, errs.Wrap(codes.InternalError, err)
		}
		if err := s.users.UpdatePassword(ctx, userId, hashed); err != nil {
			return nil, errs.Wrap(codes.DatabaseError, err)
		}
	}
	return user, nil
}

// Delete 删除用户，禁止删除最后一个管理员与自身。
func (s *UserService) Delete(ctx context.Context, operatorId, userId string) error {
	if operatorId == userId {
		return errs.Newf(codes.Forbidden, "不能删除当前登录账号")
	}

	user, err := s.users.GetById(ctx, userId)
	if err != nil {
		return errs.Wrap(codes.DatabaseError, err)
	}
	if user == nil {
		return errs.New(codes.NotFound)
	}
	if user.IsAdmin() {
		admins, err := s.countAdmins(ctx)
		if err != nil {
			return errs.Wrap(codes.DatabaseError, err)
		}
		if admins <= 1 {
			return errs.Newf(codes.Forbidden, "系统至少保留一个管理员账号")
		}
	}

	if err := s.users.Delete(ctx, userId); err != nil {
		return errs.Wrap(codes.DatabaseError, err)
	}
	return nil
}

// Get 查询单个用户。
func (s *UserService) Get(ctx context.Context, userId string) (*model.User, error) {
	user, err := s.users.GetById(ctx, userId)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	if user == nil {
		return nil, errs.New(codes.NotFound)
	}
	return user, nil
}

// GetByUsername 按用户名查询用户。
func (s *UserService) GetByUsername(ctx context.Context, username string) (*model.User, error) {
	user, err := s.users.GetByUsername(ctx, username)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	if user == nil {
		return nil, errs.New(codes.NotFound)
	}
	return user, nil
}

// List 分页查询用户。
func (s *UserService) List(ctx context.Context, keyword string, page, pageSize int) ([]*model.User, int64, error) {
	page, pageSize = normalizePaging(page, pageSize)
	users, total, err := s.users.List(ctx, keyword, page, pageSize)
	if err != nil {
		return nil, 0, errs.Wrap(codes.DatabaseError, err)
	}
	return users, total, nil
}

// countAdmins 统计启用状态的管理员数量。
func (s *UserService) countAdmins(ctx context.Context) (int, error) {
	users, _, err := s.users.List(ctx, "", 1, 1000)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, user := range users {
		if user.IsAdmin() && user.Enabled {
			count++
		}
	}
	return count, nil
}

// isValidRole 校验角色取值。
func isValidRole(role string) bool {
	switch role {
	case model.RoleAdmin, model.RoleDeveloper, model.RoleReader:
		return true
	default:
		return false
	}
}
