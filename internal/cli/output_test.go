package cli

import (
	"bytes"
	"strings"
	"testing"
)

// TestTableRender 验证表格渲染与列对齐。
func TestTableRender(t *testing.T) {
	var buffer bytes.Buffer
	tbl := newTable(&buffer, "名称", "状态")
	tbl.addRow("library/nginx", "成功")
	tbl.addRow("library/redis", "失败")
	tbl.render("无数据")

	output := buffer.String()
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) != 3 {
		t.Fatalf("应输出 3 行（表头 + 2 行数据），实际 %d 行:\n%s", len(lines), output)
	}
	if !strings.Contains(lines[0], "名称") || !strings.Contains(lines[0], "状态") {
		t.Fatalf("表头缺失: %s", lines[0])
	}
	if !strings.Contains(lines[1], "library/nginx") {
		t.Fatalf("数据行缺失: %s", lines[1])
	}
}

// TestTableRenderEmpty 验证空数据提示。
func TestTableRenderEmpty(t *testing.T) {
	var buffer bytes.Buffer
	tbl := newTable(&buffer, "名称", "状态")
	tbl.render("暂无记录")

	if !strings.Contains(buffer.String(), "暂无记录") {
		t.Fatalf("应输出空提示，实际: %s", buffer.String())
	}
}

// TestTableRowPadding 验证列数不足时自动补齐占位符。
func TestTableRowPadding(t *testing.T) {
	var buffer bytes.Buffer
	tbl := newTable(&buffer, "列一", "列二", "列三")
	tbl.addRow("只有一列")
	tbl.render("无数据")

	if !strings.Contains(buffer.String(), "—") {
		t.Fatalf("缺失列应补占位符，实际: %s", buffer.String())
	}
}

// TestTaskStatusLabel 验证任务状态中文标签。
func TestTaskStatusLabel(t *testing.T) {
	cases := map[string]string{
		"pending": "等待中",
		"running": "执行中",
		"success": "成功",
		"failure": "失败",
		"unknown": "unknown",
		"":        "—",
	}
	for status, want := range cases {
		if got := taskStatusLabel(status); got != want {
			t.Fatalf("状态 %q 期望 %q，实际 %q", status, want, got)
		}
	}
}

// TestAuditResultLabel 验证审计结果中文标签。
func TestAuditResultLabel(t *testing.T) {
	if got := auditResultLabel("success"); got != "成功" {
		t.Fatalf("期望成功，实际 %s", got)
	}
	if got := auditResultLabel("failure"); got != "失败" {
		t.Fatalf("期望失败，实际 %s", got)
	}
	if got := auditResultLabel(""); got != "—" {
		t.Fatalf("空值应返回占位符，实际 %s", got)
	}
}

// TestRoleNameLabel 验证角色中文标签。
func TestRoleNameLabel(t *testing.T) {
	cases := map[string]string{
		"admin":     "管理员",
		"developer": "开发者",
		"reader":    "只读用户",
		"":          "—",
	}
	for role, want := range cases {
		if got := roleNameLabel(role); got != want {
			t.Fatalf("角色 %q 期望 %q，实际 %q", role, want, got)
		}
	}
}

// TestEnabledLabel 验证启用状态标签。
func TestEnabledLabel(t *testing.T) {
	if got := enabledLabel(true); got != "启用" {
		t.Fatalf("期望启用，实际 %s", got)
	}
	if got := enabledLabel(false); got != "禁用" {
		t.Fatalf("期望禁用，实际 %s", got)
	}
}

// TestTruncateText 验证长文本截断。
func TestTruncateText(t *testing.T) {
	if got := truncateText("", 10); got != "—" {
		t.Fatalf("空文本应返回占位符，实际 %s", got)
	}
	if got := truncateText("短", 10); got != "短" {
		t.Fatalf("短文本不应截断，实际 %s", got)
	}
	long := strings.Repeat("字", 20)
	got := truncateText(long, 5)
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("长文本应带省略号: %s", got)
	}
	// 按字符（rune）截断，中文不会被截成半个字节。
	if len([]rune(got)) != 6 {
		t.Fatalf("截断长度错误（期望 5 字 + 省略号）: %s", got)
	}
}

