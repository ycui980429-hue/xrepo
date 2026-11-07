// Package jwtx 提供 HS256 令牌签发与校验，令牌格式与 Registry V2 Bearer Token 兼容。
//
// 令牌载荷遵循 Docker Registry V2 认证规范：
//
//	{
//	  "iss": "xrepo",
//	  "sub": "admin",
//	  "aud": "xrepo-registry",
//	  "exp": 1735689600,
//	  "nbf": 1735686000,
//	  "iat": 1735686000,
//	  "jti": "uuid",
//	  "access": [{"type":"repository","name":"library/nginx","actions":["pull","push"]}]
//	}
package jwtx

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// 令牌校验错误。
var (
	// ErrTokenMalformed 令牌格式非法。
	ErrTokenMalformed = errors.New("令牌格式非法")
	// ErrTokenInvalid 令牌签名无效。
	ErrTokenInvalid = errors.New("令牌签名无效")
	// ErrTokenExpired 令牌已过期。
	ErrTokenExpired = errors.New("令牌已过期")
	// ErrTokenNotYetValid 令牌尚未生效。
	ErrTokenNotYetValid = errors.New("令牌尚未生效")
)

// AccessEntry 访问权限条目，描述对某类资源的具体动作。
type AccessEntry struct {
	// Type 资源类型，固定 repository。
	Type string `json:"type"`
	// Name 资源名，仓库全名；为空表示全部仓库。
	Name string `json:"name"`
	// Actions 允许的动作，如 pull、push、delete。
	Actions []string `json:"actions"`
}

// Claims 令牌载荷。
type Claims struct {
	// Issuer 签发方。
	Issuer string `json:"iss"`
	// Subject 主体，即用户名。
	Subject string `json:"sub"`
	// Audience 受众。
	Audience string `json:"aud"`
	// ExpiresAt 过期时间（Unix 秒）。
	ExpiresAt int64 `json:"exp"`
	// NotBefore 生效时间（Unix 秒）。
	NotBefore int64 `json:"nbf"`
	// IssuedAt 签发时间（Unix 秒）。
	IssuedAt int64 `json:"iat"`
	// JwtId 令牌唯一标识，用于黑名单。
	JwtId string `json:"jti"`
	// Access 授权列表。
	Access []AccessEntry `json:"access,omitempty"`
	// Role 用户角色，管理端鉴权使用（Registry 规范之外的扩展字段）。
	Role string `json:"role,omitempty"`
}

// HasAction 判断令牌是否具备对指定仓库的指定动作权限。
func (c *Claims) HasAction(repository, action string) bool {
	for _, entry := range c.Access {
		if entry.Type != "repository" {
			continue
		}
		if entry.Name != "" && entry.Name != repository {
			continue
		}
		for _, allowed := range entry.Actions {
			if allowed == action || allowed == "*" {
				return true
			}
		}
	}
	return false
}

// Signer 令牌签发器。
type Signer struct {
	// secret 签名密钥。
	secret []byte
	// issuer 签发方。
	issuer string
	// audience 受众。
	audience string
	// ttl 默认有效期。
	ttl time.Duration
}

// NewSigner 创建签发器。
func NewSigner(secret, issuer, audience string, ttl time.Duration) *Signer {
	if issuer == "" {
		issuer = "xrepo"
	}
	if audience == "" {
		audience = "xrepo-registry"
	}
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	return &Signer{secret: []byte(secret), issuer: issuer, audience: audience, ttl: ttl}
}

// TTL 返回默认有效期。
func (s *Signer) TTL() time.Duration {
	return s.ttl
}

// Sign 使用给定载荷签发令牌，自动补全默认字段并计算签名。
func (s *Signer) Sign(claims Claims) (string, error) {
	now := time.Now()
	if claims.Issuer == "" {
		claims.Issuer = s.issuer
	}
	if claims.Audience == "" {
		claims.Audience = s.audience
	}
	if claims.IssuedAt == 0 {
		claims.IssuedAt = now.Unix()
	}
	if claims.NotBefore == 0 {
		claims.NotBefore = now.Unix()
	}
	if claims.ExpiresAt == 0 {
		claims.ExpiresAt = now.Add(s.ttl).Unix()
	}
	if claims.JwtId == "" {
		claims.JwtId = strings.ReplaceAll(uuid.NewString(), "-", "")
	}

	header := map[string]string{"alg": "HS256", "typ": "JWT"}
	headerRaw, err := json.Marshal(header)
	if err != nil {
		return "", fmt.Errorf("序列化令牌头失败: %w", err)
	}
	payloadRaw, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("序列化令牌载荷失败: %w", err)
	}

	signingInput := encodeSegment(headerRaw) + "." + encodeSegment(payloadRaw)
	signature := s.sign(signingInput)
	return signingInput + "." + signature, nil
}

// Verify 校验令牌签名与有效期，返回解析后的载荷。
func (s *Signer) Verify(token string) (*Claims, error) {
	segments := strings.Split(token, ".")
	if len(segments) != 3 {
		return nil, ErrTokenMalformed
	}

	signingInput := segments[0] + "." + segments[1]
	expected := s.sign(signingInput)
	// 使用恒定时间比较，避免签名被侧信道猜测。
	if !hmac.Equal([]byte(expected), []byte(segments[2])) {
		return nil, ErrTokenInvalid
	}

	payloadRaw, err := decodeSegment(segments[1])
	if err != nil {
		return nil, ErrTokenMalformed
	}
	claims := &Claims{}
	if err := json.Unmarshal(payloadRaw, claims); err != nil {
		return nil, ErrTokenMalformed
	}

	now := time.Now().Unix()
	if claims.ExpiresAt > 0 && now >= claims.ExpiresAt {
		return nil, ErrTokenExpired
	}
	if claims.NotBefore > 0 && now < claims.NotBefore {
		return nil, ErrTokenNotYetValid
	}
	return claims, nil
}

// sign 计算 HMAC-SHA256 签名并做 base64url 编码。
func (s *Signer) sign(input string) string {
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(input))
	return encodeSegment(mac.Sum(nil))
}

// encodeSegment 使用无填充 base64url 编码。
func encodeSegment(data []byte) string {
	return base64.RawURLEncoding.EncodeToString(data)
}

// decodeSegment 使用无填充 base64url 解码。
func decodeSegment(segment string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(segment)
}
