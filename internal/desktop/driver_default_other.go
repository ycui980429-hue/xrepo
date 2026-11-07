//go:build !darwin && !linux

package desktop

// defaultRuntimeDriver 其他平台不提供容器能力。
func defaultRuntimeDriver() string {
	return "none"
}
