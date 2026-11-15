package service

import (
	"net"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/runtime"
	"github.com/xrepo/xrepo/internal/store"
)

// ContainerService 容器部署服务。
//
// 职责：
//   - 把「镜像 + 资源限制 + 端口」的部署意图翻译为运行时请求；
//   - 维护部署记录，并把运行时状态同步回数据库；
//   - 所有变更操作写入审计。
type ContainerService struct {
	// cfg 配置。
	cfg *config.Config
	// driver 运行时驱动，为 nil 表示未启用容器能力。
	driver runtime.Driver
	// containers 容器记录仓储。
	containers *store.ContainerStore
	// repos 仓库服务，用于校验镜像归属。
	repos *RepositoryService
	// images 镜像服务，用于解析标签。
	images *ImageService
	// audit 审计服务。
	audit *AuditService
	// vmAgents VM 引擎注册表（macOS 内嵌虚拟机回连）。
	vmAgents *VMAgentRegistry
}

// NewContainerService 创建容器服务。
func NewContainerService(cfg *config.Config, driver runtime.Driver, st *store.Store,
	repos *RepositoryService, images *ImageService, audit *AuditService) *ContainerService {
	return &ContainerService{
		cfg:        cfg,
		driver:     driver,
		containers: st.Container,
		repos:      repos,
		images:     images,
		audit:      audit,
		vmAgents:   NewVMAgentRegistry(),
	}
}

// Enabled 判断是否启用容器能力。
func (s *ContainerService) Enabled() bool {
	return s.driver != nil
}

// Driver 返回运行时驱动，供 API 层探测能力。
func (s *ContainerService) Driver() runtime.Driver {
	return s.driver
}

// requireDriver 校验运行时可用，不可用时返回明确错误。
func (s *ContainerService) requireDriver() error {
	if s.driver == nil {
		return errs.Newf(codes.Forbidden,
			"容器功能未启用：请在配置中设置 runtime.driver=docker 并确保宿主机运行 docker 或 podman")
	}
	return nil
}

// DeployRequest 部署容器请求参数。
type DeployRequest struct {
	// Name 容器名，为空时由镜像名自动生成。
	Name string `json:"name"`
	// Image 镜像引用，如 library/nginx:1.25；可带 registry 前缀。
	Image string `json:"image"`
	// Command 覆盖启动命令。
	Command []string `json:"command"`
	// Entrypoint 覆盖入口点。
	Entrypoint []string `json:"entrypoint"`
	// Env 环境变量，格式 KEY=VALUE。
	Env []string `json:"env"`
	// Ports 端口映射。
	Ports []runtime.PortBinding `json:"ports"`
	// Mounts 目录挂载。
	Mounts []runtime.VolumeMount `json:"mounts"`
	// CpuLimit CPU 上限（核数），0 表示不限制。
	CpuLimit float64 `json:"cpuLimit"`
	// MemoryLimitMb 内存上限（MB），0 表示不限制。
	MemoryLimitMb int64 `json:"memoryLimitMb"`
	// DiskLimitMb 可写层上限（MB），0 表示不限制。
	DiskLimitMb int64 `json:"diskLimitMb"`
	// PidsLimit 进程数上限，0 表示不限制。
	PidsLimit int64 `json:"pidsLimit"`
	// RestartPolicy 重启策略。
	RestartPolicy string `json:"restartPolicy"`
	// NetworkMode 网络模式。
	NetworkMode string `json:"networkMode"`
	// WorkingDir 工作目录。
	WorkingDir string `json:"workingDir"`
	// User 运行用户。
	User string `json:"user"`
	// AutoRemove 退出后自动删除。
	AutoRemove bool `json:"autoRemove"`
	// Pull 部署前是否拉取镜像（从本仓库拉取）。
	Pull bool `json:"pull"`
	// Start 创建后是否立即启动，默认 true（由 handler 设置）。
	Start bool `json:"start"`
	// Operator 操作人。
	Operator string `json:"-"`
	// ClientIp 客户端 IP。
	ClientIp string `json:"-"`
}

// DeployResult 部署结果。
type DeployResult struct {
	// Id 记录主键。
	Id string `json:"id"`
	// Name 容器名。
	Name string `json:"name"`
	// RuntimeId 运行时容器 ID。
	RuntimeId string `json:"runtimeId"`
	// Image 实际使用的镜像引用。
	Image string `json:"image"`
	// State 部署后状态。
	State string `json:"state"`
	// Limits 生效的资源限制。
	Limits runtime.ResourceLimits `json:"limits"`
	// Ports 端口映射。
	Ports []runtime.PortBinding `json:"ports"`
	// PulledImage 是否执行了镜像拉取。
	PulledImage bool `json:"pulledImage"`
}

