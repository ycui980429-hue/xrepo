package cli

import (
	"flag"
	"strings"
)

// stringListFlag 可重复指定的字符串参数，用于 --port / --env / --volume。
//
// 标准库 flag 只提供单个字符串，重复指定会覆盖；运维习惯用
// `--port 8080:80 --port 8443:443` 表达多个映射，因此需要自定义类型。
type stringListFlag []string

// String 实现 flag.Value 接口。
func (s *stringListFlag) String() string {
	if s == nil {
		return ""
	}
	return strings.Join(*s, ",")
}

// Set 实现 flag.Value 接口，每次调用追加一个值。
func (s *stringListFlag) Set(value string) error {
	// 支持单个参数内用逗号分隔多个值，兼容 --env A=1,B=2 写法。
	for _, item := range strings.Split(value, ",") {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			*s = append(*s, trimmed)
		}
	}
	return nil
}

// newStringList 注册可重复的字符串参数并返回其指针。
func newStringList(flags *flag.FlagSet, name, usage string) *stringListFlag {
	list := &stringListFlag{}
	flags.Var(list, name, usage)
	return list
}
