// Package service 实现业务服务层，承载鉴权、仓库、镜像、导入导出与运维能力。
//
// 分层约束：
//   - service 依赖 store / blobstore / oci，不依赖 gin；
//   - 所有对外错误一律为 errs.BizError，便于 API 层统一转换；
//   - 涉及多表写入的操作使用仓储提供的事务能力保证一致性。
package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/xrepo/xrepo/internal/blobstore"
	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/pkg/logx"
	"github.com/xrepo/xrepo/internal/runtime"
	"github.com/xrepo/xrepo/internal/runtime/native"
	"github.com/xrepo/xrepo/internal/store"
)

// BuildRunner 镜像构建能力接口（native 本地构建 / VM 代理构建）。
type BuildRunner interface {
	// Build 执行一次镜像构建。
	Build(ctx context.Context, req BuildRequest) (*BuildResult, error)
}

// Container 服务容器，聚合全部服务实例，供 API 层注入。
type Container struct {
	// Config 配置快照。
	Config *config.Config
	// Store 元数据仓储聚合。
	Store *store.Store
	// Blob 内容寻址存储。
	Blob *blobstore.Store

	// Auth 鉴权服务。
	Auth *AuthService
	// User 用户服务。
	User *UserService
	// Repository 仓库服务。
	Repository *RepositoryService
	// Image 镜像服务。
	Image *ImageService
	// Import 导入服务。
	Import *ImportService
	// Remote 远程拉取服务（从 Docker Hub 等外部仓库拉取入库）。
	Remote *RemotePullService
	// RemotePush 远程推送服务（推送到外部 Registry）。
	RemotePush *RemotePushService
	// Build 镜像构建服务（Dockerfile 子集），driver 不支持构建时为 nil。
	// native 走本地引擎，vm 走「上下文同步 → VM 内构建 → 回灌」链路。
	Build BuildRunner
	// Compose 多容器编排服务。
	Compose *ComposeService
	// Export 导出服务。
	Export *ExportService
	// Gc 垃圾回收服务。
	Gc *GcService
	// Audit 审计服务。
	Audit *AuditService
	// Token Registry V2 令牌服务。
	Token *TokenService
	// Container 容器部署服务。
	Container *ContainerService
	// runtime 运行时驱动，未启用时为 nil。
	runtime runtime.Driver
	// vmAgents VM 引擎注册表。
	vmAgents *VMAgentRegistry
}