// Deploy 部署并启动容器。
//
// 流程：
//  1. 校验参数并规范化镜像引用（自动补本仓库 registry 前缀）；
//  2. 可选：从本仓库拉取镜像到运行时；
//  3. 创建容器并记录部署意图；
//  4. 启动容器（除非显式要求不启动）；
//  5. 写审计。
//
// 失败处理：任一步失败都会清理已创建的运行时资源，避免留下孤儿容器。
func (s *ContainerService) Deploy(ctx context.Context, req DeployRequest) (*DeployResult, error) {
	if err := s.requireDriver(); err != nil {
		return nil, err
	}

	imageRef, err := s.resolveImageRef(req.Image, req.Pull)
	if err != nil {
		return nil, err
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = generateContainerName(req.Image)
	}
	if err := validateContainerName(name); err != nil {
		return nil, err
	}

	// 容器名必须全局唯一：既查记录表也查运行时，避免外部已存在的同名容器冲突。
	existing, err := s.containers.GetByName(ctx, name)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	if existing != nil && existing.State == runtime.StateExited {
		// 已退出的同名记录直接让路（docker 需要先 rm，这里自动完成，
		// 避免失败部署留下的僵尸记录把名字占死）。
		_ = s.containers.Delete(ctx, existing.Id)
		existing = nil
	}
	if existing != nil && existing.State != runtime.StateExited {
		// 非退出状态的记录可能是陈旧的（部署中断、服务重启后 VM 重建）：
		// 向运行时核实，容器确实不存在时删除残留记录。
		if _, inspectErr := s.driver.InspectContainer(ctx, existing.RuntimeId); inspectErr != nil {
			_ = s.containers.Delete(ctx, existing.Id)
			existing = nil
		}
	}
	if existing != nil && existing.State != runtime.StateExited && existing.State != "missing" {
		return nil, errs.Newf(codes.Conflict, "容器名 %s 已被占用（当前状态 %s）", name, existing.Status)
	}

	if max := s.cfg.Runtime.MaxContainers; max > 0 {
		total, err := s.containers.CountAll(ctx)
		if err != nil {
			return nil, errs.Wrap(codes.DatabaseError, err)
		}
		if int(total) >= max {
			return nil, errs.Newf(codes.Conflict,
				"已达容器数量上限 %d，请先删除不用的容器或调整 runtime.maxContainers", max)
		}
	}

	result := &DeployResult{Image: imageRef, Name: name}

	// 拉取镜像：从本仓库拉取时带上凭证，确保私有仓库可用。
	if req.Pull {
		token := ""
		if user := s.cfg.Auth.AdminUsername; user != "" {
			// 使用管理员凭证拉取：本仓库内部调用，不经过用户令牌。
			token = runtime.BuildRegistryAuthHeader(
				s.cfg.Auth.AdminUsername, s.cfg.Auth.AdminPassword, s.cfg.Server.RegistryHost)
		}
		pullCtx, cancel := context.WithTimeout(ctx, s.cfg.RuntimePullTimeout())
		_, pullErr := s.driver.PullImage(pullCtx, imageRef, token)
		cancel()
		if pullErr != nil {
			return nil, errs.Wrapf(codes.StorageError, pullErr, "拉取镜像 %s 失败", imageRef)
		}
		result.PulledImage = true
	}

	limits := s.buildLimits(req)

	// 参数校验在调用运行时前完成，确保越界参数返回 400 而不是 500。
	if err := validateDeployRequest(req, limits); err != nil {
		return nil, err
	}

	spec := runtime.ContainerSpec{
		Name:          name,
		Image:         imageRef,
		Command:       req.Command,
		Entrypoint:    req.Entrypoint,
		Env:           req.Env,
		Ports:         req.Ports,
		Mounts:        req.Mounts,
		Limits:        limits,
		RestartPolicy: orDefaultValue(req.RestartPolicy, s.cfg.Runtime.DefaultRestartPolicy),
		NetworkMode:   orDefaultValue(req.NetworkMode, "bridge"),
		Labels: map[string]string{
			// 标记容器由 xrepo 管理，便于外部工具识别与筛选。
			"io.xrepo.managed":  "true",
			"io.xrepo.operator": req.Operator,
			"io.xrepo.image":    imageRef,
		},
		WorkingDir: req.WorkingDir,
		User:       req.User,
		AutoRemove: req.AutoRemove,
	}

	runtimeId, err := s.driver.CreateContainer(ctx, spec)
	if err != nil {
		return nil, s.translateRuntimeError(err, "创建容器")
	}

	// 记录部署意图。写入失败时要清理刚创建的容器，避免孤儿资源。
	record := &model.Container{
		Id:            newEntityId(),
		Name:          name,
		RuntimeId:     runtimeId,
		Image:         imageRef,
		Repository:    repositoryOfImage(req.Image),
		Tag:           tagOfImage(req.Image),
		State:         runtime.StateCreated,
		Status:        "已创建（未启动）",
		CpuLimit:      limits.CpuLimit,
		MemoryLimitMb: limits.MemoryLimitMb,
		DiskLimitMb:   limits.DiskLimitMb,
		PidsLimit:     limits.PidsLimit,
		PortsJson:     marshalJson(req.Ports),
		MountsJson:    marshalJson(req.Mounts),
		EnvJson:       marshalJson(req.Env),
		CommandJson:   marshalJson(req.Command),
		RestartPolicy: spec.RestartPolicy,
		NetworkMode:   spec.NetworkMode,
		AutoRemove:    req.AutoRemove,
		Operator:      req.Operator,
	}
	if err := s.containers.Create(ctx, record); err != nil {
		_ = s.driver.RemoveContainer(context.Background(), runtimeId, true)
		return nil, errs.Wrap(codes.DatabaseError, err)
	}

	result.Id = record.Id
	result.RuntimeId = runtimeId
	result.Limits = limits
	result.Ports = req.Ports
	result.State = record.State

	if !req.Start {
		s.recordAudit(ctx, req, "container.create", name, model.AuditSuccess, "仅创建未启动")
		return result, nil
	}

	if err := s.driver.StartContainer(ctx, runtimeId); err != nil {
		// 启动失败时保留记录但标记失败状态，便于用户排查后重试。
		_ = s.containers.UpdateState(ctx, record.Id, runtime.StateExited, "启动失败")
		s.recordAudit(ctx, req, "container.create", name, model.AuditFailure, err.Error())
		return nil, s.translateRuntimeError(err, "启动容器")
	}

	info, inspectErr := s.driver.InspectContainer(ctx, runtimeId)
	if inspectErr == nil {
		_ = s.containers.UpdateState(ctx, record.Id, info.State, info.Status)
		result.State = info.State
	} else {
		_ = s.containers.UpdateState(ctx, record.Id, runtime.StateRunning, "运行中")
		result.State = runtime.StateRunning
	}

	// 发布端口：支持端口发布的运行时（VM 驱动）把宿主监听接到容器。
	// 发布失败返回错误——端口冲突时用户需要明确知道，而不是
	// 「部署成功但端口不通」。
	if publisher, ok := s.driver.(interface {
		PublishPort(hostPort, containerPort int) error
	}); ok {
		for _, p := range req.Ports {
			hostPort := p.HostPort
			if hostPort == 0 {
				// 自动分配：临时绑定取可用端口（存在极小竞态窗口，可接受）。
				if listener, listenErr := net.Listen("tcp", "127.0.0.1:0"); listenErr == nil {
					hostPort = listener.Addr().(*net.TCPAddr).Port
					_ = listener.Close()
				}
			}
			if err := publisher.PublishPort(hostPort, p.ContainerPort); err != nil {
				return nil, errs.Wrapf(codes.Conflict, err, "发布端口 %d:%d 失败", hostPort, p.ContainerPort)
			}
			result.Ports = append(result.Ports, runtime.PortBinding{
				HostPort: hostPort, ContainerPort: p.ContainerPort, Protocol: p.Protocol,
			})
		}
	}

	s.recordAudit(ctx, req, "container.deploy", name, model.AuditSuccess,
		fmt.Sprintf("镜像 %s，CPU %.2f 核，内存 %d MB，磁盘 %d MB",
			imageRef, limits.CpuLimit, limits.MemoryLimitMb, limits.DiskLimitMb))
	return result, nil
}

