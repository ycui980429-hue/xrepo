package api

import (
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/oci"
	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/ctxkit"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/logx"
	"github.com/xrepo/xrepo/internal/pkg/resp"
	"github.com/xrepo/xrepo/internal/service"
)

// Handler 管理端 REST 接口处理器。
type Handler struct {
	// services 服务容器。
	services *service.Container
	// localUser 免登录模式下使用的本机管理员账号，为 nil 表示未启用。
	localUser *model.User
}

// NewHandler 创建处理器。
//
// 免登录模式（桌面版）下会预先解析出本机管理员账号，
// 使每个请求无需查库即可建立会话。
func NewHandler(services *service.Container) *Handler {
	handler := &Handler{services: services}

	if services.Config.Auth.LocalNoAuth {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		user, err := services.User.GetByUsername(ctx, services.Config.Auth.AdminUsername)
		if err == nil && user != nil {
			handler.localUser = user
		} else {
			logx.Warn("免登录模式未能加载本机管理员账号，将退回令牌鉴权",
				"username", services.Config.Auth.AdminUsername, "err", err)
		}
	}
	return handler
}

// Register 注册管理端路由。
func (h *Handler) Register(group *gin.RouterGroup) {
	auth := h.services.Auth

	// 公开接口。
	group.GET("/healthz", h.HealthCheck)
	group.GET("/version", h.Version)
	group.POST("/auth/login", h.Login)

	// 需要登录。
	authed := group.Group("")
	authed.Use(AuthRequired(auth, h.localUser, h.services.Config.Auth.LocalNoAuth))
	{
		authed.GET("/auth/profile", h.Profile)
		authed.POST("/auth/logout", h.Logout)
		authed.PUT("/auth/password", h.ChangePassword)

		// 仓库。
		authed.GET("/repositories", h.ListRepositories)
		authed.POST("/repositories", h.CreateRepository)
		authed.GET("/images", h.ListAllImages)
		authed.GET("/images/search", h.SearchImages)
		// 仓库名可能包含斜杠（如 library/nginx），因此统一使用通配参数，
		// 由处理器按尾部 /tags/ 段区分「仓库详情」与「标签操作」。
		authed.GET("/repositories/*name", h.RepositoryGetDispatch)
		authed.PUT("/repositories/*name", h.UpdateRepository)
		authed.DELETE("/repositories/*name", h.RepositoryDeleteDispatch)

		// 镜像导入导出。
		authed.POST("/images/import", h.ImportImage)
		authed.POST("/images/import/async", h.ImportImageAsync)
		authed.POST("/images/remote-pull", h.RemotePullImage)
		authed.POST("/images/remote-push", h.RemotePushImage)
		authed.POST("/images/build", h.BuildImage)

		// 多容器编排（compose 子集）。

		// 容器操作补充（docker 对标）：rename / top / prune。
		authed.POST("/containers/:name/rename", h.ContainerRename)
		authed.POST("/containers/:name/top", h.ContainerTop)
		authed.POST("/containers/prune", h.ContainerPrune)

		// 多容器编排（compose 子集）。
		authed.POST("/compose/up", h.ComposeUp)
		authed.POST("/compose/down", h.ComposeDown)
		authed.GET("/images/import/tasks", h.ListImportTasks)
		authed.GET("/images/import/tasks/:id", h.GetImportTask)
		authed.GET("/images/export", h.ExportImage)
		authed.POST("/images/export", h.ExportImageToFile)
		authed.GET("/images/archives", h.ListArchives)
		authed.POST("/images/tag", h.CreateTag)

		// 容器部署与运行时。
		h.registerContainerRoutes(authed)
		// VM 引擎通告（macOS 内嵌虚拟机启动后回连）。
		authed.POST("/vm/register", h.RegisterVM)

		// 端口转发（VM 内引擎把 vsock 连接转发到容器端口）。
		authed.POST("/net/forward", h.RegisterPortForward)
		authed.DELETE("/net/forward/:port", h.UnregisterPortForward)

		// 统计。
		authed.GET("/dashboard/summary", h.DashboardSummary)

		// 审计日志。
		authed.GET("/audit/logs", h.ListAuditLogs)

		// 管理员专属。
		admin := authed.Group("", AdminRequired())
		{
			// VM 文件同步：宿主机把卷目录/构建上下文打包推送到引擎侧。
			admin.POST("/agent/upload", h.AgentUpload)
			admin.GET("/users", h.ListUsers)
			admin.POST("/users", h.CreateUser)
			admin.GET("/users/:id", h.GetUser)
			admin.PUT("/users/:id", h.UpdateUser)
			admin.DELETE("/users/:id", h.DeleteUser)
			admin.POST("/gc", h.RunGc)
			admin.GET("/gc/preview", h.PreviewGc)
			admin.GET("/storage/stats", h.StorageStats)
		}
	}
}

