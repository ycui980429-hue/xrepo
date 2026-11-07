//go:build linux

package desktop

// defaultRuntimeDriver Linux 上用自研引擎（namespaces + cgroups + overlayfs）。
func defaultRuntimeDriver() string {
	return "native"
}