// validateDeployRequest 校验部署参数，把运行时侧的校验前置到服务层，
// 使非法参数直接返回 400（ParamInvalid）而不是 500。
func validateDeployRequest(req DeployRequest, limits runtime.ResourceLimits) error {
	if strings.TrimSpace(req.Image) == "" {
		return errs.Newf(codes.ParamInvalid, "镜像不能为空")
	}
	if limits.CpuLimit < 0 {
		return errs.Newf(codes.ParamInvalid, "CPU 限制不能为负数")
	}
	if limits.MemoryLimitMb < 0 {
		return errs.Newf(codes.ParamInvalid, "内存限制不能为负数")
	}
	if limits.DiskLimitMb < 0 {
		return errs.Newf(codes.ParamInvalid, "磁盘限制不能为负数")
	}
	// 内存下限 6MB：低于该值时容器内的运行时无法启动。
	if limits.MemoryLimitMb > 0 && limits.MemoryLimitMb < 6 {
		return errs.Newf(codes.ParamInvalid, "内存限制不能低于 6 MB，当前为 %d MB", limits.MemoryLimitMb)
	}
	// 磁盘下限 10MB：低于该值时连基础临时文件都不够。
	if limits.DiskLimitMb > 0 && limits.DiskLimitMb < 10 {
		return errs.Newf(codes.ParamInvalid, "磁盘限制不能低于 10 MB，当前为 %d MB", limits.DiskLimitMb)
	}

	seen := make(map[string]bool, len(req.Ports))
	for _, binding := range req.Ports {
		if binding.ContainerPort <= 0 || binding.ContainerPort > 65535 {
			return errs.Newf(codes.ParamInvalid,
				"容器端口 %d 超出范围（1-65535）", binding.ContainerPort)
		}
		if binding.HostPort < 0 || binding.HostPort > 65535 {
			return errs.Newf(codes.ParamInvalid,
				"宿主机端口 %d 超出范围（1-65535）", binding.HostPort)
		}
		protocol := strings.ToLower(orDefaultValue(binding.Protocol, "tcp"))
		if protocol != "tcp" && protocol != "udp" {
			return errs.Newf(codes.ParamInvalid, "端口协议仅支持 tcp 或 udp，当前为 %s", binding.Protocol)
		}
		key := fmt.Sprintf("%d/%s", binding.ContainerPort, protocol)
		if seen[key] {
			return errs.Newf(codes.ParamInvalid, "容器端口 %s 重复声明", key)
		}
		seen[key] = true
	}

	for _, mount := range req.Mounts {
		if strings.TrimSpace(mount.Source) == "" {
			return errs.Newf(codes.ParamInvalid, "挂载源不能为空")
		}
		if strings.TrimSpace(mount.Target) == "" {
			return errs.Newf(codes.ParamInvalid, "挂载目标不能为空")
		}
		if !strings.HasPrefix(mount.Target, "/") {
			return errs.Newf(codes.ParamInvalid, "挂载目标必须是绝对路径: %s", mount.Target)
		}
	}
	return nil
}

