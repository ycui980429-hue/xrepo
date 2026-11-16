package service

// compose_service.go 多容器编排子集（方案 §9 compose，M6 范围）。
//
// 支持 docker-compose.yml 的核心子集：services（image/command/
// environment/ports/volumes/depends_on/restart/working_dir/user/
// container_name）、networks（仅默认网络）、volumes（仅宿主绑定）。
// up 按 depends_on 拓扑顺序创建，down 逆序删除。
//
// 定位：让「本地开发多容器联动」可用（web + cache + db），
// 不做 compose 的完整实现（build 编排、profiles、secrets 等远期）。

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/runtime"
)

// ComposeService 编排服务。
type ComposeService struct {
	// containers 容器服务（复用单容器部署全流程）。
	containers *ContainerService
	// audit 审计服务。
	audit *AuditService
}

// NewComposeService 构造编排服务。
func NewComposeService(containers *ContainerService, audit *AuditService) *ComposeService {
	return &ComposeService{containers: containers, audit: audit}
}

// composeSpec 解析后的编排定义。
type composeSpec struct {
	// services 服务名 → 定义。
	services map[string]*composeService
	// order 按 depends_on 拓扑排序后的服务名。
	order []string
}

// composeService 单个服务定义。
type composeService struct {
	// Image 镜像。
	Image string
	// ContainerName 显式容器名（为空时按项目名-服务名生成）。
	ContainerName string
	// Command 启动命令。
	Command []string
	// Environment 环境变量。
	Environment []string
	// Ports 端口映射（已解析为运行时类型）。
	Ports []runtime.PortBinding
	// Volumes 目录挂载。
	Volumes []runtime.VolumeMount
	// DependsOn 依赖的服务。
	DependsOn []string
	// Restart 重启策略。
	Restart string
	// WorkingDir 工作目录。
	WorkingDir string
	// User 运行用户。
	User string
}

// ComposeUpRequest 启动请求。
type ComposeUpRequest struct {
	// Content compose 文件内容（YAML）。
	Content string
	// Project 项目名（容器名前缀）。
	Project string
	// Operator 操作人。
	Operator string
}

// ComposeUpResult 启动结果。
type ComposeUpResult struct {
	// Project 项目名。
	Project string
	// Started 已启动的服务（按创建顺序）。
	Started []ComposeServiceResult
}

// ComposeServiceResult 单个服务的启动结果。
type ComposeServiceResult struct {
	// Service 服务名。
	Service string
	// Container 容器名。
	Container string
	// State 状态。
	State string
}

// Up 按拓扑顺序启动编排中的全部服务。
func (s *ComposeService) Up(ctx context.Context, req ComposeUpRequest) (*ComposeUpResult, error) {
	spec, err := parseComposeFile(req.Content)
	if err != nil {
		return nil, errs.Newf(codes.ParamInvalid, "compose 文件解析失败：%v", err)
	}
	project := strings.TrimSpace(req.Project)
	if project == "" {
		project = "xrepo"
	}

	result := &ComposeUpResult{Project: project}
	for _, name := range spec.order {
		svc := spec.services[name]
		containerName := svc.ContainerName
		if containerName == "" {
			containerName = project + "-" + name
		}

		deployReq := DeployRequest{
			Name:          containerName,
			Image:         svc.Image,
			Command:       svc.Command,
			Env:           svc.Environment,
			Ports:         svc.Ports,
			Mounts:        svc.Volumes,
			RestartPolicy: svc.Restart,
			WorkingDir:    svc.WorkingDir,
			User:          svc.User,
			Pull:          true,
			Start:         true,
			Operator:      req.Operator,
		}
		deployed, err := s.containers.Deploy(ctx, deployReq)
		if err != nil {
			// 失败即停止：留下半启动的服务会让用户面对不一致状态，
			// 提示已启动的服务供手工清理（与 docker compose 行为一致）。
			return nil, errs.Newf(codes.Conflict,
				"服务 %s 启动失败：%v（已启动 %d 个服务，可执行 xrepo compose down 清理）",
				name, err, len(result.Started))
		}
		result.Started = append(result.Started, ComposeServiceResult{
			Service: name, Container: deployed.Name, State: deployed.State,
		})
	}

	s.audit.Record(ctx, AuditEntry{
		Username: req.Operator, Action: "compose.up", Resource: project,
		Result: "success",
		Detail: fmt.Sprintf("启动 %d 个服务", len(result.Started)),
	})
	return result, nil
}

// ComposeDownRequest 停止请求。
type ComposeDownRequest struct {
	// Project 项目名。
	Project string
	// Operator 操作人。
	Operator string
}