// HealthCheck 健康检查，用于 systemd / K8s 探针。
func (h *Handler) HealthCheck(c *gin.Context) {
	resp.Ok(c, gin.H{
		"status":  "ok",
		"version": "1.0.0",
	})
}

// Version 服务版本信息。
func (h *Handler) Version(c *gin.Context) {
	resp.Ok(c, gin.H{
		"name":         "xrepo",
		"version":      "1.0.0",
		"goVersion":    "1.24",
		"registryHost": h.services.Config.Server.RegistryHost,
	})
}

// Login 用户登录。
func (h *Handler) Login(c *gin.Context) {
	var req struct {
		Username string `json:"username" binding:"required"`
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}

	result, err := h.services.Auth.Login(c.Request.Context(), req.Username, req.Password, clientIp(c))
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, result)
}

// Profile 获取当前登录用户信息。
func (h *Handler) Profile(c *gin.Context) {
	user, err := h.services.User.Get(c.Request.Context(), ctxkit.UserId(c))
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, user)
}

// Logout 登出。当前实现为无状态令牌，前端丢弃即可；保留接口便于后续接入黑名单。
func (h *Handler) Logout(c *gin.Context) {
	resp.OkMsg(c, "已退出登录")
}

// ChangePassword 修改当前用户密码。
func (h *Handler) ChangePassword(c *gin.Context) {
	var req struct {
		OldPassword string `json:"oldPassword" binding:"required"`
		NewPassword string `json:"newPassword" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}

	if err := h.services.Auth.ChangePassword(c.Request.Context(),
		ctxkit.UserId(c), req.OldPassword, req.NewPassword); err != nil {
		respondError(c, err)
		return
	}
	resp.OkMsg(c, "密码修改成功")
}

// ListRepositories 分页查询仓库。
func (h *Handler) ListRepositories(c *gin.Context) {
	page, pageSize := parsePaging(c)
	keyword := c.Query("keyword")
	visibility := c.Query("visibility")

	repos, total, err := h.services.Repository.List(c.Request.Context(), keyword, visibility, page, pageSize)
	if err != nil {
		respondError(c, err)
		return
	}
	resp.OkPage(c, repos, total, page, pageSize)
}

// CreateRepository 创建仓库。
func (h *Handler) CreateRepository(c *gin.Context) {
	var req service.CreateRepositoryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}

	repo, err := h.services.Repository.Create(c.Request.Context(), req,
		ctxkit.Username(c), clientIp(c))
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, repo)
}

// repositoryNameOf 从通配路径参数中提取仓库名。
//
// 支持的路径形态：
//
//	/repositories/library/nginx                → library/nginx
//	/repositories/library/nginx/tags          → library/nginx
//	/repositories/library/nginx/tags/v1       → library/nginx
//
// 由于 gin 只支持一个通配段，标签名从路径尾部按 /tags/ 分隔提取。
func repositoryNameOf(c *gin.Context) (repository string, tag string) {
	raw := strings.Trim(c.Param("name"), "/")
	if raw == "" {
		return "", ""
	}
	if idx := strings.Index(raw, "/tags/"); idx >= 0 {
		return raw[:idx], raw[idx+len("/tags/"):]
	}
	if strings.HasSuffix(raw, "/tags") {
		return strings.TrimSuffix(raw, "/tags"), ""
	}
	return raw, ""
}

// RepositoryGetDispatch 分派仓库 GET 请求：路径含 /tags 时列出标签，否则返回仓库详情。
func (h *Handler) RepositoryGetDispatch(c *gin.Context) {
	_, tag := repositoryNameOf(c)
	raw := strings.Trim(c.Param("name"), "/")

	// /tags/<tag>/layers：镜像层清单（docker image history）。
	if strings.Contains(raw, "/layers") {
		h.DescribeImageLayers(c)
		return
	}
	if strings.Contains(raw, "/tags") {
		h.ListTags(c)
		return
	}
	_ = tag
	h.GetRepository(c)
}

// RepositoryDeleteDispatch 分派仓库 DELETE 请求：路径含 /tags 时删除标签，否则删除仓库。
func (h *Handler) RepositoryDeleteDispatch(c *gin.Context) {
	raw := strings.Trim(c.Param("name"), "/")
	if strings.Contains(raw, "/tags/") {
		h.DeleteTag(c)
		return
	}
	h.DeleteRepository(c)
}

// GetRepository 查询仓库详情。
func (h *Handler) GetRepository(c *gin.Context) {
	repository, _ := repositoryNameOf(c)
	repo, err := h.services.Repository.Get(c.Request.Context(), repository)
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, repo)
}

// UpdateRepository 更新仓库。
func (h *Handler) UpdateRepository(c *gin.Context) {
	var req service.UpdateRepositoryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}

	repository, _ := repositoryNameOf(c)
	repo, err := h.services.Repository.Update(c.Request.Context(), repository, req,
		ctxkit.Username(c), clientIp(c))
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, repo)
}

// DeleteRepository 删除仓库。
func (h *Handler) DeleteRepository(c *gin.Context) {
	repository, _ := repositoryNameOf(c)
	if err := h.services.Repository.Delete(c.Request.Context(), repository,
		ctxkit.Username(c), clientIp(c)); err != nil {
		respondError(c, err)
		return
	}
	resp.OkMsg(c, "仓库已删除")
}

// ListTags 查询仓库标签。
func (h *Handler) ListTags(c *gin.Context) {
	page, pageSize := parsePaging(c)
	repository, _ := repositoryNameOf(c)
	tags, total, err := h.services.Repository.ListTags(c.Request.Context(), repository, page, pageSize)
	if err != nil {
		respondError(c, err)
		return
	}
	resp.OkPage(c, tags, total, page, pageSize)
}

// DescribeImageLayers 查询镜像层清单（对标 docker image history）。
func (h *Handler) DescribeImageLayers(c *gin.Context) {
	repository, tail := repositoryNameOf(c)
	// tail 形如 "1.25/layers"，取 /layers 之前的部分作为标签。
	tag := strings.TrimSuffix(strings.Trim(tail, "/"), "/layers")
	if tag == "" {
		tag = "latest"
	}

	layers, err := h.services.Image.DescribeLayers(c.Request.Context(), repository, tag)
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, layers)
}

// DeleteTag 删除标签。
func (h *Handler) DeleteTag(c *gin.Context) {
	repository, tag := repositoryNameOf(c)
	if err := h.services.Repository.DeleteTag(c.Request.Context(),
		repository, tag, ctxkit.Username(c), clientIp(c)); err != nil {
		respondError(c, err)
		return
	}
	resp.OkMsg(c, "标签已删除")
}

// ImportImage 同步导入镜像归档（multipart/form-data）。
//
// 支持字段：
//   - file：归档文件（必填）；
//   - targetNamespace：目标命名空间；
//   - targetRepository：目标仓库名（单镜像场景）；
//   - targetTag：目标标签（单镜像场景）；
//   - overwrite：是否覆盖已存在标签。
func (h *Handler) ImportImage(c *gin.Context) {
	file, fileHeader, options, err := parseImportRequest(c)
	if err != nil {
		respondError(c, err)
		return
	}
	defer func() { _ = file.Close() }()

	result, err := h.services.Import.ImportFromReader(c.Request.Context(), file, options)
	if err != nil {
		respondError(c, err)
		return
	}
	logx.Info("镜像同步导入完成", "fileName", fileHeader.Filename,
		"operator", ctxkit.Username(c), "imported", result.ImportedCount)
	resp.Ok(c, result)
}

// ImportImageAsync 异步导入镜像归档，立即返回任务号。
func (h *Handler) ImportImageAsync(c *gin.Context) {
	file, fileHeader, options, err := parseImportRequest(c)
	if err != nil {
		respondError(c, err)
		return
	}
	defer func() { _ = file.Close() }()

	savedPath, err := h.services.Import.SaveUpload(file, fileHeader.Filename)
	if err != nil {
		respondError(c, err)
		return
	}

	task, err := h.services.Import.CreateTask(c.Request.Context(),
		fileHeader.Filename, savedPath, detectArchiveType(fileHeader.Filename), options)
	if err != nil {
		_ = os.Remove(savedPath)
		respondError(c, err)
		return
	}

	h.services.Import.RunTask(task.Id, options)
	resp.Ok(c, task)
}

// parseImportRequest 解析导入请求的表单与文件，返回文件流、文件头与选项。
func parseImportRequest(c *gin.Context) (multipart.File, *multipart.FileHeader, service.ImportOptions, error) {
	fileHeader, err := c.FormFile("file")
	if err != nil {
		return nil, nil, service.ImportOptions{}, errs.Newf(codes.ParamInvalid, "缺少上传文件字段 file")
	}
	if !isArchiveFile(fileHeader.Filename) {
		return nil, nil, service.ImportOptions{}, errs.Newf(codes.UnsupportedFormat,
			"不支持的文件类型 %s，请上传 .tar / .tar.gz / .tgz", filepath.Ext(fileHeader.Filename))
	}

	file, err := fileHeader.Open()
	if err != nil {
		return nil, nil, service.ImportOptions{}, errs.Newf(codes.StorageError, "读取上传文件失败：%v", err)
	}

	options := service.ImportOptions{
		TargetNamespace:  strings.TrimSpace(c.PostForm("targetNamespace")),
		TargetTag:        strings.TrimSpace(c.PostForm("targetTag")),
		TargetRepository: strings.TrimSpace(c.PostForm("targetRepository")),
		Overwrite:        c.PostForm("overwrite") == "true" || c.PostForm("overwrite") == "1",
		Operator:         ctxkit.Username(c),
		ClientIp:         clientIp(c),
	}
	return file, fileHeader, options, nil
}

// detectArchiveType 按文件名推断归档格式。
//
// 说明：真正的格式以内容探测为准（解析阶段完成），此处仅用于任务列表展示，
// 避免在列表中显示 "unknown" 造成误解。
func detectArchiveType(fileName string) string {
	lower := strings.ToLower(fileName)
	switch {
	case strings.Contains(lower, "xrepo"):
		return string(oci.FormatXrepoArchive)
	case strings.Contains(lower, "oci"):
		return string(oci.FormatOCILayout)
	default:
		return string(oci.FormatDockerArchive)
	}
}

// isArchiveFile 判断是否为本项目支持的归档扩展名。
func isArchiveFile(name string) bool {
	lower := strings.ToLower(name)
	for _, suffix := range []string{".tar", ".tar.gz", ".tgz"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

// ListImportTasks 查询导入任务列表。
func (h *Handler) ListImportTasks(c *gin.Context) {
	page, pageSize := parsePaging(c)
	tasks, total, err := h.services.Import.ListTasks(c.Request.Context(), c.Query("status"), page, pageSize)
	if err != nil {
		respondError(c, err)
		return
	}
	resp.OkPage(c, tasks, total, page, pageSize)
}

// GetImportTask 查询单个任务进度。
func (h *Handler) GetImportTask(c *gin.Context) {
	task, err := h.services.Import.GetTask(c.Request.Context(), c.Param("id"))
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, task)
}

// ExportImage 导出镜像并直接下载。
func (h *Handler) ExportImage(c *gin.Context) {
	repository := c.Query("repository")
	reference := c.DefaultQuery("reference", "latest")
	format := oci.ExportFormat(c.DefaultQuery("format", string(oci.ExportOCILayout)))

	fileName := exportFileName(repository, reference, format)
	if err := h.streamExport(c, service.ExportRequest{
		Repository: repository,
		Reference:  reference,
		Format:     format,
		Operator:   ctxkit.Username(c),
		ClientIp:   clientIp(c),
	}, fileName); err != nil {
		// 流式写出后无法回写 JSON，仅记录日志。
		logx.Error("导出镜像失败", err, "repository", repository, "reference", reference)
	}
}

// ExportImageToFile 导出镜像到服务端归档目录，返回下载路径。
func (h *Handler) ExportImageToFile(c *gin.Context) {
	var req struct {
		Repository string `json:"repository" binding:"required"`
		Reference  string `json:"reference"`
		Format     string `json:"format"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}
	if req.Reference == "" {
		req.Reference = "latest"
	}

	outputPath, size, err := h.services.Export.ExportToFile(c.Request.Context(), h.services.Image,
		service.ExportRequest{
			Repository: req.Repository,
			Reference:  req.Reference,
			Format:     oci.ExportFormat(req.Format),
			Operator:   ctxkit.Username(c),
			ClientIp:   clientIp(c),
		}, "")
	if err != nil {
		respondError(c, err)
		return
	}

	resp.Ok(c, gin.H{
		"filePath":  outputPath,
		"fileName":  filepath.Base(outputPath),
		"sizeBytes": size,
	})
}