// buildLimits 合并请求参数与配置默认值。
func (s *ContainerService) buildLimits(req DeployRequest) runtime.ResourceLimits {
	limits := runtime.ResourceLimits{
		CpuLimit:      req.CpuLimit,
		MemoryLimitMb: req.MemoryLimitMb,
		DiskLimitMb:   req.DiskLimitMb,
		PidsLimit:     req.PidsLimit,
	}
	// 未指定时使用配置默认值，便于运维统一管控。
	if limits.CpuLimit == 0 {
		limits.CpuLimit = s.cfg.Runtime.DefaultCpuLimit
	}
	if limits.MemoryLimitMb == 0 {
		limits.MemoryLimitMb = int64(s.cfg.Runtime.DefaultMemoryLimitMb)
	}
	return limits
}

// resolveImageRef 规范化镜像引用。
//
// 规则：用户传入的引用若不带 registry 前缀，自动拼上本仓库地址，
// 保证容器从本仓库拉取而不是回源到 Docker Hub（信创内网通常不可达）。
func (s *ContainerService) resolveImageRef(image string, needPull bool) (string, error) {
	trimmed := strings.TrimSpace(image)
	if trimmed == "" {
		return "", errs.Newf(codes.ParamInvalid, "镜像不能为空")
	}

	// docker 语义：官方镜像短名（不含斜杠）自动归一到 library/ 下，
	// 如 alpine:3.19 → library/alpine:3.19。存储层 normalizeRepositoryName
	// 对单段仓库名执行同样规则，两侧保持一致才能在 Registry API 中命中。
	if !strings.Contains(trimmed, "/") {
		trimmed = "library/" + trimmed
	}

	registryHost := s.cfg.Server.RegistryHost
	// 已带 registry 前缀时保持原样。
	//
	// docker 语义：只有「斜杠前的第一段」含 . 或 : 才视为 registry
	// （如 127.0.0.1:23567/library/alpine、localhost/foo）。
	// 纯镜像名 alpine:3.19 里的冒号是标签分隔符，不是 registry 端口，
	// 不能据此误判，否则短名永远解析不到本仓库。
	var hasRegistry bool
	if idx := strings.Index(trimmed, "/"); idx > 0 {
		firstSegment := trimmed[:idx]
		hasRegistry = strings.ContainsAny(firstSegment, ".:") || firstSegment == "localhost"
	}

	fullRef := trimmed
	if !hasRegistry {
		fullRef = registryHost + "/" + trimmed
	}

	// 拉取前校验镜像在本仓库中存在，避免运行时给出晦涩的远程拉取错误。
	//
	// 注意：校验条件是「最终引用指向本仓库」，而不是「用户输入带前缀」。
	// 用户输入 library/nginx:1.25 时虽然不带前缀，但补全后仍指向本仓库，
	// 必须同样校验，否则会放过不存在的镜像。
	if needPull && strings.HasPrefix(fullRef, registryHost+"/") {
		repository := repositoryOfImage(fullRef)
		tag := tagOfImage(fullRef)
		if repository != "" {
			if _, _, resolveErr := s.images.ResolveDigest(context.Background(), repository, tag); resolveErr != nil {
				return "", errs.Newf(codes.NotFound,
					"本仓库中不存在镜像 %s:%s，请先执行 xrepo import 或 xrepo pull", repository, tag)
			}
		}
	}
	return fullRef, nil
}

