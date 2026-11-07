package cryptox

import (
	"errors"
	"strings"
	"testing"
)

// TestHashAndVerify 验证哈希与校验闭环。
func TestHashAndVerify(t *testing.T) {
	hashed, err := Hash("Xrepo@123456")
	if err != nil {
		t.Fatalf("计算哈希失败: %v", err)
	}
	// bcrypt 哈希以 $2a$/$2b$/$2y$ 开头。
	if !strings.HasPrefix(hashed, "$2") {
		t.Fatalf("哈希格式异常: %s", hashed)
	}
	if hashed == "Xrepo@123456" {
		t.Fatal("哈希不应等于明文")
	}

	if err := Verify(hashed, "Xrepo@123456"); err != nil {
		t.Fatalf("正确密码应校验通过: %v", err)
	}
	if err := Verify(hashed, "wrong"); !errors.Is(err, ErrPasswordMismatch) {
		t.Fatalf("错误密码应返回 ErrPasswordMismatch，实际 %v", err)
	}
}

// TestHashIsSalted 验证相同密码产生不同哈希（加盐）。
func TestHashIsSalted(t *testing.T) {
	first, err := Hash("SamePassword123")
	if err != nil {
		t.Fatalf("哈希失败: %v", err)
	}
	second, err := Hash("SamePassword123")
	if err != nil {
		t.Fatalf("哈希失败: %v", err)
	}
	if first == second {
		t.Fatal("相同密码两次哈希应不同（bcrypt 自动加盐）")
	}
}

// TestValidatePolicy 验证密码策略。
func TestValidatePolicy(t *testing.T) {
	cases := []struct {
		name     string
		password string
		wantErr  error
	}{
		{name: "合法密码", password: "Xrepo@123456"},
		{name: "刚好 8 位", password: "12345678"},
		{name: "过短", password: "1234567", wantErr: ErrPasswordTooShort},
		{name: "空密码", password: "", wantErr: ErrPasswordTooShort},
		{name: "超长", password: strings.Repeat("a", 73), wantErr: ErrPasswordTooLong},
		{name: "刚好 72 位", password: strings.Repeat("a", 72)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePolicy(tc.password)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("期望通过，实际报错: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("期望 %v，实际 %v", tc.wantErr, err)
			}
		})
	}
}

// TestVerifyRejectsInvalidHash 验证非法哈希不会误判为通过。
func TestVerifyRejectsInvalidHash(t *testing.T) {
	if err := Verify("not-a-bcrypt-hash", "any"); err == nil {
		t.Fatal("非法哈希应校验失败")
	}
}
