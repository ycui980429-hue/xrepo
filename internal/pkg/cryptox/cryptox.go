// Package cryptox 提供密码哈希与校验，统一使用 bcrypt。
package cryptox

import (
	"errors"
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

// 密码策略错误。
var (
	// ErrPasswordTooShort 密码长度不足。
	ErrPasswordTooShort = errors.New("密码长度不能少于 8 位")
	// ErrPasswordTooLong 密码长度超限（bcrypt 输入上限 72 字节）。
	ErrPasswordTooLong = errors.New("密码长度不能超过 72 位")
	// ErrPasswordMismatch 密码不匹配。
	ErrPasswordMismatch = errors.New("用户名或密码错误")
)

// 密码长度约束。
const (
	// MinPasswordLength 最小长度。
	MinPasswordLength = 8
	// MaxPasswordLength 最大长度（bcrypt 硬限制）。
	MaxPasswordLength = 72
)

// cost bcrypt 计算强度，10 约 60ms，兼顾安全与登录响应。
const cost = 10

// ValidatePolicy 校验密码强度策略。
func ValidatePolicy(password string) error {
	if len(password) < MinPasswordLength {
		return ErrPasswordTooShort
	}
	if len(password) > MaxPasswordLength {
		return ErrPasswordTooLong
	}
	return nil
}

// Hash 计算密码哈希，调用前应先通过 ValidatePolicy 校验。
func Hash(password string) (string, error) {
	hashed, err := bcrypt.GenerateFromPassword([]byte(password), cost)
	if err != nil {
		return "", fmt.Errorf("计算密码哈希失败: %w", err)
	}
	return string(hashed), nil
}

// Verify 校验密码，匹配返回 nil，不匹配统一返回 ErrPasswordMismatch。
func Verify(passwordHash, password string) error {
	if err := bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password)); err != nil {
		return ErrPasswordMismatch
	}
	return nil
}
