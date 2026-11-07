package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/runtime/native"
)

// BuildService 镜像构建服务（方案 §6.3 Dockerfile 子集）。
//
// 委托给自研引擎执行：解析 Dockerfile、打包 COPY 层、提交 manifest。
// 服务层负责参数校验、路径安全与审计。
type BuildService struct {
	// engine 自研引擎实例（构建在引擎内完成，与容器运行共享存储）。
	engine *native.Engine
	// audit 审计服务。
	audit *AuditService
}

// NewBuildService 构造构建服务。
func NewBuildService(engine *native.Engine, audit *AuditService) *BuildService {
	return &BuildService{engine: engine, audit: audit}
}

// BuildRequest API 层构建请求。
type BuildRequest struct {
	// Tag 目标镜像标签，如 myapp:1.0。
	Tag string `json:"tag"`
	// Dockerfile 内容（未提供时读取 ContextDir/Dockerfile）。
	Dockerfile string `json:"dockerfile"`
	// ContextDir 构建上下文目录（服务端本地路径）。
	ContextDir string `json:"contextDir"`
	// Operator 操作人。
	Operator string `json:"operator"`
}

// BuildResult 构建结果。
type BuildResult struct {
	// Repository 目标仓库。
	Repository string `json:"repository"`
	// Tag 目标标签。
	Tag string `json:"tag"`
	// ImageId 镜像配置摘要。
	ImageId string `json:"imageId"`
}

// Build 执行构建。
func (s *BuildService) Build(ctx context.Context, req BuildRequest) (*BuildResult, error) {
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

	imageId, err := s.engine.Build(ctx, native.BuildRequest{
		Dockerfile: dockerfile,
		ContextDir: contextDir,
		Repository: repository,
		Tag:        tagName,
		Operator:   req.Operator,
	})
	if err != nil {
		return nil, errs.Newf(codes.ArchiveInvalid, "构建失败：%v", err)
	}

	s.audit.Record(ctx, AuditEntry{
		Username: req.Operator,
		Action:   "image.build",
		Resource: repository + ":" + tagName,
		Result:   "success",
		Detail:   fmt.Sprintf("上下文 %s，镜像 ID %s", contextDir, imageId),
	})
	return &BuildResult{Repository: repository, Tag: tagName, ImageId: imageId}, nil
}