// streamExport 以流式方式写出归档。
//
// 关键约束：HTTP 状态码在开始写响应体后就无法更改，因此必须**在写头之前**
// 完成所有可能失败的校验（镜像是否存在、格式是否支持）。否则客户端会收到
// 200 + 空文件，误以为导出成功——这正是此前的缺陷。
func (h *Handler) streamExport(c *gin.Context, req service.ExportRequest, fileName string) error {
	// 预检：确认镜像可解析、导出格式可用。失败时返回规范错误响应。
	if err := h.services.Export.PrecheckExport(c.Request.Context(), h.services.Image, req); err != nil {
		respondError(c, err)
		return nil
	}

	// 通过管道把导出结果直接写入响应，避免大镜像落盘。
	reader, writer := io.Pipe()
	errCh := make(chan error, 1)

	go func() {
		err := h.services.Export.ExportToWriter(c.Request.Context(), writer, h.services.Image, req)
		_ = writer.CloseWithError(err)
		errCh <- err
	}()

	c.Header("Content-Type", "application/x-tar")
	c.Header("Content-Disposition", "attachment; filename=\""+fileName+"\"")
	c.Status(http.StatusOK)

	if _, err := io.Copy(c.Writer, reader); err != nil {
		_ = reader.Close()
		<-errCh
		return err
	}
	_ = reader.Close()
	return <-errCh
}

