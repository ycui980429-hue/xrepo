package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/ctxkit"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/logx"
	"github.com/xrepo/xrepo/internal/service"
)

// RemotePullImage 从外部镜像仓库（Docker Hub 等）拉取镜像并入库。
//
// SSE 流式响应：每行一个 JSON 进度事件（层下载状态、结果），
// CLI 实时渲染 docker 样式进度条。响应头 Content-Type 为
// text/event-stream，客户端逐行读取。
func (h *Handler) RemotePullImage(c *gin.Context) {
	var req struct {
		Image    string `json:"image" binding:"required"`
		Platform string `json:"platform"`
		Username string `json:"username"`
		Password string `json:"password"`
		Mirror   string `json:"mirror"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}

	// SSE 流式响应头。
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)

	sendEvent := func(eventType, layer, status string, message string) {
		event := map[string]any{
			"type": eventType, "layer": layer, "status": status, "message": message,
		}
		data, _ := json.Marshal(event)
		fmt.Fprintf(c.Writer, "%s\n", data)
		c.Writer.Flush()
	}

	// 拉取耗时与镜像体积成正比：给足 30 分钟窗口。
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Minute)
	defer cancel()

	logx.Info("远程拉取开始", "user", ctxkit.Username(c), "image", req.Image)

	result, err := h.services.Remote.Pull(ctx, service.RemotePullRequest{
		Image:    req.Image,
		Platform: req.Platform,
		Username: req.Username,
		Password: req.Password,
		Mirror:   req.Mirror,
		Operator: ctxkit.Username(c),
	}, func(message string) {
		// 进度事件：发到 SSE 流。
		sendEvent("progress", "", "", message)
		logx.Info("远程拉取进度", "image", req.Image, "进度", message)
	})
	if err != nil {
		sendEvent("error", "", "", err.Error())
		return
	}

	// 最终结果事件。
	resultJSON, _ := json.Marshal(gin.H{
		"repository":    result.Repository,
		"tag":           result.Tag,
		"digest":        result.Digest,
		"platform":      result.Platform,
		"layersPulled":  result.LayersPulled,
		"layersSkipped": result.LayersSkipped,
		"totalBytes":    result.TotalBytes,
		"source":        result.Source,
	})
	sendEvent("result", "", "", string(resultJSON))
}
