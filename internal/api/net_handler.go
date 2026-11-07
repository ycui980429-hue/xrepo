package api

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/resp"
	"github.com/xrepo/xrepo/internal/netforward"
)

// RegisterPortForward 注册一条 vsock 端口转发。
//
// 宿主机驱动在发布端口（-p）时调用：VM 内引擎在 vsock 上监听
// listenPort，把宿主经直连通道送来的连接转发到 target
// （host 网络模式下容器直接绑在 VM 网络栈上）。
func (h *Handler) RegisterPortForward(c *gin.Context) {
	var req struct {
		// ListenPort vsock 监听端口（与宿主发布端口同号）。
		ListenPort int `json:"listenPort" binding:"required"`
		// Target 转发目标，如 127.0.0.1:80。
		Target string `json:"target" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}
	if req.ListenPort <= 0 || req.ListenPort > 65535 {
		respondError(c, errs.Newf(codes.ParamInvalid, "listenPort 越界: %d", req.ListenPort))
		return
	}
	if err := netforward.RegisterForward(req.ListenPort, req.Target); err != nil {
		respondError(c, errs.Newf(codes.Conflict, "%v", err))
		return
	}
	resp.OkMsg(c, "转发已注册")
}

// UnregisterPortForward 注销端口转发（容器删除时释放）。
func (h *Handler) UnregisterPortForward(c *gin.Context) {
	port, err := strconv.Atoi(c.Param("port"))
	if err != nil || port <= 0 {
		respondError(c, errs.Newf(codes.ParamInvalid, "端口不合法"))
		return
	}
	netforward.UnregisterForward(port)
	resp.OkMsg(c, "转发已注销")
}
