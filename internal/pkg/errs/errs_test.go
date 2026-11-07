package errs

import (
	"errors"
	"fmt"
	"testing"

	"github.com/xrepo/xrepo/internal/pkg/codes"
)

// TestNewAndMessage 验证业务错误的基本构造。
func TestNewAndMessage(t *testing.T) {
	err := New(codes.NotFound)
	if err.Code != codes.NotFound {
		t.Fatalf("业务码错误: %d", err.Code)
	}
	if err.Message != codes.NotFound.Message() {
		t.Fatalf("应使用默认文案，实际 %s", err.Message)
	}
	if err.Error() == "" {
		t.Fatal("Error() 不应返回空字符串")
	}
}

// TestNewf 验证自定义文案。
func TestNewf(t *testing.T) {
	err := Newf(codes.ParamInvalid, "仓库名 %s 不合法", "a/b/c")
	if err.Message != "仓库名 a/b/c 不合法" {
		t.Fatalf("文案错误: %s", err.Message)
	}
}

// TestWrapPreservesBizCode 验证包装业务错误时保留原业务码。
func TestWrapPreservesBizCode(t *testing.T) {
	inner := New(codes.Conflict)
	wrapped := Wrap(codes.InternalError, inner)

	if wrapped.Code != codes.Conflict {
		t.Fatalf("应保留原业务码 Conflict，实际 %d", wrapped.Code)
	}
	if wrapped.Cause == nil {
		t.Fatal("应保留底层原因")
	}
}

// TestWrapNonBizError 验证包装普通错误时使用指定业务码。
func TestWrapNonBizError(t *testing.T) {
	plain := fmt.Errorf("数据库连接失败")
	wrapped := Wrap(codes.DatabaseError, plain)

	if wrapped.Code != codes.DatabaseError {
		t.Fatalf("业务码错误: %d", wrapped.Code)
	}
	if !errors.Is(wrapped, plain) {
		t.Fatal("应支持 errors.Is 追溯底层错误")
	}
}

// TestWrapNil 验证包装 nil 时不 panic。
func TestWrapNil(t *testing.T) {
	err := Wrap(codes.NotFound, nil)
	if err == nil {
		t.Fatal("包装 nil 应返回业务错误")
	}
	if err.Code != codes.NotFound {
		t.Fatalf("业务码错误: %d", err.Code)
	}
}

// TestIsMatchesByCode 验证 errors.Is 按业务码匹配。
func TestIsMatchesByCode(t *testing.T) {
	inner := New(codes.Forbidden)
	outer := Wrapf(codes.Forbidden, inner, "无权限访问 %s", "library/nginx")

	if !errors.Is(outer, New(codes.Forbidden)) {
		t.Fatal("相同业务码应匹配")
	}
	if errors.Is(outer, New(codes.NotFound)) {
		t.Fatal("不同业务码不应匹配")
	}
}

// TestWithDetail 验证替换文案但保留业务码与原因。
func TestWithDetail(t *testing.T) {
	cause := fmt.Errorf("底层原因")
	err := Wrap(codes.StorageError, cause).WithDetail("写入失败：%s", "磁盘已满")

	if err.Code != codes.StorageError {
		t.Fatalf("业务码错误: %d", err.Code)
	}
	if err.Message != "写入失败：磁盘已满" {
		t.Fatalf("文案错误: %s", err.Message)
	}
	if err.Cause != cause {
		t.Fatal("应保留原始原因")
	}
}

// TestFrom 验证任意错误到业务错误的转换。
func TestFrom(t *testing.T) {
	if got := From(nil, codes.InternalError); got != nil {
		t.Fatal("nil 应转换为 nil")
	}

	biz := New(codes.NotFound)
	if got := From(biz, codes.InternalError); got.Code != codes.NotFound {
		t.Fatalf("应保持原业务码: %d", got.Code)
	}

	plain := fmt.Errorf("普通错误")
	got := From(plain, codes.InternalError)
	if got.Code != codes.InternalError {
		t.Fatalf("普通错误应使用 fallback: %d", got.Code)
	}
	if got.Cause != plain {
		t.Fatal("应保留原始错误")
	}
}

// TestCodeOfAndIsCode 验证业务码提取与判断。
func TestCodeOfAndIsCode(t *testing.T) {
	biz := New(codes.DigestMismatch)

	if got := CodeOf(biz, codes.InternalError); got != codes.DigestMismatch {
		t.Fatalf("业务码提取错误: %d", got)
	}
	if got := CodeOf(fmt.Errorf("普通错误"), codes.InternalError); got != codes.InternalError {
		t.Fatalf("非业务错误应返回 fallback: %d", got)
	}
	if !IsCode(biz, codes.DigestMismatch) {
		t.Fatal("应识别为摘要校验失败")
	}
	if IsCode(biz, codes.NotFound) {
		t.Fatal("不应识别为不存在")
	}
	if IsCode(nil, codes.NotFound) {
		t.Fatal("nil 不应匹配任何业务码")
	}
}
