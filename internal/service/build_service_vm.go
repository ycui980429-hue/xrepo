package service

// build_service_vm.go VM 模式的镜像构建服务。
//
// 构建上下文对 VM 内引擎不可见，流程分四步：
//  1. 宿主机把上下文目录打包推送到 VM（UploadDir，路径幂等）；
//  2. 调 VM 内原生构建（同一套 Dockerfile 子集实现）；
//  3. 从 VM 导出构建产物（docker-archive 流）；
//  4. 回灌宿主机仓库——VM 是临时环境，产物必须落到持久仓库。

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
)

// VMBuildDriver VM 构建所需的驱动能力（由 *vm.Driver 实现；
// 以接口声明隔离平台差异，非 darwin 构建不受影响）。
type VMBuildDriver interface {
	// UploadDir 同步宿主机目录到 VM 引擎，返回 VM 内绝对路径。
	UploadDir(ctx context.Context, localDir string) (string, error)
	// BuildRemote 在 VM 内执行镜像构建，返回镜像 ID。
	BuildRemote(ctx context.Context, tag, dockerfile, contextDir string) (string, error)
	// ExportImageStream 从 VM 导出镜像归档流（docker-archive）。
	ExportImageStream(ctx context.Context, repository, tag string) (io.ReadCloser, error)
	// PullImage 把镜像从宿主机仓库导入 VM 内镜像仓库。
	PullImage(ctx context.Context, image string, authHeader string) (string, error)
}

// VMBuildService VM 模式构建服务适配器。
type VMBuildService struct {
	// driver VM 驱动（同步目录、远端构建、导出流）。
	driver VMBuildDriver
	// import 导入服务（回灌构建产物）。
	imp *ImportService
	// audit 审计服务。
	audit *AuditService
}

// NewVMBuildService 构造 VM 构建服务。
func NewVMBuildService(driver VMBuildDriver, imp *ImportService, audit *AuditService) *VMBuildService {
	return &VMBuildService{driver: driver, imp: imp, audit: audit}
}

// Build 执行 VM 模式构建，语义与 native 构建一致。
func (s *VMBuildService) Build(ctx context.Context, req BuildRequest) (*BuildResult, error) {
	tag := strings.TrimSpace(req.Tag)
	if tag == "" {
		return nil, errs.Newf(codes.ParamInvalid, "缺少目标标签 tag，如 myapp:1.0")
	}
	repository, tagName := splitReference(tag)
	if repository == "" || tagName == "" {
		return nil, errs.Newf(codes.ParamInvalid, "目标标签格式不合法: %s", tag)
	}

	contextDir, err := filepath.Abs(strings.TrimSpace(req.ContextDir))
	if err != nil || req.ContextDir == "" {
		return nil, errs.Newf(codes.ParamInvalid, "缺少构建上下文 contextDir")
	}
	if info, statErr := os.Stat(contextDir); statErr != nil || !info.IsDir() {
		return nil, errs.Newf(codes.ParamInvalid, "构建上下文不是有效目录: %s", contextDir)
	}

	// Dockerfile：优先用请求内联内容，否则读上下文中的 Dockerfile。
	dockerfile := req.Dockerfile
	if strings.TrimSpace(dockerfile) == "" {
		content, readErr := os.ReadFile(filepath.Join(contextDir, "Dockerfile"))
		if readErr != nil {
			return nil, errs.Newf(codes.ParamInvalid,
				"未提供 Dockerfile 且在上下文中找不到 Dockerfile: %v", readErr)
		}
		dockerfile = string(content)
	}

	// 1. 基础镜像预导入：VM 内镜像仓库为空（临时环境），
	//    构建前把全部 FROM 基础镜像从宿主机仓库导入 VM。
	for _, base := range baseImagesOf(dockerfile) {
		if _, pullErr := s.driver.PullImage(ctx, base, ""); pullErr != nil {
			// 已存在的镜像导入可能因归档内标签差异失败，
			// 这里仅对「宿主机也不存在」的场景快速失败。
			return nil, errs.Newf(codes.ArchiveInvalid,
				"基础镜像 %s 无法导入 VM（请先 xrepo pull）：%v", base, pullErr)
		}
	}

	// 2. 同步构建上下文到 VM。
	remoteContext, err := s.driver.UploadDir(ctx, contextDir)
	if err != nil {
		return nil, errs.Newf(codes.ArchiveInvalid, "同步构建上下文失败：%v", err)
	}

	// 3. VM 内原生构建。
	imageId, err := s.driver.BuildRemote(ctx, tag, dockerfile, remoteContext)
	if err != nil {
		return nil, errs.Newf(codes.ArchiveInvalid, "构建失败：%v", err)
	}

	// 4. 导出构建产物并回灌宿主机仓库（VM 临时环境 → 持久仓库）。
	stream, err := s.driver.ExportImageStream(ctx, repository, tagName)
	if err != nil {
		return nil, errs.Newf(codes.ArchiveInvalid, "导出构建产物失败：%v", err)
	}
	defer func() { _ = stream.Close() }()
	if _, err := s.imp.ImportFromReader(ctx, stream, ImportOptions{
		TargetRepository: repository,
		TargetTag:        tagName,
		Overwrite:        true,
		Operator:         req.Operator,
	}); err != nil {
		return nil, errs.Newf(codes.ArchiveInvalid, "构建产物回灌仓库失败：%v", err)
	}

	s.audit.Record(ctx, AuditEntry{
		Username: req.Operator,
		Action:   "image.build",
		Resource: repository + ":" + tagName,
		Result:   "success",
		Detail:   fmt.Sprintf("VM 内构建，上下文 %s，镜像 ID %s", contextDir, imageId),
	})
	return &BuildResult{Repository: repository, Tag: tagName, ImageId: imageId}, nil
}

// baseImagesOf 提取 Dockerfile 中全部 FROM 基础镜像引用
//（多阶段构建取每段的镜像名，忽略 AS 别名）。
func baseImagesOf(dockerfile string) []string {
	seen := map[string]bool{}
	images := []string{}
	for _, line := range strings.Split(dockerfile, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToUpper(trimmed), "FROM ") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) < 2 {
			continue
		}
		base := fields[1]
		if base == "scratch" || seen[base] {
			continue
		}
		seen[base] = true
		images = append(images, base)
	}
	return images
}