// ListContainers 查询容器列表，合并运行时实时状态。
func (s *ContainerService) ListContainers(ctx context.Context, state, keyword string,
	page, pageSize int) ([]*ContainerView, int64, error) {

	page, pageSize = normalizePaging(page, pageSize)
	records, total, err := s.containers.List(ctx, state, keyword, page, pageSize)
	if err != nil {
		return nil, 0, errs.Wrap(codes.DatabaseError, err)
	}

	// 运行时状态为权威来源，逐个刷新（分页后数量有限，可接受）。
	views := make([]*ContainerView, 0, len(records))
	for _, record := range records {
		views = append(views, s.toView(ctx, record))
	}
	return views, total, nil
}

// ContainerView 容器列表视图，合并记录与运行时状态。
type ContainerView struct {
	// Id 记录主键。
	Id string `json:"id"`
	// Name 容器名。
	Name string `json:"name"`
	// RuntimeId 运行时容器 ID。
	RuntimeId string `json:"runtimeId"`
	// Image 镜像引用。
	Image string `json:"image"`
	// Repository 来源仓库。
	Repository string `json:"repository"`
	// Tag 来源标签。
	Tag string `json:"tag"`
	// State 运行时状态。
	State string `json:"state"`
	// StateLabel 状态中文标签。
	StateLabel string `json:"stateLabel"`
	// Status 人类可读状态。
	Status string `json:"status"`
	// Limits 资源限制。
	Limits runtime.ResourceLimits `json:"limits"`
	// Ports 端口映射。
	Ports []runtime.PortBinding `json:"ports"`
	// RestartPolicy 重启策略。
	RestartPolicy string `json:"restartPolicy"`
	// Command 启动命令（JSON 数组字符串）。
	Command string `json:"command"`
	// NetworkMode 网络模式。
	NetworkMode string `json:"networkMode"`
	// Operator 部署人。
	Operator string `json:"operator"`
	// CreatedAt 部署时间。
	CreatedAt time.Time `json:"createdAt"`
	// StartedAt 启动时间。
	StartedAt time.Time `json:"startedAt,omitempty"`
	// ExitCode 退出码。
	ExitCode int `json:"exitCode"`
	// Missing 运行时中已不存在该容器。
	Missing bool `json:"missing"`
}

// toView 把记录与运行时状态合并为视图。
func (s *ContainerService) toView(ctx context.Context, record *model.Container) *ContainerView {
	view := &ContainerView{
		Id:            record.Id,
		Name:          record.Name,
		RuntimeId:     record.RuntimeId,
		Image:         record.Image,
		Repository:    record.Repository,
		Tag:           record.Tag,
		State:         record.State,
		StateLabel:    stateLabel(record.State),
		Status:        record.Status,
		RestartPolicy: record.RestartPolicy,
		Command:     record.CommandJson,
		NetworkMode: record.NetworkMode,
		Operator:      record.Operator,
		CreatedAt:     record.CreatedAt,
		Limits: runtime.ResourceLimits{
			CpuLimit:      record.CpuLimit,
			MemoryLimitMb: record.MemoryLimitMb,
			DiskLimitMb:   record.DiskLimitMb,
			PidsLimit:     record.PidsLimit,
		},
		Ports: unmarshalPorts(record.PortsJson),
	}

	if s.driver == nil || record.RuntimeId == "" {
		view.Missing = s.driver != nil
		return view
	}

	info, err := s.driver.InspectContainer(ctx, record.RuntimeId)
	if err != nil {
		// 运行时中已不存在（被外部删除）：保留记录并标记，供用户清理。
		view.Missing = true
		view.State = "missing"
		view.StateLabel = "已丢失"
		view.Status = "运行时中不存在该容器（可能已被外部删除）"
		return view
	}

	view.State = info.State
	view.StateLabel = stateLabel(info.State)
	view.Status = info.Status
	view.StartedAt = info.StartedAt
	view.ExitCode = info.ExitCode
	// 运行时返回的端口为实际生效值，优先采用。
	if len(info.Ports) > 0 {
		view.Ports = info.Ports
	}
	// 异步回写状态，失败不影响查询结果。
	if record.State != info.State {
		_ = s.containers.UpdateState(ctx, record.Id, info.State, info.Status)
	}
	return view
}

// GetContainer 查询单个容器。
func (s *ContainerService) GetContainer(ctx context.Context, name string) (*ContainerView, error) {
	record, err := s.containers.GetByName(ctx, name)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	if record == nil {
		return nil, errs.Newf(codes.NotFound, "容器 %s 不存在", name)
	}
	return s.toView(ctx, record), nil
}

// ContainerAction 容器操作类型。
type ContainerAction string

const (
	// ActionStart 启动。
	ActionStart ContainerAction = "start"
	// ActionStop 停止。
	ActionStop ContainerAction = "stop"
	// ActionRestart 重启。
	ActionRestart ContainerAction = "restart"
	// ActionPause 暂停。
	ActionPause ContainerAction = "pause"
	// ActionUnpause 恢复。
	ActionUnpause ContainerAction = "unpause"
	// ActionRemove 删除。
	ActionRemove ContainerAction = "remove"
)

