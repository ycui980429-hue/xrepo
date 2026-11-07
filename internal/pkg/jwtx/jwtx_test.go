package jwtx

import (
	"testing"
	"time"
)

// testSecret 测试用签名密钥（生产环境必须通过配置注入）。
const testSecret = "test-secret-key-for-xrepo-unit-tests-0123456789"

// TestSignAndVerify 验证签发与校验闭环。
func TestSignAndVerify(t *testing.T) {
	signer := NewSigner(testSecret, "xrepo", "xrepo-api", time.Hour)

	token, err := signer.Sign(Claims{
		Subject: "admin",
		Role:    "admin",
		Access: []AccessEntry{{
			Type: "repository", Name: "library/nginx", Actions: []string{"pull", "push"},
		}},
	})
	if err != nil {
		t.Fatalf("签发令牌失败: %v", err)
	}

	claims, err := signer.Verify(token)
	if err != nil {
		t.Fatalf("校验令牌失败: %v", err)
	}
	if claims.Subject != "admin" {
		t.Fatalf("主体错误: %s", claims.Subject)
	}
	if claims.Role != "admin" {
		t.Fatalf("角色错误: %s", claims.Role)
	}
	if claims.JwtId == "" {
		t.Fatal("令牌 ID 应自动生成")
	}
}

// TestVerifyRejectsTamperedPayload 验证载荷被篡改时校验失败。
func TestVerifyRejectsTamperedPayload(t *testing.T) {
	signer := NewSigner(testSecret, "xrepo", "xrepo-api", time.Hour)

	token, err := signer.Sign(Claims{Subject: "reader"})
	if err != nil {
		t.Fatalf("签发令牌失败: %v", err)
	}

	// 篡改第二个段（载荷）的最后一个字符。
	segments := splitToken(token)
	if len(segments) != 3 {
		t.Fatalf("令牌段数错误: %d", len(segments))
	}
	tampered := segments[0] + "." + tamperLastChar(segments[1]) + "." + segments[2]

	if _, err := signer.Verify(tampered); err == nil {
		t.Fatal("篡改后的令牌应校验失败")
	}
}

// TestVerifyRejectsWrongSecret 验证使用错误密钥签发时校验失败。
func TestVerifyRejectsWrongSecret(t *testing.T) {
	issuer := NewSigner(testSecret, "xrepo", "xrepo-api", time.Hour)
	verifier := NewSigner("another-secret-key-that-is-long-enough-1234", "xrepo", "xrepo-api", time.Hour)

	token, err := issuer.Sign(Claims{Subject: "admin"})
	if err != nil {
		t.Fatalf("签发令牌失败: %v", err)
	}
	if _, err := verifier.Verify(token); err == nil {
		t.Fatal("错误密钥签发的令牌应校验失败")
	}
}

// TestVerifyRejectsExpiredToken 验证过期令牌被拒绝。
func TestVerifyRejectsExpiredToken(t *testing.T) {
	signer := NewSigner(testSecret, "xrepo", "xrepo-api", time.Hour)

	past := time.Now().Add(-2 * time.Hour).Unix()
	token, err := signer.Sign(Claims{
		Subject:   "admin",
		IssuedAt:  past,
		NotBefore: past,
		ExpiresAt: past + 60,
	})
	if err != nil {
		t.Fatalf("签发令牌失败: %v", err)
	}

	if _, err := signer.Verify(token); err != ErrTokenExpired {
		t.Fatalf("期望返回过期错误，实际: %v", err)
	}
}

// TestVerifyRejectsMalformedToken 验证格式非法令牌被拒绝。
func TestVerifyRejectsMalformedToken(t *testing.T) {
	signer := NewSigner(testSecret, "xrepo", "xrepo-api", time.Hour)

	for _, token := range []string{"", "abc", "a.b", "a.b.c.d"} {
		if _, err := signer.Verify(token); err == nil {
			t.Fatalf("非法令牌应校验失败: %q", token)
		}
	}
}

// TestHasAction 验证权限声明匹配逻辑。
func TestHasAction(t *testing.T) {
	claims := &Claims{
		Access: []AccessEntry{
			{Type: "repository", Name: "library/nginx", Actions: []string{"pull", "push"}},
			{Type: "repository", Name: "library/redis", Actions: []string{"*"}},
		},
	}

	cases := []struct {
		name       string
		repository string
		action     string
		want       bool
	}{
		{name: "有 pull 权限", repository: "library/nginx", action: "pull", want: true},
		{name: "有 push 权限", repository: "library/nginx", action: "push", want: true},
		{name: "无 delete 权限", repository: "library/nginx", action: "delete", want: false},
		{name: "通配权限", repository: "library/redis", action: "delete", want: true},
		{name: "其他仓库无权限", repository: "library/mysql", action: "pull", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := claims.HasAction(tc.repository, tc.action); got != tc.want {
				t.Fatalf("期望 %v，实际 %v", tc.want, got)
			}
		})
	}
}

// TestHasActionWildcardName 验证空名称表示全部仓库。
func TestHasActionWildcardName(t *testing.T) {
	claims := &Claims{
		Access: []AccessEntry{{Type: "repository", Name: "", Actions: []string{"pull"}}},
	}
	if !claims.HasAction("any/repo", "pull") {
		t.Fatal("名称为空应匹配全部仓库")
	}
}

// TestTTLDefault 验证默认有效期生效。
func TestTTLDefault(t *testing.T) {
	signer := NewSigner(testSecret, "", "", 0)
	if signer.TTL() != 12*time.Hour {
		t.Fatalf("默认有效期应为 12 小时，实际 %v", signer.TTL())
	}
}

// splitToken 拆分令牌为三段。
func splitToken(token string) []string {
	result := make([]string, 0, 3)
	start := 0
	for i := 0; i < len(token); i++ {
		if token[i] == '.' {
			result = append(result, token[start:i])
			start = i + 1
		}
	}
	result = append(result, token[start:])
	return result
}

// tamperLastChar 修改字符串最后一个字符。
func tamperLastChar(value string) string {
	if value == "" {
		return "x"
	}
	last := value[len(value)-1]
	replacement := byte('A')
	if last == 'A' {
		replacement = 'B'
	}
	return value[:len(value)-1] + string(replacement)
}