// TestShortId 验证任务号截断。
func TestShortId(t *testing.T) {
	if got := shortId("abc"); got != "abc" {
		t.Fatalf("短 ID 不应截断，实际 %s", got)
	}
	if got := shortId("2004dfcd-da80-4c53"); got != "2004dfcd" {
		t.Fatalf("应截断为前 8 位，实际 %s", got)
	}
}

// TestHasUnfinishedTask 验证未完成任务判定。
func TestHasUnfinishedTask(t *testing.T) {
	if hasUnfinishedTask([]importTaskItem{{Status: "success"}, {Status: "failure"}}) {
		t.Fatal("全部结束时不应判定为未完成")
	}
	if !hasUnfinishedTask([]importTaskItem{{Status: "success"}, {Status: "running"}}) {
		t.Fatal("存在执行中任务应判定为未完成")
	}
	if !hasUnfinishedTask([]importTaskItem{{Status: "pending"}}) {
		t.Fatal("存在等待中任务应判定为未完成")
	}
	if hasUnfinishedTask(nil) {
		t.Fatal("空列表不应判定为未完成")
	}
}

// TestOrDefault 验证默认值回退。
func TestOrDefault(t *testing.T) {
	if got := orDefault("", "默认"); got != "默认" {
		t.Fatalf("空值应返回默认值，实际 %s", got)
	}
	if got := orDefault("  ", "默认"); got != "默认" {
		t.Fatalf("空白值应返回默认值，实际 %s", got)
	}
	if got := orDefault("实际", "默认"); got != "实际" {
		t.Fatalf("非空值应原样返回，实际 %s", got)
	}
}

// TestDashIfEmpty 验证占位符替换。
func TestDashIfEmpty(t *testing.T) {
	if got := dashIfEmpty(""); got != "—" {
		t.Fatalf("空值应返回占位符，实际 %s", got)
	}
	if got := dashIfEmpty("值"); got != "值" {
		t.Fatalf("非空值应原样返回，实际 %s", got)
	}
}

// TestFormatTimeSafe 验证时间安全格式化。
func TestFormatTimeSafe(t *testing.T) {
	if got := formatTimeSafe(""); got != "—" {
		t.Fatalf("空时间应返回占位符，实际 %s", got)
	}
	if got := formatTimeSafe("2026-11-06T10:38:12Z"); got == "—" || got == "" {
		t.Fatalf("合法时间应正常格式化，实际 %s", got)
	}
}

// TestBuildListPath 验证查询参数拼接。
func TestBuildListPath(t *testing.T) {
	if got := buildListPath("/api/v1/x", nil); got != "/api/v1/x" {
		t.Fatalf("无参数时不应加问号，实际 %s", got)
	}
	paging := defaultPaging()
	got := buildListPath("/api/v1/x", paging.values())
	if !strings.Contains(got, "page=1") || !strings.Contains(got, "pageSize=20") {
		t.Fatalf("分页参数缺失: %s", got)
	}
}

// TestPagingValues 验证分页参数编码。
func TestPagingValues(t *testing.T) {
	query := pagingOptions{Page: 3, PageSize: 50}.values()
	if query.Get("page") != "3" || query.Get("pageSize") != "50" {
		t.Fatalf("分页参数错误: %v", query)
	}
}

// TestTrimSlash 验证仓库名首尾斜杠清理。
func TestTrimSlash(t *testing.T) {
	cases := map[string]string{
		"/library/nginx/": "library/nginx",
		"library/nginx":   "library/nginx",
		"  nginx  ":       "nginx",
		"":                "",
	}
	for input, want := range cases {
		if got := trimSlash(input); got != want {
			t.Fatalf("%q 期望 %q，实际 %q", input, want, got)
		}
	}
}