// exportFileName 生成导出文件名。
func exportFileName(repository, reference string, format oci.ExportFormat) string {
	name := strings.ReplaceAll(repository, "/", "_")
	if reference == "" {
		reference = "latest"
	}
	return name + "-" + reference + "-" + string(format) + ".tar"
}

// ListArchives 列出服务端归档目录中的导出文件。
func (h *Handler) ListArchives(c *gin.Context) {
	items, err := h.services.Export.ListArchives()
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, items)
}

// DashboardSummary 首页概览统计。
func (h *Handler) DashboardSummary(c *gin.Context) {
	ctx := c.Request.Context()

	repoCount, err := h.services.Store.Repository.CountAll(ctx)
	if err != nil {
		respondError(c, errs.Wrap(codes.DatabaseError, err))
		return
	}
	userCount, err := h.services.Store.User.CountAll(ctx)
	if err != nil {
		respondError(c, errs.Wrap(codes.DatabaseError, err))
		return
	}
	stats, err := h.services.Store.Blob.Stats(ctx)
	if err != nil {
		respondError(c, errs.Wrap(codes.DatabaseError, err))
		return
	}

	resp.Ok(c, gin.H{
		"repositoryCount": repoCount,
		"userCount":       userCount,
		"blobCount":       stats.BlobCount,
		"layerCount":      stats.LayerCount,
		"totalBytes":      stats.TotalBytes,
		"registryHost":    h.services.Config.Server.RegistryHost,
	})
}

