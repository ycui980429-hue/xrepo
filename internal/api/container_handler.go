package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/ctxkit"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/resp"
	"github.com/xrepo/xrepo/internal/runtime"
	"github.com/xrepo/xrepo/internal/service"
)

// registerContainerRoutes 注册容器相关路由。
func (h *Handler) registerContainerRoutes(group *gin.RouterGroup) {
	// 运行时能力探测：既供前端判断是否展示容器菜单，也供 CLI doctor 使用。
	group.GET("/runtime/info", h.RuntimeInfo)

	// 容器生命周期。
	group.GET("/containers", h.ListContainers)
	group.POST("/containers", h.DeployContainer)
	group.GET("/containers/:name", h.GetContainer)
	group.DELETE("/containers/:name", h.RemoveContainer)
	group.POST("/containers/:name/start", h.StartContainer)
	group.POST("/containers/:name/stop", h.StopContainer)
	group.POST("/containers/:name/restart", h.RestartContainer)
	group.POST("/containers/:name/pause", h.PauseContainer)
	group.POST("/containers/:name/unpause", h.UnpauseContainer)
	group.GET("/containers/:name/logs", h.ContainerLogs)
	group.POST("/containers/:name/exec", h.ExecContainer)
	group.GET("/containers/:name/stats", h.ContainerStats)

	// 运行时镜像管理（与 xrepo 仓库镜像区分：这里操作的是宿主机运行时里的镜像）。
	group.GET("/runtime/images", h.ListRuntimeImages)
	group.DELETE("/runtime/images", h.RemoveRuntimeImage)
}

