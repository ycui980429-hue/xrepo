package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
)

// table 简易终端表格，统一各命令的列宽与对齐方式。
//
// 设计说明：CLI 不引入第三方表格库，使用标准库 text/tabwriter，
// 以制表符分隔单元格，由 tabwriter 计算列宽，中文字符宽度交由终端处理。
type table struct {
	// writer 底层表格写入器。
	writer *tabwriter.Writer
	// header 表头。
	header []string
	// rows 数据行。
	rows [][]string
}

// newTable 创建表格并写入表头。
func newTable(output io.Writer, header ...string) *table {
	t := &table{writer: tabwriter.NewWriter(output, 0, 4, 2, ' ', 0), header: header}
	return t
}

// addRow 追加一行数据，单元格数量需与表头一致（多余列会被截断）。
func (t *table) addRow(cells ...string) {
	row := make([]string, len(t.header))
	for i := range row {
		if i < len(cells) {
			row[i] = cells[i]
		} else {
			row[i] = "—"
		}
	}
	t.rows = append(t.rows, row)
}

// render 输出表格，无数据时打印提示语。
func (t *table) render(emptyHint string) {
	if len(t.rows) == 0 {
		fmt.Fprintln(t.writer, emptyHint)
		_ = t.writer.Flush()
		return
	}

	fmt.Fprintln(t.writer, strings.Join(t.header, "\t"))
	for _, row := range t.rows {
		fmt.Fprintln(t.writer, strings.Join(row, "\t"))
	}
	_ = t.writer.Flush()
}

// pagingOptions 分页命令行参数。
type pagingOptions struct {
	// Page 页码，从 1 开始。
	Page int
	// PageSize 每页条数。
	PageSize int
}

// values 转换为查询参数。
func (p pagingOptions) values() url.Values {
	query := url.Values{}
	query.Set("page", fmt.Sprintf("%d", p.Page))
	query.Set("pageSize", fmt.Sprintf("%d", p.PageSize))
	return query
}

// defaultPaging 返回默认分页参数：第 1 页，每页 20 条。
func defaultPaging() pagingOptions {
	return pagingOptions{Page: 1, PageSize: 20}
}

// formatTimeSafe 安全格式化时间，空值或非法值返回占位符。
func formatTimeSafe(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return "—"
	}
	return formatTime(raw)
}

// dashIfEmpty 空字符串返回占位符，便于表格对齐。
func dashIfEmpty(value string) string {
	if strings.TrimSpace(value) == "" {
		return "—"
	}
	return value
}

// orDefault 返回非空值或默认值。
func orDefault(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// nowUnixMilli 返回当前毫秒时间戳。
func nowUnixMilli() int64 {
	return time.Now().UnixMilli()
}

// requireArgs 校验位置参数数量，不足时输出用法并返回错误。
func requireArgs(got []string, want int, usage string) error {
	if len(got) < want {
		return errs.Newf(codes.ParamInvalid, "参数不足，用法：%s", usage)
	}
	return nil
}

// confirmDanger 危险操作二次确认，返回是否继续。
//
// 说明：`--force` 在调用处处理，此处仅负责交互式确认。
func (a *App) confirmDanger(label string) bool {
	confirmed, err := confirmAction(label)
	if err != nil {
		fmt.Fprintf(a.stderr, "读取确认失败：%v\n", err)
		return false
	}
	if !confirmed {
		fmt.Fprintln(a.stdout, "已取消")
	}
	return confirmed
}

// decodeOne 把响应数据解码为单个对象，失败时返回包装后的错误。
func decodeOne[T any](resp *apiResponse) (*T, error) {
	target := new(T)
	if err := decodeData(resp, target); err != nil {
		return nil, err
	}
	return target, nil
}

// decodePage 把响应数据解码为分页结构。
func decodePage[T any](resp *apiResponse) (*pageData[T], error) {
	target := &pageData[T]{}
	if err := decodeData(resp, target); err != nil {
		return nil, err
	}
	return target, nil
}

// printJson 以缩进 JSON 输出任意值，供 -o json 分支复用。
func (a *App) printJson(value any) int {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		fmt.Fprintf(a.stderr, "序列化输出失败：%v\n", err)
		return ExitFailure
	}
	fmt.Fprintln(a.stdout, string(raw))
	return ExitOk
}

// newInputReader 创建标准输入读取器，供交互式提示复用。
//
// 说明：每次都新建 reader 会丢失缓冲区中已读的数据，因此交互流程中
// 应按顺序复用同一个 reader；单次输入场景下新建即可。
func newInputReader() *bufio.Reader {
	return bufio.NewReader(os.Stdin)
}

// sleepSeconds 等待指定秒数，小于等于 0 时使用 1 秒兜底。
func sleepSeconds(seconds int) {
	if seconds <= 0 {
		seconds = 1
	}
	time.Sleep(time.Duration(seconds) * time.Second)
}
