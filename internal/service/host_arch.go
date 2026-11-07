package service

import "runtime"

// hostArchitecture 返回本机 CPU 架构，用于多架构镜像选择。
//
// 映射规则与 OCI 平台规范对齐：
//   - amd64  → amd64
//   - arm64  → arm64
//   - 386    → 386
func hostArchitecture() string {
	switch runtime.GOARCH {
	case "amd64":
		return "amd64"
	case "arm64":
		return "arm64"
	case "386":
		return "386"
	case "arm":
		return "arm"
	default:
		return runtime.GOARCH
	}
}