// RegisterVM 接收 VM 内引擎的就绪通告。
//
// 场景：macOS 内嵌虚拟机启动后，VM 内的 xrepo 引擎向宿主机回连，
// 告知自己的 IP 与端口，宿主机据此把容器操作代理到 VM。
//
// 安全说明：该接口要求已认证（本机免登录模式下等同本机进程），
// 且地址记录在内存中，应用重启后由 VM 重新通告。
func (h *Handler) RegisterVM(c *gin.Context) {
	var req struct {
		// VmIp VM 的 IP 地址。
		VmIp string `json:"vmIp"`
		// VmPort VM 内引擎端口。
		VmPort int `json:"vmPort"`
		// EnginePid 引擎进程号（诊断用）。
		EnginePid int `json:"enginePid"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}
	if req.VmIp == "" || req.VmPort <= 0 {
		respondError(c, errs.Newf(codes.ParamInvalid, "vmIp 与 vmPort 必填"))
		return
	}

	h.services.Container.RegisterVMAgent(req.VmIp, req.VmPort, req.EnginePid)
	resp.OkMsg(c, "VM 已注册")
}

// RuntimeInfo 返回运行时环境信息与能力探测。
func (h *Handler) RuntimeInfo(c *gin.Context) {
	info, err := h.services.Container.RuntimeInfo(c.Request.Context())
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, gin.H{
		"enabled": h.services.Container.Enabled(),
		"info":    info,
	})
}

// ListContainers 查询容器列表。
func (h *Handler) ListContainers(c *gin.Context) {
	page, pageSize := parsePaging(c)
	views, total, err := h.services.Container.ListContainers(c.Request.Context(),
		c.Query("state"), c.Query("keyword"), page, pageSize)
	if err != nil {
		respondError(c, err)
		return
	}
	resp.OkPage(c, views, total, page, pageSize)
}

// DeployContainer 部署容器。
//
// 请求体与 service.DeployRequest 一致，字段说明见接口文档。
//
// start 字段的默认语义：未传时部署后立即启动，显式传 false 时仅创建。
// 判定必须基于 JSON 键是否存在——此前误用 GetPostForm（只查表单），
// JSON 请求里的 start=false 永远检测不到，被无条件改成 true，
// 导致调用方「先创建再启动」的两步流程在创建阶段就把容器启动了。
func (h *Handler) DeployContainer(c *gin.Context) {
	body, err := c.GetRawData()
	if err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "读取请求体失败：%v", err))
		return
	}

	var req service.DeployRequest
	if err := json.Unmarshal(body, &req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}

	req.Operator = ctxkit.Username(c)
	req.ClientIp = clientIp(c)
	var probe map[string]json.RawMessage
	_ = json.Unmarshal(body, &probe)
	if _, exists := probe["start"]; !exists {
		req.Start = true
	}

	result, err := h.services.Container.Deploy(c.Request.Context(), req)
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, result)
}

// GetContainer 查询容器详情。
func (h *Handler) GetContainer(c *gin.Context) {
	view, err := h.services.Container.GetContainer(c.Request.Context(), c.Param("name"))
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, view)
}

// removeContainer 是 RemoveContainer 的内部实现，供路由与复用。
func (h *Handler) removeContainer(c *gin.Context, name string) {
	if _, err := h.services.Container.Act(c.Request.Context(), name, service.ActionRemove,
		ctxkit.Username(c), clientIp(c)); err != nil {
		respondError(c, err)
		return
	}
	resp.OkMsg(c, "容器已删除")
}

// RemoveContainer 删除容器。
func (h *Handler) RemoveContainer(c *gin.Context) {
	h.removeContainer(c, c.Param("name"))
}

// StartContainer 启动容器。
func (h *Handler) StartContainer(c *gin.Context) { h.actContainer(c, service.ActionStart) }

// StopContainer 停止容器。
func (h *Handler) StopContainer(c *gin.Context) { h.actContainer(c, service.ActionStop) }

// RestartContainer 重启容器。
func (h *Handler) RestartContainer(c *gin.Context) { h.actContainer(c, service.ActionRestart) }

// PauseContainer 暂停容器。
func (h *Handler) PauseContainer(c *gin.Context) { h.actContainer(c, service.ActionPause) }

// UnpauseContainer 恢复容器。
func (h *Handler) UnpauseContainer(c *gin.Context) { h.actContainer(c, service.ActionUnpause) }

// actContainer 执行容器操作的公共实现。
func (h *Handler) actContainer(c *gin.Context, action service.ContainerAction) {
	view, err := h.services.Container.Act(c.Request.Context(), c.Param("name"), action,
		ctxkit.Username(c), clientIp(c))
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, view)
}

// ContainerLogs 读取容器日志。
//
// 查询参数：
//   - tail：返回末尾行数，默认 200；
//   - timestamps：是否附带时间戳；
//   - follow：仅告知客户端可轮询（本接口不做长连接）。
func (h *Handler) ContainerLogs(c *gin.Context) {
	tail := 200
	if raw := c.Query("tail"); raw != "" {
		if value, err := parseInt(raw); err == nil && value >= 0 {
			tail = value
		}
	}

	content, err := h.services.Container.ContainerLogs(c.Request.Context(), c.Param("name"),
		runtime.LogOptions{
			Tail:       tail,
			Timestamps: c.Query("timestamps") == "true",
		})
	if err != nil {
		respondError(c, err)
		return
	}

	// 日志为纯文本，直接返回 body 比包一层 JSON 更有用（可直接 grep）。
	c.Header("Content-Type", "text/plain; charset=utf-8")
	c.String(http.StatusOK, string(content))
}

// ExecContainer 在容器内执行命令。
//
// 当前状态：native 引擎的 exec 需要 setns 注入容器 namespace，
// 实现复杂度较高，暂返回明确提示而非静默失败。
// 后续通过 /proc/<pid>/ns/* + nsenter 模式实现。
func (h *Handler) ExecContainer(c *gin.Context) {
	var req struct {
		Command []string `json:"command" binding:"required"`
		User    string   `json:"user"`
		WorkDir string   `json:"workdir"`
		Env     []string `json:"env"`
	}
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

// ContainerStats 读取容器资源占用。
func (h *Handler) ContainerStats(c *gin.Context) {
	stats, err := h.services.Container.ContainerStats(c.Request.Context(), c.Param("name"))
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, stats)
}

// RuntimeImageItem 运行时镜像列表项。
type RuntimeImageItem struct {
	// Id 镜像 ID。
	Id string `json:"id"`
	// RepoTags 标签列表。
	RepoTags []string `json:"repoTags"`
	// SizeBytes 体积。
	SizeBytes int64 `json:"sizeBytes"`
	// CreatedAt 创建时间。
	CreatedAt time.Time `json:"createdAt"`
	// FromXrepo 是否来自本仓库。
	FromXrepo bool `json:"fromXrepo"`
}

// ListRuntimeImages 列出宿主机运行时中的镜像。
//
// 说明：该接口并非 OCI 协议的一部分，通过遍历本地容器使用的镜像得来，
// 目的仅是让运维知道宿主机上已有哪些镜像可用，避免重复拉取。
func (h *Handler) ListRuntimeImages(c *gin.Context) {
	if !h.services.Container.Enabled() {
		respondError(c, errs.Newf(codes.Forbidden, "容器功能未启用"))
		return
	}

	// 运行时未提供镜像列表抽象，这里通过容器列表反推已使用镜像；
	// 完整镜像列表请使用 runtime info + 容器详情。
	views, _, err := h.services.Container.ListContainers(c.Request.Context(), "", "", 1, 100)
	if err != nil {
		respondError(c, err)
		return
	}

	registryHost := h.services.Config.Server.RegistryHost
	seen := make(map[string]bool, len(views))
	images := make([]*RuntimeImageItem, 0, len(views))
	for _, view := range views {
		if seen[view.Image] {
			continue
		}
		seen[view.Image] = true
		images = append(images, &RuntimeImageItem{
			Id:        view.RuntimeId,
			RepoTags:  []string{view.Image},
			FromXrepo: strings.HasPrefix(view.Image, registryHost+"/"),
			CreatedAt: view.CreatedAt,
		})
	}
	resp.Ok(c, images)
}

// RemoveRuntimeImage 删除运行时中的镜像。
//
// 查询参数：image（必填）、force（默认 false）。
func (h *Handler) RemoveRuntimeImage(c *gin.Context) {
	if !h.services.Container.Enabled() {
		respondError(c, errs.Newf(codes.Forbidden, "容器功能未启用"))
		return
	}

	image := strings.TrimSpace(c.Query("image"))
	if image == "" {
		respondError(c, errs.Newf(codes.ParamInvalid, "缺少 image 参数"))
		return
	}
	force := c.Query("force") == "true"

	if err := h.services.Container.Driver().RemoveImage(c.Request.Context(), image, force); err != nil {
		respondError(c, errs.Wrapf(codes.StorageError, err, "删除运行时镜像失败"))
		return
	}

	h.services.Audit.Record(c.Request.Context(), service.AuditEntry{
		RequestId: ctxkit.RequestId(c), Username: ctxkit.Username(c),
		Action: "runtime.image.remove", Resource: image, ClientIp: clientIp(c),
	})
	resp.OkMsg(c, "运行时镜像已删除")
}

// parseBoolQuery 解析布尔查询参数，默认为 false。
func parseBoolQuery(raw string) bool {
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false
	}
	return value
}

// ensureFmtReferenced 保持 fmt 引用，供后续扩展日志格式化使用。
var _ = fmt.Sprintf
