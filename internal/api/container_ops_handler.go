package api

import (
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/ctxkit"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/resp"
)

// execRequest 容器内执行请求。
type execRequest struct {
	// Command argv 形式的命令。
	Command []string `json:"command" binding:"required"`
	// User "uid[:gid]"（可选）。
	User string `json:"user"`
	// WorkDir 工作目录（可选）。
	WorkDir string `json:"workdir"`
	// Env 额外环境变量。
	Env []string `json:"env"`
}

// ContainerExec 在容器内执行命令（docker exec 语义，同步返回输出）。
func (h *Handler) ContainerExec(c *gin.Context) {
	var req execRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}
	output, exitCode, err := h.services.Container.ContainerExec(
		c.Request.Context(), c.Param("name"), req.Command, req.User, req.WorkDir, req.Env)
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, gin.H{"output": output, "exitCode": exitCode})
}

// ContainerRename 重命名容器（docker rename 语义）。
func (h *Handler) ContainerRename(c *gin.Context) {
	var req struct {
		NewName string `json:"newName" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}
	if err := h.services.Container.RenameContainer(
		c.Request.Context(), c.Param("name"), req.NewName, ctxkit.Username(c)); err != nil {
		respondError(c, err)
		return
	}
	resp.OkMsg(c, "已重命名")
}

// ContainerTop 展示容器内进程（docker top 语义）。
func (h *Handler) ContainerTop(c *gin.Context) {
	var req struct {
		Command string `json:"command"`
	}
	_ = c.ShouldBindJSON(&req)
	command := req.Command
	if command == "" {
		command = "ps"
	}
	output, exitCode, err := h.services.Container.ContainerExec(
		c.Request.Context(), c.Param("name"), []string{"sh", "-c", command}, "", "", nil)
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, gin.H{"output": output, "exitCode": exitCode})
}

// ContainerPrune 清理所有已退出的容器（docker container prune 语义）。
func (h *Handler) ContainerPrune(c *gin.Context) {
	removed, err := h.services.Container.PruneExited(c.Request.Context(), ctxkit.Username(c))
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, gin.H{"removed": removed})
}

// parsePortHint 从端口字符串提取数字（0 表示未指定）。
func parsePortHint(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}
