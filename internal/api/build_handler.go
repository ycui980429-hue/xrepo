package api

import (
	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/ctxkit"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/resp"
	"github.com/xrepo/xrepo/internal/service"
)

// BuildImage 执行镜像构建（方案 §6.3 Dockerfile 子集）。
func (h *Handler) BuildImage(c *gin.Context) {
	if h.services.Build == nil {
		respondError(c, errs.Newf(codes.Forbidden,
			"当前运行时驱动不支持构建（需 runtime.driver: native）"))
		return
	}
	var req service.BuildRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}
	req.Operator = ctxkit.Username(c)
	result, err := h.services.Build.Build(c.Request.Context(), req)
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, gin.H{
		"repository": result.Repository,
		"tag":        result.Tag,
		"imageId":    result.ImageId,
	})
}