// Act 对容器执行操作。
//
// 说明：为默认容器一律先查记录，确保只操作 xrepo 管理的容器，
// 避免误删宿主机上其他业务容器。
func (s *ContainerService) Act(ctx context.Context, name string, action ContainerAction,
	operator, clientIp string) (*ContainerView, error) {

	if err := s.requireDriver(); err != nil {
		return nil, err
	}

	record, err := s.containers.GetByName(ctx, name)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	if record == nil {
		return nil, errs.Newf(codes.NotFound, "容器 %s 不存在或不受 xrepo 管理", name)
	}
	if record.RuntimeId == "" {
		return nil, errs.Newf(codes.Conflict, "容器 %s 缺少运行时 ID，请删除后重新部署", name)
	}

	auditAction := "container." + string(action)
	switch action {
	case ActionStart:
		err = s.driver.StartContainer(ctx, record.RuntimeId)
	case ActionStop:
		err = s.driver.StopContainer(ctx, record.RuntimeId, 10)
	case ActionRestart:
		err = s.driver.RestartContainer(ctx, record.RuntimeId, 10)
	case ActionPause:
		err = s.driver.PauseContainer(ctx, record.RuntimeId)
	case ActionUnpause:
		err = s.driver.UnpauseContainer(ctx, record.RuntimeId)
	case ActionRemove:
		err = s.driver.RemoveContainer(ctx, record.RuntimeId, true)
		// 撤销端口发布（失败不阻塞删除：监听随进程退出自然释放）。
		if publisher, ok := s.driver.(interface {
			UnpublishPort(hostPort int)
		}); ok {
			for _, p := range decodePortsJson(record.PortsJson) {
				publisher.UnpublishPort(p.HostPort)
			}
		}
	default:
		return nil, errs.Newf(codes.ParamInvalid, "不支持的操作: %s", action)
	}

	if err != nil {
		s.audit.Record(ctx, AuditEntry{
			Username: operator, Action: auditAction, Resource: name,
			Result: model.AuditFailure, Detail: err.Error(), ClientIp: clientIp,
		})
		return nil, s.translateRuntimeError(err, string(action))
	}

	// 删除操作同时清理记录。
	if action == ActionRemove {
		if err := s.containers.Delete(ctx, record.Id); err != nil {
			return nil, errs.Wrap(codes.DatabaseError, err)
		}
		s.audit.Record(ctx, AuditEntry{
			Username: operator, Action: auditAction, Resource: name,
			Result: model.AuditSuccess, ClientIp: clientIp,
		})
		return &ContainerView{
			Id: record.Id, Name: name, State: "removed", StateLabel: "已删除", Missing: true,
		}, nil
	}

	// 其它操作同步最新状态：重新读取记录，避免使用操作前的旧状态。
	refreshed, err := s.containers.GetByName(ctx, name)
	if err != nil || refreshed == nil {
		refreshed = record
	}
	view := s.toView(ctx, refreshed)
	s.audit.Record(ctx, AuditEntry{
		Username: operator, Action: auditAction, Resource: name,
		Result: model.AuditSuccess, ClientIp: clientIp,
	})
	return view, nil
}

// ContainerLogs 读取容器日志。
func (s *ContainerService) ContainerLogs(ctx context.Context, name string,
	options runtime.LogOptions) ([]byte, error) {

	if err := s.requireDriver(); err != nil {
		return nil, err
	}

	record, err := s.containers.GetByName(ctx, name)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	if record == nil {
		return nil, errs.Newf(codes.NotFound, "容器 %s 不存在", name)
	}
	if record.RuntimeId == "" {
		return nil, errs.Newf(codes.Conflict, "容器 %s 缺少运行时 ID", name)
	}

	content, err := s.driver.ContainerLogs(ctx, record.RuntimeId, options)
	if err != nil {
		return nil, s.translateRuntimeError(err, "读取日志")
	}
	return content, nil
}

// ContainerStats 读取容器资源占用。
func (s *ContainerService) ContainerStats(ctx context.Context, name string) (*runtime.ContainerStats, error) {
	if err := s.requireDriver(); err != nil {
		return nil, err
	}

	record, err := s.containers.GetByName(ctx, name)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	if record == nil {
		return nil, errs.Newf(codes.NotFound, "容器 %s 不存在", name)
	}
	if record.RuntimeId == "" {
		return nil, errs.Newf(codes.Conflict, "容器 %s 缺少运行时 ID", name)
	}

	stats, err := s.driver.Stats(ctx, record.RuntimeId)
	if err != nil {
		return nil, s.translateRuntimeError(err, "读取资源占用")
	}
	return stats, nil
}

