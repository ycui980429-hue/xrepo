package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/runtime"
)

// fakeEngine 最小化的 Docker Engine API 模拟服务，用于容器编排的集成测试。
type fakeEngine struct {
	// mu 保护并发访问。
	mu sync.Mutex
	// containers 容器表。
	containers map[string]*fakeContainer
	// seq 容器 ID 序号。
	seq int
	// lastCreate 最近一次创建请求体，供断言资源限制。
	lastCreate map[string]any
	// createCount 创建请求次数。
	createCount int
	// driver 存储驱动，影响磁盘配额判定。
	driver string
	// backingFs 后端文件系统。
	backingFs string
	// removed 已删除的容器 ID 集合，用于验证清理。
	removed []string
	// requestPaths 记录的请求路径，便于排障。
	requestPaths []string
}

// fakeContainer 模拟容器。
type fakeContainer struct {
	Id       string
	Name     string
	Image    string
	State    string
	ExitCode int
	Payload  map[string]any
	Started  time.Time
	Finished time.Time
}

// newFakeEngine 创建模拟服务。
func newFakeEngine(t *testing.T) (*fakeEngine, *httptest.Server) {
	t.Helper()

	engine := &fakeEngine{
		containers: make(map[string]*fakeContainer),
		driver:     "overlay2",
		backingFs:  "xfs",
	}

	server := httptest.NewServer(http.HandlerFunc(engine.handle))
	t.Cleanup(server.Close)
	return engine, server
}

// handle 路由分发。
func (e *fakeEngine) handle(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	e.requestPaths = append(e.requestPaths, r.Method+" "+r.URL.Path)
	e.mu.Unlock()

	path := strings.TrimPrefix(r.URL.Path, "/v1.43")

	switch {
	case path == "/_ping":
		_, _ = w.Write([]byte("OK"))
	case path == "/info":
		e.handleInfo(w)
	case path == "/images/create":
		e.handleImagePull(w)
	case strings.HasPrefix(path, "/images/"):
		e.handleImageInspect(w)
	case path == "/containers/create":
		e.handleCreate(w, r)
	case path == "/containers/json":
		e.handleList(w)
	case strings.HasPrefix(path, "/containers/"):
		e.handleContainer(w, r, strings.TrimPrefix(path, "/containers/"))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// handleInfo 返回运行时信息。
func (e *fakeEngine) handleInfo(w http.ResponseWriter) {
	e.mu.Lock()
	driver, backingFs := e.driver, e.backingFs
	e.mu.Unlock()

	_ = json.NewEncoder(w).Encode(map[string]any{
		"ServerVersion":   "24.0.7",
		"ApiVersion":      "1.43",
		"OperatingSystem": "Kylin V10",
		"Architecture":    "aarch64",
		"NCPU":            8,
		"MemTotal":        int64(16777216000),
		"Driver":          driver,
		"CgroupVersion":   "2",
		"DriverStatus":    [][]string{{"Backing Filesystem", backingFs}},
	})
}

// handleImagePull 模拟镜像拉取（流式状态）。
func (e *fakeEngine) handleImagePull(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	encoder := json.NewEncoder(w)
	_ = encoder.Encode(map[string]string{"status": "Pulling"})
	_ = encoder.Encode(map[string]string{"status": "Downloaded"})
}

// handleImageInspect 模拟镜像查询。
func (e *fakeEngine) handleImageInspect(w http.ResponseWriter) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"Id":       "sha256:" + strings.Repeat("a", 64),
		"RepoTags": []string{"test:latest"},
		"Size":     12345,
		"Created":  time.Now().UTC().Format(time.RFC3339Nano),
	})
}

// handleCreate 模拟创建容器。
func (e *fakeEngine) handleCreate(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	payload := map[string]any{}
	_ = json.Unmarshal(body, &payload)

	name := r.URL.Query().Get("name")
	image, _ := payload["Image"].(string)

	e.mu.Lock()
	defer e.mu.Unlock()

	for _, existing := range e.containers {
		if existing.Name == name {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"message": "Conflict. The container name \"" + name + "\" is already in use",
			})
			return
		}
	}

	e.seq++
	id := "cid" + strconv.Itoa(1000+e.seq)
	e.containers[id] = &fakeContainer{
		Id: id, Name: name, Image: image, State: runtime.StateCreated, Payload: payload,
	}
	e.lastCreate = payload
	e.createCount++

	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]string{"Id": id})
}