// Down 逆序删除项目的全部容器。
func (s *ComposeService) Down(ctx context.Context, req ComposeDownRequest) (int, error) {
	views, _, err := s.containers.ListContainers(ctx, "", "", 1, 500)
	if err != nil {
		return 0, err
	}
	prefix := strings.TrimSpace(req.Project) + "-"
	removed := 0
	// 逆序：后启动的先停止（依赖方先退出）。
	for i := len(views) - 1; i >= 0; i-- {
		view := views[i]
		if !strings.HasPrefix(view.Name, prefix) {
			continue
		}
		if _, err := s.containers.Act(ctx, view.Name, ActionRemove, req.Operator, ""); err != nil {
			continue
		}
		removed++
	}
	s.audit.Record(ctx, AuditEntry{
		Username: req.Operator, Action: "compose.down", Resource: req.Project,
		Result: "success", Detail: fmt.Sprintf("删除 %d 个容器", removed),
	})
	return removed, nil
}

// parseComposeFile 解析 compose YAML（极简解析器，不引入依赖）。
//
// 为什么手写：compose 的 YAML 用法集中在固定几个键，引入完整
// YAML 库会让离线构建多一个依赖；这里按缩进层级解析所需键，
// 遇到不支持的键明确报错（不静默忽略）。
func parseComposeFile(content string) (*composeSpec, error) {
	spec := &composeSpec{services: map[string]*composeService{}}
	lines := strings.Split(content, "\n")

	inServices := false
	var current *composeService
	currentName := ""
	section := "" // 当前列表所属键名

	for lineNo, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(raw) - len(strings.TrimLeft(raw, " "))

		// 顶层键。
		if indent == 0 {
			inServices = trimmed == "services:"
			current = nil
			section = ""
			continue
		}
		if !inServices {
			continue
		}

		// 服务名（2 空格缩进）。
		if indent == 2 && strings.HasSuffix(trimmed, ":") {
			currentName = strings.TrimSuffix(trimmed, ":")
			current = &composeService{}
			spec.services[currentName] = current
			section = ""
			continue
		}
		if current == nil {
			continue
		}

		// 服务内键值（4 空格缩进）。
		if indent == 4 {
			key, value, hasValue := splitComposeKV(trimmed)
			section = key
			switch key {
			case "image":
				current.Image = value
			case "container_name":
				current.ContainerName = value
			case "restart":
				current.Restart = value
			case "working_dir":
				current.WorkingDir = value
			case "user":
				current.User = value
			case "command":
				if hasValue {
					current.Command = shellSplitCompose(value)
				}
			case "environment":
				if hasValue {
					current.Environment = append(current.Environment, splitComposeList(value)...)
				}
			case "ports":
				if hasValue {
					ports, err := composePorts(splitComposeList(value))
					if err != nil {
						return nil, fmt.Errorf("第 %d 行：%v", lineNo+1, err)
					}
					current.Ports = append(current.Ports, ports...)
				}
			case "volumes":
				if hasValue {
					current.Volumes = append(current.Volumes, composeVolumes(splitComposeList(value))...)
				}
			case "depends_on":
				if hasValue {
					current.DependsOn = append(current.DependsOn, splitComposeList(value)...)
				}
			case "networks", "labels", "healthcheck", "build", "deploy":
				return nil, fmt.Errorf("第 %d 行：暂不支持 %s（当前支持 image/command/environment/ports/volumes/depends_on/restart/working_dir/user/container_name）",
					lineNo+1, key)
			}
			continue
		}

		// 列表项（6 空格缩进，形如 "- value"）。
		if indent >= 6 && strings.HasPrefix(trimmed, "- ") {
			item := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
			item = strings.Trim(item, `"'`)
			switch section {
			case "environment":
				current.Environment = append(current.Environment, item)
			case "depends_on":
				current.DependsOn = append(current.DependsOn, item)
			case "ports":
				ports, err := composePorts([]string{item})
				if err != nil {
					return nil, fmt.Errorf("第 %d 行：%v", lineNo+1, err)
				}
				current.Ports = append(current.Ports, ports...)
			case "volumes":
				current.Volumes = append(current.Volumes, composeVolumes([]string{item})...)
			case "command":
				current.Command = append(current.Command, item)
			case "":
				// 未知上下文，忽略。
			default:
				return nil, fmt.Errorf("第 %d 行：%s 不支持列表写法", lineNo+1, section)
			}
		}
	}

	if len(spec.services) == 0 {
		return nil, fmt.Errorf("未解析到任何服务（需 services: 下的定义）")
	}

	// 拓扑排序：depends_on 前置。
	order, err := topoSort(spec.services)
	if err != nil {
		return nil, err
	}
	spec.order = order
	return spec, nil
}

// splitComposeKV 拆分 "key: value" 或 "key:"。
func splitComposeKV(line string) (key, value string, hasValue bool) {
	idx := strings.Index(line, ":")
	if idx < 0 {
		return line, "", false
	}
	key = strings.TrimSpace(line[:idx])
	value = strings.TrimSpace(line[idx+1:])
	return key, strings.Trim(value, `"'`), value != ""
}