// ListAuditLogs 查询审计日志。
func (h *Handler) ListAuditLogs(c *gin.Context) {
	page, pageSize := parsePaging(c)
	logs, total, err := h.services.Audit.List(c.Request.Context(),
		c.Query("username"), c.Query("action"), c.Query("keyword"), page, pageSize)
	if err != nil {
		respondError(c, errs.Wrap(codes.DatabaseError, err))
		return
	}
	resp.OkPage(c, logs, total, page, pageSize)
}

// ListUsers 查询用户列表。
func (h *Handler) ListUsers(c *gin.Context) {
	page, pageSize := parsePaging(c)
	users, total, err := h.services.User.List(c.Request.Context(), c.Query("keyword"), page, pageSize)
	if err != nil {
		respondError(c, err)
		return
	}
	resp.OkPage(c, users, total, page, pageSize)
}

// CreateUser 创建用户。
func (h *Handler) CreateUser(c *gin.Context) {
	var req service.CreateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}

	user, err := h.services.User.Create(c.Request.Context(), req)
	if err != nil {
		respondError(c, err)
		return
	}
	h.services.Audit.Record(c.Request.Context(), service.AuditEntry{
		RequestId: ctxkit.RequestId(c), Username: ctxkit.Username(c),
		Action: "user.create", Resource: user.Username, ClientIp: clientIp(c),
	})
	resp.Ok(c, user)
}