// NewContainer 构造服务容器，完成初始化管理员与目录准备。
func NewContainer(ctx context.Context, cfg *config.Config) (*Container, error) {
	// 先确保数据库所在目录存在，SQLite 无法在缺失目录上创建文件。
	if err := os.MkdirAll(filepath.Dir(cfg.Database.Path), 0o750); err != nil {
		return nil, fmt.Errorf("创建数据库目录失败: %w", err)
	}
	if err := os.MkdirAll(cfg.Storage.RootDir, 0o750); err != nil {
		return nil, fmt.Errorf("创建数据目录失败: %w", err)
	}

	st, err := store.Open(cfg)
	if err != nil {
		return nil, err
	}

	blobs, err := blobstore.New(cfg)
	if err != nil {
		_ = st.Close()
		return nil, err
	}

	container := &Container{Config: cfg, Store: st, Blob: blobs}
	container.Audit = NewAuditService(st.Audit)
	container.vmAgents = NewVMAgentRegistry()
	container.User = NewUserService(st.User, cfg.Auth)
	container.Auth = NewAuthService(st.User, cfg.Auth, container.Audit)
	container.Repository = NewRepositoryService(st.Repository, container.Audit)
	container.Image = NewImageService(cfg, st, blobs, container.Repository, container.Audit)
	container.Import = NewImportService(cfg, st, blobs, container.Image, container.Audit)
	container.Remote = NewRemotePullService(container.Image, container.Audit)
	container.RemotePush = NewRemotePushService(container.Image, container.Audit)
	container.Export = NewExportService(cfg, st, blobs, container.Audit)
	container.Gc = NewGcService(cfg, st, blobs, container.Audit)
	container.Token = NewTokenService(cfg.Auth, st.User, st.Repository)

	// 容器运行时按配置初始化：driver=none 时保持为 nil，镜像仓库功能不受影响。
	// Export 先于运行时构造：VM 驱动的镜像传输回调需要导出服务。
	driverOpts := runtime.Options{
		Endpoint:       cfg.Runtime.Endpoint,
		RequestTimeout: cfg.RuntimeRequestTimeout(),
		AllowDiskLimit: cfg.Runtime.AllowDiskLimit,
		NativeRootDir:  filepath.Join(cfg.Storage.RootDir, "engine"),
	}

	switch cfg.Runtime.Driver {
	case "native":
		// 自研引擎需要镜像解析器，直接复用已有的镜像服务。
		driverOpts.NativeFactory = func(rootDir string) runtime.Driver {
			return NewNativeDriver(rootDir, container.Image)
		}
	case "vm":
		// macOS 内嵌虚拟机：VM 内运行自研引擎，宿主机代理容器操作。
		vmFactory, vmErr := vmDriverFactory(cfg, container.Export, container.Image, "system")
		if vmErr != nil {
			_ = st.Close()
			return nil, fmt.Errorf("初始化 VM 驱动失败: %w", vmErr)
		}
		driverOpts.NativeFactory = vmFactory
	}

	driver, err := runtime.NewDriver(cfg.Runtime.Driver, driverOpts)
	if err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("初始化容器运行时失败: %w", err)
	}
	container.runtime = driver
	container.Container = NewContainerService(cfg, driver, st,
		container.Repository, container.Image, container.Audit)

	container.Compose = NewComposeService(container.Container, container.Audit)

	// 构建服务：native 驱动下直接复用同一引擎（共享层存储）；
	// VM 驱动下走「上下文同步 → VM 内构建 → 产物回灌」链路。
	if nativeDriver, ok := driver.(*native.Driver); ok {
		container.Build = NewBuildService(nativeDriver.Engine(), container.Audit)
	} else if vmCapable, ok := driver.(VMBuildDriver); ok {
		container.Build = NewVMBuildService(vmCapable, container.Import, container.Audit)
	}

	if err := container.bootstrap(ctx); err != nil {
		_ = st.Close()
		return nil, err
	}
	return container, nil
}

// bootstrap 执行启动初始化：默认管理员账号与官方镜像仓库。
//
// "library" 命名空间是官方仓库（对标 Docker Hub 的 library），
// 首次启动自动创建为公开仓库，用于存放基础镜像。
func (c *Container) bootstrapOfficialRepo(ctx context.Context) {
	existing, err := c.Repository.GetOrNil(ctx, "library/base")
	if err != nil || existing != nil {
		return // 已存在，跳过
	}
	_, _ = c.Repository.Create(ctx, CreateRepositoryRequest{
		Name:        "library/base",
		Description: "官方基础镜像仓库（存放 alpine、busybox 等基础镜像）",
		Visibility:  model.VisibilityPublic,
	}, "system", "")
}

// bootstrap 执行启动初始化：确保默认管理员账号存在。
func (c *Container) bootstrap(ctx context.Context) error {
	if err := c.User.EnsureAdmin(ctx); err != nil {
		return err
	}
	c.bootstrapOfficialRepo(ctx)
	return nil
}

// Close 释放资源。
func (c *Container) Close() error {
	return c.Store.Close()
}

// StartBackground 启动后台任务，返回停止函数。
func (c *Container) StartBackground() func() {
	stopCh := make(chan struct{})

	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				// 清理超时未完成的分块上传会话，避免临时文件堆积。
				c.Blob.CleanupSessions(2 * time.Hour)

				// 同步容器状态：容器可能被外部停止或删除，数据库会滞后。
				if c.Container != nil && c.Container.Enabled() {
					ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
					if _, err := c.Container.SyncStates(ctx); err != nil {
						logx.Warn("同步容器状态失败", "err", err)
					}
					cancel()
				}
			}
		}
	}()

	// 返回的停止函数在应用退出时调用：同步关闭 VM（macOS 内嵌虚拟机），
	// 保证 VM 干净关闭。此前误在启动时立即 stopVM，导致服务端每次重启
	// 都杀掉 VM，容器状态全部丢失（已丢失）。
	return func() {
		close(stopCh)
		if err := stopVM(); err != nil {
			logx.Warn("停止 VM 失败", "err", err)
		}
	}
}
