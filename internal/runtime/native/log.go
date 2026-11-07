package native

import (
	"log"
)

// logWarn 输出引擎告警。
//
// 独立成函数便于后续接入统一日志（当前用标准库，避免引擎依赖上层 logx）。
func logWarn(message string) {
	log.Printf("[native] %s", message)
}
