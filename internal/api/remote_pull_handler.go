package api

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/ctxkit"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/logx"
	"github.com/xrepo/xrepo/internal/pkg/resp"
	"github.com/xrepo/xrepo/internal/service"
)

// RemotePullImage 从外部镜像仓库（Docker Hub 等）拉取镜像并入库。
//
// 服务端直连上游仓库完成 manifest 与各层数据块的下载与存储，
// 与本地导入共享内容寻址存储（已存在的层自动跳过）。
// 镜像拉取耗时较长，接口同步返回最终结果，进度写入服务日志。
func (h *Handler) RemotePullImage(c *gin.Context) {
	var req struct {
		// Image 镜像引用，如 nginx:1.25、ghcr.io/org/img:v1。
		Image string `json:"image" binding:"required"`
		// Platform 目标平台，如 linux/arm64；为空按服务端架构。
		Platform string `json:"platform"`
		// Username 上游仓库用户名（匿名拉取可空）。
		Username string `json:"username"`
		// Password 上游仓库密码或访问令牌。
		Password string `json:"password"`
		// Mirror Docker Hub 镜像源（内网环境指定）。
		Mirror string `json:"mirror"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}

	// 拉取耗时与镜像体积成正比：给足 30 分钟窗口，
	// 请求上下文随客户端断开自动取消，服务端停止无谓下载。
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Minute)
	defer cancel()

	result, err := h.services.Remote.Pull(ctx, service.RemotePullRequest{
		Image:    req.Image,
		Platform: req.Platform,
		Username: req.Username,
		Password: req.Password,
		Mirror:   req.Mirror,
		Operator: ctxkit.Username(c),
	}, func(message string) {
		// 进度写服务日志，便于排障（接口本身同步返回结果）。
		logx.Info("远程拉取进度", "user", ctxkit.Username(c), "image", req.Image, "进度", message)
	})
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, gin.H{
		"repository":    result.Repository,
		"tag":           result.Tag,
		"digest":        result.Digest,
		"platform":      result.Platform,
		"layersPulled":  result.LayersPulled,
		"layersSkipped": result.LayersSkipped,
		"totalBytes":    result.TotalBytes,
		"source":        result.Source,
	})
}
