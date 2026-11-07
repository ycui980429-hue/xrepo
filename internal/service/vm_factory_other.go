//go:build !darwin || !cgo

package service

import (
	"fmt"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/runtime"
)

// vmDriverFactory 非 macOS 平台不支持 VM 驱动。
func vmDriverFactory(cfg *config.Config, export *ExportService, image *ImageService,
	operator string) (func(string) runtime.Driver, error) {
	return nil, fmt.Errorf("VM 驱动仅支持 macOS（Virtualization.framework）")
}

// stopVM 非 macOS 平台无 VM。
func stopVM() error {
	return nil
}
