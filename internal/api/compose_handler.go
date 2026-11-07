package api

import (
	"os"
	"path/filepath"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/ctxkit"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/resp"
	"github.com/xrepo/xrepo/internal/service"
)

// ComposeUp 启动编排（方案 §9 compose 子集）。
func (h *Handler) ComposeUp(c *gin.Context) {
	var req struct {
		// File compose 文件路径（服务端可读）；Content 直接给内容。
		File    string `json:"file"`
		Content string `json:"content"`
		Project string `json:"project"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}

	content := req.Content
	if content == "" {
		if req.File == "" {
			respondError(c, errs.Newf(codes.ParamInvalid, "需要 file 或 content 之一"))
			return
		}
		abs, err := filepath.Abs(req.File)
		if err != nil {
			respondError(c, errs.Newf(codes.ParamInvalid, "路径不合法：%v", err))
			return
		}
		raw, readErr := os.ReadFile(abs)
		if readErr != nil {
			respondError(c, errs.Newf(codes.ParamInvalid, "读取 compose 文件失败：%v", readErr))
			return
		}
		content = string(raw)
	}

	result, err := h.services.Compose.Up(c.Request.Context(), service.ComposeUpRequest{
		Content: content, Project: req.Project, Operator: ctxkit.Username(c),
	})
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, result)
}

// ComposeDown 停止并删除编排容器。
func (h *Handler) ComposeDown(c *gin.Context) {
	var req struct {
		Project string `json:"project" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}
	removed, err := h.services.Compose.Down(c.Request.Context(), service.ComposeDownRequest{
		Project: req.Project, Operator: ctxkit.Username(c),
	})
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, gin.H{"removed": removed})
}
