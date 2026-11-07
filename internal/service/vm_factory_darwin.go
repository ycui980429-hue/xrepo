//go:build darwin && cgo && !xrepodesktop

package service

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/oci"
	"github.com/xrepo/xrepo/internal/runtime"
	"github.com/xrepo/xrepo/internal/vm"
)

// vmDriverFactory macOS 独立服务端的 VM 驱动工厂。
//
// 适用于 xrepo serve 进程（无 Wails，可与 Virtualization.framework
// 共存）。桌面应用构建必须带 xrepodesktop 标签改用桩实现——Wails
// 与 VZ 的 Objective-C 符号冲突（见 vm_factory_darwin_desktop.go）。
//
// 工厂内注入镜像传输回调：VM 内引擎需要镜像时，从宿主机仓库
// 导出 docker-archive 流式推送，不经落盘。
func vmDriverFactory(cfg *config.Config, export *ExportService, image *ImageService,
	operator string) (func(string) runtime.Driver, error) {

	dataDir := filepath.Join(cfg.Storage.RootDir, "vm-manager")
	hostURL := "http://" + cfg.Server.RegistryHost

	manager, err := vm.EnsureManager(dataDir, hostURL)
	if err != nil {
		return nil, fmt.Errorf("初始化 VM 管理器失败: %w", err)
	}

	factory := manager.Factory()
	return func(rootDir string) runtime.Driver {
		driver := factory(rootDir)
		if transport, ok := driver.(interface {
			SetImageTransport(func(context.Context, string, string) (io.ReadCloser, error))
		}); ok {
			transport.SetImageTransport(imageTransportOf(export, image, operator))
		}
		return driver
	}, nil
}

// imageTransportOf 构造「从宿主机仓库导出镜像归档流」的回调。
//
// 实现要点：ExportToWriter 是推式写出，而 VM 驱动需要拉式流——
// 用 io.Pipe 桥接，导出在独立 goroutine 进行；失败时以
// CloseWithError 传递给读端，VM 驱动据此报错。
func imageTransportOf(export *ExportService, image *ImageService, operator string) func(context.Context, string, string) (io.ReadCloser, error) {
	return func(ctx context.Context, repository, tag string) (io.ReadCloser, error) {
		reader, writer := io.Pipe()
		go func() {
			err := export.ExportToWriter(ctx, writer, image, ExportRequest{
				Repository: repository,
				Reference:  tag,
				Format:     oci.ExportDockerArchive,
				Images: []ImageRefSpec{
					{Repository: repository, Tag: tag},
				},
				Operator: operator,
			})
			_ = writer.CloseWithError(err)
		}()
		return reader, nil
	}
}

// stopVM 应用退出时停止 VM。
func stopVM() error {
	return vm.StopAll()
}