// RuntimeInfo 返回运行时环境信息与能力探测结果。
func (s *ContainerService) RuntimeInfo(ctx context.Context) (*runtime.RuntimeInfo, error) {
	if s.driver == nil {
		return &runtime.RuntimeInfo{
			Driver:        "none",
			DiskLimitHint: "容器功能未启用（runtime.driver=none）",
		}, nil
	}

	info, err := s.driver.Info(ctx)
	if err != nil {
		// 运行时连不上不是「接口错误」而是「能力不可用」：
		// 返回可展示的降级信息，让界面能明确提示用户去启动 docker，
		// 而不是抛 500 让前端只看到一片空白。
		return &runtime.RuntimeInfo{
			Driver:             s.driver.Name(),
			DiskLimitHint:      "容器运行时不可用：" + err.Error() + "。请确认宿主机已启动 docker 或 podman 服务。",
			DiskLimitSupported: false,
		}, nil
	}
	return info, nil
}

// translateRuntimeError 把运行时错误转换为业务错误。
func (s *ContainerService) translateRuntimeError(err error, action string) error {
	switch {
	case errorsIs(err, runtime.ErrNotAvailable):
		return errs.Wrapf(codes.StorageError, err,
			"容器运行时不可用，请确认宿主机 docker 或 podman 服务已启动，并检查 runtime.endpoint 配置")
	case errorsIs(err, runtime.ErrNotFound):
		return errs.Wrapf(codes.NotFound, err, "%s失败：容器不存在", action)
	case errorsIs(err, runtime.ErrNameConflict):
		return errs.Wrapf(codes.Conflict, err, "%s失败：容器名冲突", action)
	case errorsIs(err, runtime.ErrDiskLimitUnsupported):
		// 磁盘配额失败需要明确告知原因与解决办法，否则用户只看到「创建失败」无从下手。
		return errs.Newf(codes.UnsupportedFormat,
			"%s失败：宿主机不支持限制容器磁盘。%s。可改用 --disk 0 取消磁盘限制，"+
				"或将宿主机存储改为 overlay2 + xfs（挂载选项 prjquota）", action, diskLimitHintOf(err))
	case errorsIs(err, runtime.ErrImageNotFound):
		return errs.Wrapf(codes.NotFound, err, "%s失败：镜像不存在", action)
	default:
		return errs.Wrapf(codes.StorageError, err, "%s失败", action)
	}
}

// diskLimitHintOf 提取磁盘配额不支持的原始原因。
func diskLimitHintOf(err error) string {
	text := err.Error()
	// 驱动错误形如 "当前存储驱动不支持限制容器磁盘: <原因>"，取冒号后的原因。
	if idx := strings.LastIndex(text, "："); idx >= 0 && idx+len("：") < len(text) {
		return text[idx+len("："):]
	}
	if idx := strings.LastIndex(text, ": "); idx >= 0 && idx+len(": ") < len(text) {
		return text[idx+len(": "):]
	}
	return "原因未知"
}

// recordAudit 记录容器操作审计。
func (s *ContainerService) recordAudit(ctx context.Context, req DeployRequest,
	action, resource, result, detail string) {
	s.audit.Record(ctx, AuditEntry{
		Username: req.Operator, Action: action, Resource: resource,
		Result: result, Detail: detail, ClientIp: req.ClientIp,
	})
}

// SyncStates 同步全部容器状态，由后台任务周期调用。
//
// 作用：容器可能被外部停止或删除，数据库状态会滞后；
// 定期同步保证列表与统计准确。
func (s *ContainerService) SyncStates(ctx context.Context) (int, error) {
	if s.driver == nil {
		return 0, nil
	}

	records, err := s.containers.ListAll(ctx)
	if err != nil {
		return 0, errs.Wrap(codes.DatabaseError, err)
	}

	updated := 0
	for _, record := range records {
		if record.RuntimeId == "" {
			continue
		}
		info, err := s.driver.InspectContainer(ctx, record.RuntimeId)
		if err != nil {
			if errorsIs(err, runtime.ErrNotFound) && record.State != "missing" {
				_ = s.containers.UpdateState(ctx, record.Id, "missing", "运行时中不存在该容器")
				updated++
			}
			continue
		}
		if info.State != record.State {
			_ = s.containers.UpdateState(ctx, record.Id, info.State, info.Status)
			updated++
		}
	}
	return updated, nil
}

// 辅助函数。

// stateLabel 状态中文标签。
func stateLabel(state string) string {
	switch state {
	case runtime.StateRunning:
		return "运行中"
	case runtime.StateExited:
		return "已退出"
	case runtime.StatePaused:
		return "已暂停"
	case runtime.StateCreated:
		return "已创建"
	case runtime.StateRestarting:
		return "重启中"
	case runtime.StateDead:
		return "已失效"
	case "missing":
		return "已丢失"
	default:
		return state
	}
}