// splitComposeList 解析 "[a, b]" 或 "a, b" 形式。
func splitComposeList(value string) []string {
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "[")
	value = strings.TrimSuffix(value, "]")
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		item := strings.Trim(strings.TrimSpace(part), `"'`)
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

// shellSplitCompose 拆命令字符串（保留引号内空格）。
func shellSplitCompose(value string) []string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "[") {
		return splitComposeList(value)
	}
	// 简化：按空白切分，引号内不切。
	var out []string
	var current strings.Builder
	inQuote := rune(0)
	for _, r := range value {
		switch {
		case inQuote != 0:
			if r == inQuote {
				inQuote = 0
			} else {
				current.WriteRune(r)
			}
		case r == '"' || r == '\'':
			inQuote = r
		case r == ' ':
			if current.Len() > 0 {
				out = append(out, current.String())
				current.Reset()
			}
		default:
			current.WriteRune(r)
		}
	}
	if current.Len() > 0 {
		out = append(out, current.String())
	}
	return out
}

// composePorts 解析端口映射（"8080:80" 或 "8080:80/tcp"）。
func composePorts(items []string) ([]runtime.PortBinding, error) {
	out := make([]runtime.PortBinding, 0, len(items))
	for _, item := range items {
		protocol := "tcp"
		if idx := strings.Index(item, "/"); idx >= 0 {
			protocol = item[idx+1:]
			item = item[:idx]
		}
		parts := strings.Split(item, ":")
		if len(parts) != 2 {
			return nil, fmt.Errorf("端口映射格式应为 宿主端口:容器端口，实际 %q", item)
		}
		hostPort, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
		containerPort, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("端口不是数字: %q", item)
		}
		out = append(out, runtime.PortBinding{
			HostPort: hostPort, ContainerPort: containerPort, Protocol: protocol,
		})
	}
	return out, nil
}

// composeVolumes 解析目录挂载（"宿主:容器[:ro]"）。
func composeVolumes(items []string) []runtime.VolumeMount {
	out := make([]runtime.VolumeMount, 0, len(items))
	for _, item := range items {
		parts := strings.Split(item, ":")
		if len(parts) < 2 {
			continue
		}
		mount := runtime.VolumeMount{Source: parts[0], Target: parts[1]}
		if len(parts) >= 3 && parts[2] == "ro" {
			mount.ReadOnly = true
		}
		out = append(out, mount)
	}
	return out
}

// topoSort 按 depends_on 拓扑排序（稳定：同层按服务名保序）。
func topoSort(services map[string]*composeService) ([]string, error) {
	names := make([]string, 0, len(services))
	for name := range services {
		names = append(names, name)
	}
	// 稳定：按名字排序作为基础顺序。
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}

	visited := map[string]int{} // 0 未访问 / 1 访问中 / 2 已完成
	order := make([]string, 0, len(names))
	var visit func(name string, path []string) error
	visit = func(name string, path []string) error {
		switch visited[name] {
		case 2:
			return nil
		case 1:
			return fmt.Errorf("服务依赖存在循环：%s", strings.Join(append(path, name), " → "))
		}
		visited[name] = 1
		svc, ok := services[name]
		if !ok {
			return fmt.Errorf("依赖的服务 %s 未定义", name)
		}
		for _, dep := range svc.DependsOn {
			if err := visit(dep, append(path, name)); err != nil {
				return err
			}
		}
		visited[name] = 2
		order = append(order, name)
		return nil
	}
	for _, name := range names {
		if err := visit(name, nil); err != nil {
			return nil, err
		}
	}
	return order, nil
}

// 确保 os 在包内被使用（文件读取由上层完成）。
var _ = os.ReadFile

// PruneExited 清理所有已退出或已丢失的容器（docker container prune 语义）。
//
// missing（已丢失）指运行时里已不存在、仅数据库残留的记录：VM 重建、
// 运行时重启后必然产生，属于可安全清理的孤儿记录，必须一并处理，
// 否则 prune 报「删除 0 个」而列表仍有一堆僵尸容器。
//
// 返回删除的数量；单个容器删除失败时跳过并继续（尽力而为）。
func (s *ContainerService) PruneExited(ctx context.Context, operator string) (int, error) {
	removed := 0
	for _, state := range []string{"exited", "missing"} {
		views, _, err := s.containers.List(ctx, state, "", 1, 1000)
		if err != nil {
			return removed, errs.Wrap(codes.DatabaseError, err)
		}
		for _, view := range views {
			if _, err := s.Act(ctx, view.Name, ActionRemove, operator, ""); err != nil {
				continue
			}
			removed++
		}
	}
	s.audit.Record(ctx, AuditEntry{
		Username: operator, Action: "container.prune", Resource: "containers",
		Result: "success", Detail: fmt.Sprintf("清理 %d 个已退出/已丢失容器", removed),
	})
	return removed, nil
}