// GetUser 查询单个用户。
func (h *Handler) GetUser(c *gin.Context) {
	user, err := h.services.User.Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, user)
}

// UpdateUser 更新用户。
func (h *Handler) UpdateUser(c *gin.Context) {
	var req service.UpdateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}

	user, err := h.services.User.Update(c.Request.Context(), c.Param("id"), req)
	if err != nil {
		respondError(c, err)
		return
	}
	h.services.Audit.Record(c.Request.Context(), service.AuditEntry{
		RequestId: ctxkit.RequestId(c), Username: ctxkit.Username(c),
		Action: "user.update", Resource: user.Username, ClientIp: clientIp(c),
	})
	resp.Ok(c, user)
}

// DeleteUser 删除用户。
func (h *Handler) DeleteUser(c *gin.Context) {
	if err := h.services.User.Delete(c.Request.Context(), ctxkit.UserId(c), c.Param("id")); err != nil {
		respondError(c, err)
		return
	}
	h.services.Audit.Record(c.Request.Context(), service.AuditEntry{
		RequestId: ctxkit.RequestId(c), Username: ctxkit.Username(c),
		Action: "user.delete", Resource: c.Param("id"), ClientIp: clientIp(c),
	})
	resp.OkMsg(c, "用户已删除")
}

// RunGc 执行垃圾回收。
func (h *Handler) RunGc(c *gin.Context) {
	var req struct {
		DryRun      *bool `json:"dryRun"`
		RetainHours int   `json:"retainHours"`
	}
	// 请求体可为空，此时按配置默认值执行。
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
			return
		}
	}

	dryRun := h.services.Config.Task.GcDryRun
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}

	result, err := h.services.Gc.Run(c.Request.Context(), service.GcOptions{
		DryRun:      dryRun,
		RetainHours: req.RetainHours,
		Operator:    ctxkit.Username(c),
		ClientIp:    clientIp(c),
	})
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, result)
}

// PreviewGc 预览可回收空间。
func (h *Handler) PreviewGc(c *gin.Context) {
	result, err := h.services.Gc.Preview(c.Request.Context())
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, result)
}

// StorageStats 存储占用统计。
func (h *Handler) StorageStats(c *gin.Context) {
	stats, err := h.services.Store.Blob.Stats(c.Request.Context())
	if err != nil {
		respondError(c, errs.Wrap(codes.DatabaseError, err))
		return
	}

	var diskTotal, diskFree int64
	if usage, err := diskUsage(h.services.Config.Storage.RootDir); err == nil {
		diskTotal, diskFree = usage.Total, usage.Free
	}

	resp.Ok(c, gin.H{
		"blobCount":  stats.BlobCount,
		"layerCount": stats.LayerCount,
		"totalBytes": stats.TotalBytes,
		"diskTotal":  diskTotal,
		"diskFree":   diskFree,
		"rootDir":    h.services.Config.Storage.RootDir,
	})
}

// DiskUsage 磁盘使用信息。
type DiskUsage struct {
	// Total 总容量（字节）。
	Total int64
	// Free 可用容量（字节）。
	Free int64
}

// diskUsage 通过 statfs 获取磁盘容量，由平台相关文件实现。
func diskUsage(path string) (*DiskUsage, error) {
	return statfs(path)
}

// 编译期确认 model 包被使用（页面模板与后续扩展会用到）。
var _ = model.RoleAdmin
var _ = config.Default