// validateContainerName 校验容器名合法性。
//
// 规则与 Docker 一致：字母数字开头，可含 _ . -，长度 2~63。
func validateContainerName(name string) error {
	if len(name) < 2 {
		return errs.Newf(codes.ParamInvalid, "容器名至少 2 个字符")
	}
	if len(name) > 63 {
		return errs.Newf(codes.ParamInvalid, "容器名不能超过 63 个字符")
	}
	for i, ch := range name {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9':
		case ch == '_' || ch == '.' || ch == '-':
			if i == 0 {
				return errs.Newf(codes.ParamInvalid, "容器名不能以 %c 开头", ch)
			}
		default:
			return errs.Newf(codes.ParamInvalid,
				"容器名含非法字符 %q，仅允许字母、数字与 _ . -", ch)
		}
	}
	return nil
}

// generateContainerName 由镜像名生成容器名，形如 nginx-1-25-a1b2c3。
func generateContainerName(image string) string {
	base := image
	if idx := strings.LastIndex(base, "/"); idx >= 0 {
		base = base[idx+1:]
	}
	base = strings.NewReplacer(":", "-", ".", "-", "_", "-").Replace(base)

	// 追加随机后缀，避免重复部署时名字冲突。
	return base + "-" + fmt.Sprintf("%06x", time.Now().UnixNano()%0xffffff)
}

// repositoryOfImage 从镜像引用提取仓库名。
//
// 处理要点：
//   - 去除 @摘要 与 :标签；
//   - 剥离首段 registry 前缀（含端口或域名），
//     使 127.0.0.1:9090/library/nginx 归一为 library/nginx，
//     与 xrepo 内部仓库命名保持一致。
func repositoryOfImage(image string) string {
	trimmed := strings.TrimSpace(image)
	if idx := strings.Index(trimmed, "@"); idx >= 0 {
		trimmed = trimmed[:idx]
	}

	// 剥离标签：最后一个冒号在最后一个斜杠之后才是标签分隔符。
	lastSlash := strings.LastIndex(trimmed, "/")
	lastColon := strings.LastIndex(trimmed, ":")
	if lastColon > lastSlash && lastColon >= 0 {
		trimmed = trimmed[:lastColon]
	}

	// 剥离 registry 前缀：首段含 . 或 : 或等于 localhost。
	if idx := strings.Index(trimmed, "/"); idx > 0 {
		first := trimmed[:idx]
		if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
			trimmed = trimmed[idx+1:]
		}
	}
	return trimmed
}

// tagOfImage 从镜像引用提取标签，缺省为 latest。
func tagOfImage(image string) string {
	trimmed := strings.TrimSpace(image)
	if idx := strings.Index(trimmed, "@"); idx >= 0 {
		return trimmed[idx+1:]
	}
	lastSlash := strings.LastIndex(trimmed, "/")
	lastColon := strings.LastIndex(trimmed, ":")
	if lastColon > lastSlash && lastColon >= 0 {
		return trimmed[lastColon+1:]
	}
	return "latest"
}

// splitImageRef 从完整引用中拆出仓库名与标签，并去掉 registry 前缀。
func splitImageRef(image, registryHost string) (repository, tag string, err error) {
	trimmed := strings.TrimSpace(image)
	// 去掉本仓库地址前缀。
	trimmed = strings.TrimPrefix(trimmed, registryHost+"/")

	repository = repositoryOfImage(trimmed)
	tag = tagOfImage(trimmed)
	if repository == "" {
		return "", "", fmt.Errorf("镜像引用不合法: %s", image)
	}
	return repository, tag, nil
}

// marshalJson 序列化为 JSON 字符串，失败时返回空数组字面量。
func marshalJson(value any) string {
	if value == nil {
		return ""
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(raw)
}

// unmarshalPorts 反序列化端口列表。
func unmarshalPorts(raw string) []runtime.PortBinding {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	ports := make([]runtime.PortBinding, 0, 4)
	if err := json.Unmarshal([]byte(raw), &ports); err != nil {
		return nil
	}
	return ports
}

// orDefaultValue 返回非空值或默认值。
func orDefaultValue(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// errorsIs 判断错误链中是否包含目标错误，等价于 errors.Is 的简写。
func errorsIs(err, target error) bool {
	return errors.Is(err, target)
}

// RegisterVMAgent 注册 VM 引擎的回连信息。
//
// 场景：macOS 内嵌虚拟机内的引擎启动后向宿主机通告。
// 注册表保存在内存中（单 VM 模型），供 VM 驱动代理容器操作时查询。
func (c *ContainerService) RegisterVMAgent(ip string, port, enginePid int) {
	c.vmAgents.Register(ip, port, enginePid)
}

// VMAgent 返回最新的 VM 引擎信息，不存在时返回 nil。
func (c *ContainerService) VMAgent() *VMAgent {
	return c.vmAgents.Latest()
}

// decodePortsJson 解析容器的端口映射 JSON（撤销发布用）。
func decodePortsJson(raw string) []runtime.PortBinding {
	if raw == "" {
		return nil
	}
	var ports []runtime.PortBinding
	if err := json.Unmarshal([]byte(raw), &ports); err != nil {
		return nil
	}
	return ports
}