// handleList 模拟容器列表。
func (e *fakeEngine) handleList(w http.ResponseWriter) {
	e.mu.Lock()
	defer e.mu.Unlock()

	items := make([]map[string]any, 0, len(e.containers))
	for _, container := range e.containers {
		items = append(items, map[string]any{
			"Id": container.Id, "Names": []string{"/" + container.Name},
			"Image": container.Image, "State": container.State,
			"Status": container.State, "Created": time.Now().Unix(),
		})
	}
	_ = json.NewEncoder(w).Encode(items)
}

// handleContainer 处理容器维度的操作。
func (e *fakeEngine) handleContainer(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.SplitN(rest, "/", 2)
	id := parts[0]
	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}
	// Engine 的 inspect 路径为 /containers/{id}/json，需归一化为无动作。
	if action == "json" {
		action = ""
	}

	e.mu.Lock()
	container, exists := e.containers[id]
	e.mu.Unlock()

	if !exists {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such container: " + id})
		return
	}

	switch action {
	case "":
		if r.Method == http.MethodDelete {
			e.mu.Lock()
			delete(e.containers, id)
			e.removed = append(e.removed, id)
			e.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		e.inspect(w, container)
	case "start":
		e.mu.Lock()
		container.State = runtime.StateRunning
		container.Started = time.Now().UTC()
		e.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "stop":
		e.mu.Lock()
		container.State = runtime.StateExited
		container.ExitCode = 0
		container.Finished = time.Now().UTC()
		e.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "restart":
		e.mu.Lock()
		container.State = runtime.StateRunning
		e.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "pause":
		e.mu.Lock()
		container.State = runtime.StatePaused
		e.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "unpause":
		e.mu.Lock()
		container.State = runtime.StateRunning
		e.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "logs":
		w.Header().Set("Content-Type", "application/vnd.docker.multiplexed-stream")
		for _, line := range []string{"ready to accept connections", "server started"} {
			_, _ = w.Write([]byte{1, 0, 0, 0, 0, 0, 0, byte(len(line))})
			_, _ = w.Write([]byte(line))
		}
	case "stats":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"cpu_stats": map[string]any{
				"cpu_usage":        map[string]any{"total_usage": 2000000000, "percpu_usage": []int{1, 2}},
				"system_cpu_usage": 10000000000, "online_cpus": 2,
			},
			"precpu_stats": map[string]any{
				"cpu_usage":        map[string]any{"total_usage": 1000000000},
				"system_cpu_usage": 5000000000,
			},
			"memory_stats": map[string]any{
				"usage": 104857600, "limit": 536870912,
				"stats": map[string]any{"inactive_file": 10485760},
			},
			"pids_stats": map[string]any{"current": 7},
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// inspect 输出容器详情。
func (e *fakeEngine) inspect(w http.ResponseWriter, container *fakeContainer) {
	started := "0001-01-01T00:00:00Z"
	if !container.Started.IsZero() {
		started = container.Started.Format(time.RFC3339Nano)
	}
	finished := "0001-01-01T00:00:00Z"
	if !container.Finished.IsZero() {
		finished = container.Finished.Format(time.RFC3339Nano)
	}
	hostConfig, _ := container.Payload["HostConfig"].(map[string]any)

	_ = json.NewEncoder(w).Encode(map[string]any{
		"Id":      container.Id,
		"Name":    "/" + container.Name,
		"Created": time.Now().UTC().Format(time.RFC3339Nano),
		"State": map[string]any{
			"Status": container.State, "Running": container.State == runtime.StateRunning,
			"ExitCode": container.ExitCode, "StartedAt": started, "FinishedAt": finished,
		},
		"Image": "sha256:img",
		"Config": map[string]any{
			"Image": container.Image, "Labels": map[string]any{},
		},
		"HostConfig":      hostConfig,
		"NetworkSettings": map[string]any{"Ports": map[string]any{}},
	})
}

// newContainerTestEnv 构造带假运行时的测试环境。
func newContainerTestEnv(t *testing.T) (*Container, *fakeEngine) {
	t.Helper()

	engine, server := newFakeEngine(t)

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Database.Path = filepath.Join(dir, "xrepo.db")
	cfg.Storage.RootDir = filepath.Join(dir, "storage")
	cfg.Storage.TempDir = filepath.Join(dir, "storage", "tmp")
	cfg.Storage.ArchiveDir = filepath.Join(dir, "storage", "archive")
	cfg.Auth.JwtSecret = "0123456789abcdef0123456789abcdef"
	cfg.Auth.AdminUsername = "admin"
	cfg.Auth.AdminPassword = "Xrepo@123456"
	// 运行时指向假服务。
	cfg.Runtime.Driver = "docker"
	cfg.Runtime.Endpoint = server.URL
	cfg.Runtime.AllowDiskLimit = true
	cfg.Server.RegistryHost = "127.0.0.1:9090"

	if err := cfg.Validate(); err != nil {
		t.Fatalf("配置校验失败: %v", err)
	}

	container, err := NewContainer(context.Background(), cfg)
	if err != nil {
		t.Fatalf("创建服务容器失败: %v", err)
	}
	t.Cleanup(func() { _ = container.Close() })
	return container, engine
}

// TestDeployContainerWithLimits 验证部署容器时资源限制正确下发。
func TestDeployContainerWithLimits(t *testing.T) {
	container, engine := newContainerTestEnv(t)
	ctx := context.Background()

	result, err := container.Container.Deploy(ctx, DeployRequest{
		Name:          "web-01",
		Image:         "library/nginx:1.25",
		CpuLimit:      2,
		MemoryLimitMb: 1024,
		DiskLimitMb:   2048,
		PidsLimit:     200,
		Ports: []runtime.PortBinding{
			{ContainerPort: 80, HostPort: 8080, Protocol: "tcp"},
		},
		RestartPolicy: "unless-stopped",
		Operator:      "admin",
		ClientIp:      "127.0.0.1",
		Start:         true,
	})
	if err != nil {
		t.Fatalf("部署失败: %v", err)
	}

	if result.State != runtime.StateRunning {
		t.Fatalf("部署后应运行中，实际 %s", result.State)
	}
	// 镜像应自动补上本仓库地址前缀。
	if !strings.HasPrefix(result.Image, "127.0.0.1:9090/") {
		t.Fatalf("镜像引用应带本仓库前缀: %s", result.Image)
	}

	// 断言下发给运行时的资源限制。
	hostConfig, _ := engine.lastCreate["HostConfig"].(map[string]any)
	if hostConfig["NanoCpus"].(float64) != 2e9 {
		t.Fatalf("CPU 限制错误: %v", hostConfig["NanoCpus"])
	}
	if hostConfig["Memory"].(float64) != 1024*1024*1024 {
		t.Fatalf("内存限制错误: %v", hostConfig["Memory"])
	}
	storageOpt, _ := hostConfig["StorageOpt"].(map[string]any)
	if storageOpt["size"] != "2G" {
		t.Fatalf("磁盘限制错误: %v", storageOpt)
	}
	if hostConfig["PidsLimit"].(float64) != 200 {
		t.Fatalf("PID 限制错误: %v", hostConfig["PidsLimit"])
	}
	portBindings, _ := hostConfig["PortBindings"].(map[string]any)
	if _, ok := portBindings["80/tcp"]; !ok {
		t.Fatalf("端口映射缺失: %v", portBindings)
	}
	restartPolicy, _ := hostConfig["RestartPolicy"].(map[string]any)
	if restartPolicy["Name"] != "unless-stopped" {
		t.Fatalf("重启策略错误: %v", restartPolicy)
	}

	// 记录必须落库。
	record, err := container.Store.Container.GetByName(ctx, "web-01")
	if err != nil || record == nil {
		t.Fatalf("容器记录未落库: %v", err)
	}
	if record.CpuLimit != 2 || record.MemoryLimitMb != 1024 || record.DiskLimitMb != 2048 {
		t.Fatalf("记录中的资源限制错误: %+v", record)
	}
	// 仓库名应归一化为 xrepo 内部命名（剥离 registry 前缀），便于按仓库统计。
	if record.Repository != "library/nginx" {
		t.Fatalf("仓库名应归一化为 library/nginx，实际 %s", record.Repository)
	}
	if record.Tag != "1.25" {
		t.Fatalf("标签解析错误: %s", record.Tag)
	}
}

// TestDeployContainerWithoutStart 验证仅创建不启动。
func TestDeployContainerWithoutStart(t *testing.T) {
	container, engine := newContainerTestEnv(t)
	ctx := context.Background()

	result, err := container.Container.Deploy(ctx, DeployRequest{
		Name: "created-only", Image: "library/redis:7", Start: false, Operator: "admin",
	})
	if err != nil {
		t.Fatalf("部署失败: %v", err)
	}
	if result.State != runtime.StateCreated {
		t.Fatalf("应保持已创建状态，实际 %s", result.State)
	}

	record, _ := container.Store.Container.GetByName(ctx, "created-only")
	if record.State != runtime.StateCreated {
		t.Fatalf("记录状态错误: %s", record.State)
	}
	_ = engine
}

// TestDeployContainerRejectsDuplicateName 验证容器名冲突。
func TestDeployContainerRejectsDuplicateName(t *testing.T) {
	container, _ := newContainerTestEnv(t)
	ctx := context.Background()

	req := DeployRequest{Name: "dup-name", Image: "library/nginx:1.25", Operator: "admin"}
	if _, err := container.Container.Deploy(ctx, req); err != nil {
		t.Fatalf("首次部署失败: %v", err)
	}
	if _, err := container.Container.Deploy(ctx, req); err == nil {
		t.Fatal("重名部署应失败")
	}
}

// TestDeployContainerRejectsInvalidName 验证容器名校验。
func TestDeployContainerRejectsInvalidName(t *testing.T) {
	container, _ := newContainerTestEnv(t)
	ctx := context.Background()

	for _, name := range []string{"a", "-bad", "has space", "中文名", strings.Repeat("x", 64)} {
		if _, err := container.Container.Deploy(ctx, DeployRequest{
			Name: name, Image: "library/nginx:1.25", Operator: "admin",
		}); err == nil {
			t.Fatalf("非法容器名应被拒绝: %q", name)
		}
	}
}

// TestDeployContainerDiskLimitUnsupported 验证存储驱动不支持时报错并清理。
func TestDeployContainerDiskLimitUnsupported(t *testing.T) {
	container, engine := newContainerTestEnv(t)
	ctx := context.Background()

	// 切换为 ext4 后端，磁盘配额不可用。
	engine.mu.Lock()
	engine.backingFs = "extfs"
	engine.mu.Unlock()

	_, err := container.Container.Deploy(ctx, DeployRequest{
		Name: "no-quota", Image: "library/nginx:1.25",
		DiskLimitMb: 1024, Operator: "admin",
	})
	if err == nil {
		t.Fatal("不支持磁盘配额时应报错")
	}
	if !strings.Contains(err.Error(), "xfs") {
		t.Fatalf("错误应提示改用 xfs，实际: %v", err)
	}
	// 未创建成功时不应留下记录。
	record, _ := container.Store.Container.GetByName(ctx, "no-quota")
	if record != nil {
		t.Fatal("创建失败不应留下部署记录")
	}
}

// TestContainerLifecycle 验证启停删全流程与状态同步。
func TestContainerLifecycle(t *testing.T) {
	container, engine := newContainerTestEnv(t)
	ctx := context.Background()

	if _, err := container.Container.Deploy(ctx, DeployRequest{
		Name: "lifecycle", Image: "library/nginx:1.25", Operator: "admin", Start: true,
	}); err != nil {
		t.Fatalf("部署失败: %v", err)
	}

	// 停止。
	view, err := container.Container.Act(ctx, "lifecycle", ActionStop, "admin", "127.0.0.1")
	if err != nil {
		t.Fatalf("停止失败: %v", err)
	}
	if view.State != runtime.StateExited {
		t.Fatalf("停止后状态错误: %s（状态标签 %s，缺失标记 %v，运行时 ID %s）",
			view.State, view.StateLabel, view.Missing, view.RuntimeId)
	}

	// 启动。
	view, err = container.Container.Act(ctx, "lifecycle", ActionStart, "admin", "127.0.0.1")
	if err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	if view.State != runtime.StateRunning {
		t.Fatalf("启动后状态错误: %s", view.State)
	}

	// 暂停与恢复。
	if _, err := container.Container.Act(ctx, "lifecycle", ActionPause, "admin", ""); err != nil {
		t.Fatalf("暂停失败: %v", err)
	}
	if _, err := container.Container.Act(ctx, "lifecycle", ActionUnpause, "admin", ""); err != nil {
		t.Fatalf("恢复失败: %v", err)
	}

	// 删除：应从运行时与记录中同时移除。
	if _, err := container.Container.Act(ctx, "lifecycle", ActionRemove, "admin", ""); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if len(engine.removed) != 1 {
		t.Fatalf("运行时应收到删除请求，实际 %d 次", len(engine.removed))
	}
	if record, _ := container.Store.Container.GetByName(ctx, "lifecycle"); record != nil {
		t.Fatal("删除后记录应清除")
	}
}

// TestContainerActRejectsUnmanaged 验证只操作 xrepo 管理的容器。
func TestContainerActRejectsUnmanaged(t *testing.T) {
	container, _ := newContainerTestEnv(t)
	ctx := context.Background()

	_, err := container.Container.Act(ctx, "not-managed", ActionRemove, "admin", "")
	if err == nil {
		t.Fatal("未受管理的容器不应被操作")
	}
	if !strings.Contains(err.Error(), "不存在或不受") {
		t.Fatalf("错误信息应说明未受管理: %v", err)
	}
}

// TestContainerLogsAndStats 验证日志与资源占用。
func TestContainerLogsAndStats(t *testing.T) {
	container, _ := newContainerTestEnv(t)
	ctx := context.Background()

	if _, err := container.Container.Deploy(ctx, DeployRequest{
		Name: "logs-test", Image: "library/nginx:1.25", Operator: "admin", Start: true,
	}); err != nil {
		t.Fatalf("部署失败: %v", err)
	}

	content, err := container.Container.ContainerLogs(ctx, "logs-test", runtime.LogOptions{Tail: 100})
	if err != nil {
		t.Fatalf("读取日志失败: %v", err)
	}
	// 帧头必须被剥离，输出应可直接阅读。
	if !strings.Contains(string(content), "ready to accept connections") {
		t.Fatalf("日志内容错误: %q", string(content))
	}
	if strings.Contains(string(content), "\x01\x00\x00\x00") {
		t.Fatal("日志帧头未被剥离")
	}

	stats, err := container.Container.ContainerStats(ctx, "logs-test")
	if err != nil {
		t.Fatalf("读取统计失败: %v", err)
	}
	if stats.CpuPercent < 39.9 || stats.CpuPercent > 40.1 {
		t.Fatalf("CPU 使用率错误: %v", stats.CpuPercent)
	}
	// 内存应扣除 page cache。
	if stats.MemoryUsageBytes != 94371840 {
		t.Fatalf("内存用量错误: %d", stats.MemoryUsageBytes)
	}
}

// TestListContainersMergesRuntimeState 验证列表合并运行时状态。
func TestListContainersMergesRuntimeState(t *testing.T) {
	container, _ := newContainerTestEnv(t)
	ctx := context.Background()

	if _, err := container.Container.Deploy(ctx, DeployRequest{
		Name: "list-a", Image: "library/nginx:1.25", Operator: "admin", Start: true,
	}); err != nil {
		t.Fatalf("部署失败: %v", err)
	}
	if _, err := container.Container.Deploy(ctx, DeployRequest{
		Name: "list-b", Image: "library/redis:7", Operator: "admin", Start: false,
	}); err != nil {
		t.Fatalf("部署失败: %v", err)
	}

	views, total, err := container.Container.ListContainers(ctx, "", "", 1, 20)
	if err != nil {
		t.Fatalf("查询列表失败: %v", err)
	}
	if total != 2 || len(views) != 2 {
		t.Fatalf("列表数量错误: total=%d len=%d", total, len(views))
	}

	// 按状态过滤。
	running, total, err := container.Container.ListContainers(ctx, runtime.StateRunning, "", 1, 20)
	if err != nil {
		t.Fatalf("按状态查询失败: %v", err)
	}
	if total != 1 || len(running) != 1 || running[0].Name != "list-a" {
		t.Fatalf("状态过滤错误: total=%d", total)
	}
	if running[0].StateLabel != "运行中" {
		t.Fatalf("状态标签应为中文: %s", running[0].StateLabel)
	}
}

// TestSyncStatesMarksMissing 验证外部删除后同步标记为丢失。
func TestSyncStatesMarksMissing(t *testing.T) {
	container, engine := newContainerTestEnv(t)
	ctx := context.Background()

	result, err := container.Container.Deploy(ctx, DeployRequest{
		Name: "will-vanish", Image: "library/nginx:1.25", Operator: "admin", Start: true,
	})
	if err != nil {
		t.Fatalf("部署失败: %v", err)
	}

	// 模拟外部删除（绕过 xrepo 直接删运行时容器）。
	engine.mu.Lock()
	delete(engine.containers, result.RuntimeId)
	engine.mu.Unlock()

	updated, err := container.Container.SyncStates(ctx)
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if updated == 0 {
		t.Fatal("应至少更新一条状态")
	}

	view, err := container.Container.GetContainer(ctx, "will-vanish")
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if view.State != "missing" || view.StateLabel != "已丢失" {
		t.Fatalf("应标记为已丢失: state=%s label=%s", view.State, view.StateLabel)
	}
}

// TestDefaultLimitsApplied 验证未指定限制时套用配置默认值。
func TestDefaultLimitsApplied(t *testing.T) {
	engine, server := newFakeEngine(t)
	_ = engine

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Database.Path = filepath.Join(dir, "xrepo.db")
	cfg.Storage.RootDir = filepath.Join(dir, "storage")
	cfg.Storage.TempDir = filepath.Join(dir, "storage", "tmp")
	cfg.Storage.ArchiveDir = filepath.Join(dir, "storage", "archive")
	cfg.Auth.JwtSecret = "0123456789abcdef0123456789abcdef"
	cfg.Runtime.Driver = "docker"
	cfg.Runtime.Endpoint = server.URL
	cfg.Runtime.DefaultCpuLimit = 0.5
	cfg.Runtime.DefaultMemoryLimitMb = 256
	cfg.Server.RegistryHost = "127.0.0.1:9090"

	container, err := NewContainer(context.Background(), cfg)
	if err != nil {
		t.Fatalf("创建容器失败: %v", err)
	}
	defer func() { _ = container.Close() }()

	result, err := container.Container.Deploy(context.Background(), DeployRequest{
		Name: "defaults", Image: "library/nginx:1.25", Operator: "admin", Start: true,
	})
	if err != nil {
		t.Fatalf("部署失败: %v", err)
	}
	if result.Limits.CpuLimit != 0.5 {
		t.Fatalf("应套用默认 CPU 限制，实际 %v", result.Limits.CpuLimit)
	}
	if result.Limits.MemoryLimitMb != 256 {
		t.Fatalf("应套用默认内存限制，实际 %d", result.Limits.MemoryLimitMb)
	}
}

// TestContainerDisabled 验证未启用运行时时给出明确提示。
func TestContainerDisabled(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Database.Path = filepath.Join(dir, "xrepo.db")
	cfg.Storage.RootDir = filepath.Join(dir, "storage")
	cfg.Storage.TempDir = filepath.Join(dir, "storage", "tmp")
	cfg.Storage.ArchiveDir = filepath.Join(dir, "storage", "archive")
	cfg.Auth.JwtSecret = "0123456789abcdef0123456789abcdef"
	cfg.Runtime.Driver = "none"

	if err := cfg.Validate(); err != nil {
		t.Fatalf("配置校验失败: %v", err)
	}

	container, err := NewContainer(context.Background(), cfg)
	if err != nil {
		t.Fatalf("创建容器失败: %v", err)
	}
	defer func() { _ = container.Close() }()

	if container.Container.Enabled() {
		t.Fatal("driver=none 时不应启用容器能力")
	}

	_, err = container.Container.Deploy(context.Background(), DeployRequest{
		Name: "test", Image: "library/nginx:1.25", Operator: "admin",
	})
	if err == nil {
		t.Fatal("未启用时应拒绝部署")
	}
	if !strings.Contains(err.Error(), "runtime.driver") {
		t.Fatalf("错误应提示配置项: %v", err)
	}

	// 运行时信息接口应正常返回禁用状态。
	info, err := container.Container.RuntimeInfo(context.Background())
	if err != nil {
		t.Fatalf("查询运行时信息失败: %v", err)
	}
	if info.Driver != "none" {
		t.Fatalf("驱动应为 none: %s", info.Driver)
	}
}

// TestDeployRejectsMissingImageInRepo 验证拉取前校验镜像存在。
func TestDeployRejectsMissingImageInRepo(t *testing.T) {
	container, _ := newContainerTestEnv(t)
	ctx := context.Background()

	_, err := container.Container.Deploy(ctx, DeployRequest{
		Name: "missing-img", Image: "library/does-not-exist:v1",
		Pull: true, Operator: "admin",
	})
	if err == nil {
		t.Fatal("拉取不存在的镜像应失败")
	}
	if !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("错误应说明镜像不存在: %v", err)
	}
}

// TestGenerateContainerName 验证自动生成容器名。
func TestGenerateContainerName(t *testing.T) {
	name := generateContainerName("library/nginx:1.25")
	if !strings.HasPrefix(name, "nginx-1-25-") {
		t.Fatalf("名称生成规则错误: %s", name)
	}
	if len(name) > 63 {
		t.Fatalf("名称过长: %s", name)
	}

	// 两次生成应不同（避免重名）。
	first := generateContainerName("redis:7")
	time.Sleep(time.Millisecond)
	second := generateContainerName("redis:7")
	if first == second {
		t.Fatal("连续生成应不同")
	}
}

// TestValidateContainerName 验证容器名校验规则。
func TestValidateContainerName(t *testing.T) {
	valid := []string{"abc", "web-01", "web_01", "Web.01", "a1"}
	for _, name := range valid {
		if err := validateContainerName(name); err != nil {
			t.Fatalf("合法名称被拒绝 %q: %v", name, err)
		}
	}

	invalid := []string{"a", "-web", ".web", "_web", "web 01", "中文", strings.Repeat("a", 64)}
	for _, name := range invalid {
		if err := validateContainerName(name); err == nil {
			t.Fatalf("非法名称应被拒绝: %q", name)
		}
	}
}

// TestDeployWritesAudit 验证部署写入审计。
func TestDeployWritesAudit(t *testing.T) {
	container, _ := newContainerTestEnv(t)
	ctx := context.Background()

	// 显式 Start=true 才会走完整部署链路并记录 container.deploy 审计。
	if _, err := container.Container.Deploy(ctx, DeployRequest{
		Name: "audit-test", Image: "library/nginx:1.25",
		CpuLimit: 1, MemoryLimitMb: 512, Operator: "dev01", ClientIp: "10.0.0.5",
		Start: true,
	}); err != nil {
		t.Fatalf("部署失败: %v", err)
	}

	// 审计异步写入，轮询等待。
	var found bool
	for i := 0; i < 500; i++ {
		logs, total, err := container.Audit.List(ctx, "dev01", "container.deploy", "", 1, 10)
		if err == nil && total > 0 {
			found = true
			if !strings.Contains(logs[0].Detail, "512 MB") {
				t.Errorf("审计详情应记录资源限制: %s", logs[0].Detail)
			}
			if logs[0].ClientIp != "10.0.0.5" {
				t.Errorf("审计应记录来源 IP: %s", logs[0].ClientIp)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !found {
		t.Fatal("应写入部署审计日志")
	}
}

// TestContainerStoreCRUD 验证容器记录仓储。
func TestContainerStoreCRUD(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Database.Path = filepath.Join(dir, "xrepo.db")
	cfg.Storage.RootDir = filepath.Join(dir, "storage")
	cfg.Storage.TempDir = filepath.Join(dir, "storage", "tmp")
	cfg.Storage.ArchiveDir = filepath.Join(dir, "storage", "archive")
	cfg.Auth.JwtSecret = "0123456789abcdef0123456789abcdef"

	container, err := NewContainer(context.Background(), cfg)
	if err != nil {
		t.Fatalf("创建容器失败: %v", err)
	}
	defer func() { _ = container.Close() }()

	ctx := context.Background()
	store := container.Store.Container

	record := &model.Container{
		Id: "c1", Name: "store-test", RuntimeId: "rid1", Image: "nginx:1",
		Repository: "library/nginx", Tag: "1", State: "running", Status: "运行中",
		CpuLimit: 2, MemoryLimitMb: 512, DiskLimitMb: 1024, PidsLimit: 100,
		PortsJson:     `[{"containerPort":80,"hostPort":8080}]`,
		RestartPolicy: "always", NetworkMode: "bridge", Operator: "admin",
	}
	if err := store.Create(ctx, record); err != nil {
		t.Fatalf("创建记录失败: %v", err)
	}

	// 唯一约束：重名应失败。
	if err := store.Create(ctx, &model.Container{
		Id: "c2", Name: "store-test", Image: "nginx:1",
	}); err == nil {
		t.Fatal("重名记录应失败")
	}

	loaded, err := store.GetByName(ctx, "store-test")
	if err != nil || loaded == nil {
		t.Fatalf("查询失败: %v", err)
	}
	if loaded.CpuLimit != 2 || loaded.MemoryLimitMb != 512 {
		t.Fatalf("字段读取错误: %+v", loaded)
	}

	byRuntime, err := store.GetByRuntimeId(ctx, "rid1")
	if err != nil || byRuntime == nil || byRuntime.Name != "store-test" {
		t.Fatalf("按运行时 ID 查询失败: %v", err)
	}

	// 状态更新。
	if err := store.UpdateState(ctx, "c1", "exited", "已退出"); err != nil {
		t.Fatalf("更新状态失败: %v", err)
	}
	loaded, _ = store.GetByName(ctx, "store-test")
	if loaded.State != "exited" {
		t.Fatalf("状态未更新: %s", loaded.State)
	}

	// 状态统计。
	counts, err := store.CountByState(ctx)
	if err != nil {
		t.Fatalf("统计失败: %v", err)
	}
	if counts["exited"] != 1 {
		t.Fatalf("状态统计错误: %v", counts)
	}

	if err := store.Delete(ctx, "c1"); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if err := store.Delete(ctx, "c1"); err == nil {
		t.Fatal("重复删除应报错")
	}
}

// TestResolveImageRef 验证镜像引用规范化。
func TestResolveImageRef(t *testing.T) {
	container, _ := newContainerTestEnv(t)
	service := container.Container

	cases := []struct {
		input    string
		wantExpr string
	}{
		{input: "library/nginx:1.25", wantExpr: "127.0.0.1:9090/library/nginx:1.25"},
		// docker 语义：官方镜像短名归一到 library/（与存储层规则一致）。
		{input: "nginx", wantExpr: "127.0.0.1:9090/library/nginx"},
		{input: "127.0.0.1:9090/library/redis:7", wantExpr: "127.0.0.1:9090/library/redis:7"},
		{input: "docker.io/library/busybox:1.36", wantExpr: "docker.io/library/busybox:1.36"},
	}

	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			got, err := service.resolveImageRef(tc.input, false)
			if err != nil {
				t.Fatalf("解析失败: %v", err)
			}
			if got != tc.wantExpr {
				t.Fatalf("期望 %s，实际 %s", tc.wantExpr, got)
			}
		})
	}

	// 空引用应报错。
	if _, err := service.resolveImageRef("", false); err == nil {
		t.Fatal("空镜像引用应报错")
	}
}

// TestDeployRejectsOversizedLimits 验证资源限制上下界。
func TestDeployRejectsOversizedLimits(t *testing.T) {
	container, _ := newContainerTestEnv(t)
	ctx := context.Background()

	cases := []struct {
		name string
		req  DeployRequest
	}{
		{
			name: "内存过低",
			req:  DeployRequest{Name: "low-mem", Image: "nginx:1", MemoryLimitMb: 4, Operator: "admin"},
		},
		{
			name: "磁盘过低",
			req:  DeployRequest{Name: "low-disk", Image: "nginx:1", DiskLimitMb: 5, Operator: "admin"},
		},
		{
			name: "负 CPU",
			req:  DeployRequest{Name: "neg-cpu", Image: "nginx:1", CpuLimit: -1, Operator: "admin"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := container.Container.Deploy(ctx, tc.req); err == nil {
				t.Fatal("越界参数应被拒绝")
			}
		})
	}
}

// 确保未使用的导入不会导致编译失败（错误包装检查用）。
var _ = errors.Is
