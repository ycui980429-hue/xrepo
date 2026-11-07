package api

import (
	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/ctxkit"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/resp"
	"github.com/xrepo/xrepo/internal/service"
)

// RemotePushImage 把本仓库镜像推送到外部 Registry。
func (h *Handler) RemotePushImage(c *gin.Context) {
	var req struct {
		Image    string `json:"image" binding:"required"`
		Remote   string `json:"remote" binding:"required"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}
	result, err := h.services.RemotePush.Push(c.Request.Context(), service.RemotePushRequest{
		Image: req.Image, Remote: req.Remote,
		Username: req.Username, Password: req.Password,
		Operator: ctxkit.Username(c),
	})
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, gin.H{
		"repository": result.Repository, "tag": result.Tag, "digest": result.Digest,
		"layersPushed": result.LayersPushed, "layersSkipped": result.LayersSkipped,
		"destination": result.Destination,
	})
}
