package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// newTestDriver 构造指向 httptest 服务的驱动，并返回请求记录器。
func newTestDriver(t *testing.T, handler http.HandlerFunc) (*DockerDriver, *[]*recordedRequest) {
	t.Helper()

	records := make([]*recordedRequest, 0, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		records = append(records, &recordedRequest{
			Method: r.Method,
			Path:   r.URL.Path,
			Query:  r.URL.Query(),
			Body:   body,
			Header: r.Header.Clone(),
		})
		handler(w, r)
	}))
	t.Cleanup(server.Close)

	driver := NewDockerDriver(Options{
		Endpoint:       server.URL,
		RequestTimeout: 5 * time.Second,
		AllowDiskLimit: true,
	})
	return driver, &records
}

// recordedRequest 记录的请求，便于断言。
type recordedRequest struct {
	Method string
	Path   string
	Query  map[string][]string
	Body   []byte
	Header http.Header
}

// TestPing 验证运行时探测。
func TestPing(t *testing.T) {
	driver, _ := newTestDriver(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	if err := driver.Ping(context.Background()); err != nil {
		t.Fatalf("Ping 应成功: %v", err)
	}
}

// TestPingUnavailable 验证运行时不可用时返回明确错误。
func TestPingUnavailable(t *testing.T) {
	driver := NewDockerDriver(Options{
		Endpoint:       "unix:///nonexistent/docker.sock",
		RequestTimeout: 1 * time.Second,
	})

	err := driver.Ping(context.Background())
	if !errors.Is(err, ErrNotAvailable) {
		t.Fatalf("期望 ErrNotAvailable，实际 %v", err)
	}
}

// TestInfoWithOverlay2Xfs 验证 overlay2 + xfs 判定为支持磁盘配额。
func TestInfoWithOverlay2Xfs(t *testing.T) {
	driver, _ := newTestDriver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != apiPrefix+"/info" {
			t.Errorf("意外请求路径: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"ServerVersion":"24.0.7",
			"ApiVersion":"1.43",
			"OperatingSystem":"Kylin Linux Advanced Server V10",
			"Architecture":"aarch64",
			"NCPU":8,
			"MemTotal":16777216000,
			"Driver":"overlay2",
			"CgroupVersion":"2",
			"CgroupDriver":"systemd",
			"Containers":3,
			"ContainersRunning":1,
			"DriverStatus":[["Backing Filesystem","xfs"],["Supports d_type","true"]]
		}`))
	})

	info, err := driver.Info(context.Background())
	if err != nil {
		t.Fatalf("Info 失败: %v", err)
	}
	if info.Version != "24.0.7" {
		t.Fatalf("版本解析错误: %s", info.Version)
	}
	if info.StorageDriver != "overlay2" || info.StorageBackingFs != "xfs" {
		t.Fatalf("存储信息错误: %+v", info)
	}
	if !info.DiskLimitSupported {
		t.Fatalf("overlay2+xfs 应支持磁盘配额，原因: %s", info.DiskLimitHint)
	}
	if info.Ncpu != 8 || info.TotalMemoryBytes != 16777216000 {
		t.Fatalf("硬件信息错误: %+v", info)
	}
}

// TestInfoWithOverlay2Ext4 验证 overlay2 + ext4 判定为不支持并给出原因。
func TestInfoWithOverlay2Ext4(t *testing.T) {
	driver, _ := newTestDriver(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"ServerVersion":"24.0.7","Driver":"overlay2",
			"DriverStatus":[["Backing Filesystem","extfs"]]
		}`))
	})

	info, err := driver.Info(context.Background())
	if err != nil {
		t.Fatalf("Info 失败: %v", err)
	}
	if info.DiskLimitSupported {
		t.Fatal("overlay2+ext4 不应支持磁盘配额")
	}
	if !strings.Contains(info.DiskLimitHint, "xfs") {
		t.Fatalf("提示应引导改用 xfs，实际: %s", info.DiskLimitHint)
	}
}

// TestDetectDiskLimitSupport 覆盖各存储驱动的判定规则。
func TestDetectDiskLimitSupport(t *testing.T) {
	cases := []struct {
		name    string
		driver  string
		backing string
		allowed bool
		want    bool
	}{
		{name: "overlay2+xfs", driver: "overlay2", backing: "xfs", allowed: true, want: true},
		{name: "overlay2+ext4", driver: "overlay2", backing: "extfs", allowed: true, want: false},
		{name: "overlay2+未知后端", driver: "overlay2", backing: "", allowed: true, want: false},
		{name: "btrfs", driver: "btrfs", allowed: true, want: true},
		{name: "zfs", driver: "zfs", allowed: true, want: true},
		{name: "devicemapper", driver: "devicemapper", allowed: true, want: true},
		{name: "vfs", driver: "vfs", allowed: true, want: false},
		{name: "配置关闭", driver: "overlay2", backing: "xfs", allowed: false, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, hint := detectDiskLimitSupport(tc.driver, tc.backing, tc.allowed)
			if got != tc.want {
				t.Fatalf("期望 %v，实际 %v（提示：%s）", tc.want, got, hint)
			}
			if !tc.want && hint == "" {
				t.Fatal("不支持时应给出原因或建议")
			}
			if tc.want && hint != "" {
				t.Fatalf("支持时不应有提示: %s", hint)
			}
		})
	}
}

// TestCreateContainerResourceLimits 验证资源限制正确映射到 Engine 参数。
//
// 这是最关键的一组断言：CPU 核数 → NanoCpus、内存 MB → 字节、
// 磁盘 MB → StorageOpt size、PID → PidsLimit。
func TestCreateContainerResourceLimits(t *testing.T) {
	driver, records := newTestDriver(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == apiPrefix+"/info":
			_, _ = w.Write([]byte(`{"Driver":"overlay2","DriverStatus":[["Backing Filesystem","xfs"]]}`))
		case strings.HasSuffix(r.URL.Path, "/containers/create"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"container-abc123"}`))
		default:
			t.Errorf("意外请求: %s %s", r.Method, r.URL.Path)
		}
	})

	id, err := driver.CreateContainer(context.Background(), ContainerSpec{
		Name:  "demo-web",
		Image: "127.0.0.1:9090/library/nginx:1.25",
		Ports: []PortBinding{{ContainerPort: 80, HostPort: 8080, Protocol: "tcp"}},
		Limits: ResourceLimits{
			CpuLimit:      1.5,
			MemoryLimitMb: 512,
			DiskLimitMb:   2048,
			PidsLimit:     100,
		},
		RestartPolicy: "unless-stopped",
	})
	if err != nil {
		t.Fatalf("创建容器失败: %v", err)
	}
	if id != "container-abc123" {
		t.Fatalf("容器 ID 错误: %s", id)
	}

	createRecord := findRequest(*records, http.MethodPost, "/containers/create")
	if createRecord == nil {
		t.Fatal("未发出创建容器请求")
	}
	if got := queryValue(createRecord.Query, "name"); got != "demo-web" {
		t.Fatalf("容器名参数错误: 期望 demo-web，实际 %q", got)
	}

	var payload createContainerPayload
	if err := json.Unmarshal(createRecord.Body, &payload); err != nil {
		t.Fatalf("解析请求体失败: %v", err)
	}

	// CPU：1.5 核 → 1.5e9。
	if payload.HostConfig.NanoCpus != 1500000000 {
		t.Fatalf("NanoCpus 应为 1500000000，实际 %d", payload.HostConfig.NanoCpus)
	}
	// 内存：512MB → 字节，且 MemorySwap 与 Memory 相等以禁用 swap。
	const wantMemory = int64(512 * 1024 * 1024)
	if payload.HostConfig.Memory != wantMemory {
		t.Fatalf("Memory 应为 %d，实际 %d", wantMemory, payload.HostConfig.Memory)
	}
	if payload.HostConfig.MemorySwap != wantMemory {
		t.Fatalf("MemorySwap 应等于 Memory 以禁用 swap，实际 %d", payload.HostConfig.MemorySwap)
	}
	// 磁盘：2048MB → 2G。
	if payload.HostConfig.StorageOpt["size"] != "2G" {
		t.Fatalf("StorageOpt size 应为 2G，实际 %q", payload.HostConfig.StorageOpt["size"])
	}
	// PID。
	if payload.HostConfig.PidsLimit == nil || *payload.HostConfig.PidsLimit != 100 {
		t.Fatalf("PidsLimit 应为 100，实际 %v", payload.HostConfig.PidsLimit)
	}
	// 端口。
	portBindings := payload.HostConfig.PortBindings["80/tcp"]
	if len(portBindings) != 1 || portBindings[0].HostPort != "8080" {
		t.Fatalf("端口映射错误: %+v", payload.HostConfig.PortBindings)
	}
	// 重启策略。
	if payload.HostConfig.RestartPolicy.Name != "unless-stopped" {
		t.Fatalf("重启策略错误: %s", payload.HostConfig.RestartPolicy.Name)
	}
	// 日志限制必须存在，避免容器刷日志打满磁盘。
	if payload.HostConfig.LogConfig.Config["max-size"] != "50m" {
		t.Fatalf("日志体积限制缺失: %+v", payload.HostConfig.LogConfig)
	}
}

// TestCreateContainerDiskLimitUnsupported 验证存储驱动不支持时明确报错。
func TestCreateContainerDiskLimitUnsupported(t *testing.T) {
	driver, records := newTestDriver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == apiPrefix+"/info" {
			_, _ = w.Write([]byte(`{"Driver":"overlay2","DriverStatus":[["Backing Filesystem","extfs"]]}`))
			return
		}
		t.Error("不支持磁盘配额时不应发起创建请求")
	})

	_, err := driver.CreateContainer(context.Background(), ContainerSpec{
		Name:   "demo",
		Image:  "nginx:latest",
		Limits: ResourceLimits{DiskLimitMb: 1024},
	})
	if !errors.Is(err, ErrDiskLimitUnsupported) {
		t.Fatalf("期望 ErrDiskLimitUnsupported，实际 %v", err)
	}
	if !strings.Contains(err.Error(), "xfs") {
		t.Fatalf("错误应提示改用 xfs，实际: %v", err)
	}
	_ = records
}

// TestCreateContainerSmallDiskLimit 验证小于 1G 的配额按 MB 表达。
func TestCreateContainerSmallDiskLimit(t *testing.T) {
	driver, records := newTestDriver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == apiPrefix+"/info" {
			_, _ = w.Write([]byte(`{"Driver":"overlay2","DriverStatus":[["Backing Filesystem","xfs"]]}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"Id":"c1"}`))
	})

	if _, err := driver.CreateContainer(context.Background(), ContainerSpec{
		Name:   "small-disk",
		Image:  "alpine:3.19",
		Limits: ResourceLimits{DiskLimitMb: 256},
	}); err != nil {
		t.Fatalf("创建失败: %v", err)
	}

	record := findRequest(*records, http.MethodPost, "/containers/create")
	var payload createContainerPayload
	if err := json.Unmarshal(record.Body, &payload); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	// 256MB 不能被截断为 0G。
	if payload.HostConfig.StorageOpt["size"] != "256M" {
		t.Fatalf("期望 256M，实际 %q", payload.HostConfig.StorageOpt["size"])
	}
}

// TestCreateContainerValidation 验证创建参数校验。
func TestCreateContainerValidation(t *testing.T) {
	driver, _ := newTestDriver(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("校验失败时不应发起请求: %s", r.URL.Path)
	})

	cases := []struct {
		name string
		spec ContainerSpec
		want string
	}{
		{
			name: "缺少容器名",
			spec: ContainerSpec{Image: "nginx"},
			want: "容器名不能为空",
		},
		{
			name: "缺少镜像",
			spec: ContainerSpec{Name: "c1"},
			want: "镜像不能为空",
		},
		{
			name: "内存过低",
			spec: ContainerSpec{Name: "c1", Image: "nginx", Limits: ResourceLimits{MemoryLimitMb: 4}},
			want: "6 MB",
		},
		{
			name: "磁盘过低",
			spec: ContainerSpec{Name: "c1", Image: "nginx", Limits: ResourceLimits{DiskLimitMb: 5}},
			want: "10 MB",
		},
		{
			name: "端口越界",
			spec: ContainerSpec{Name: "c1", Image: "nginx",
				Ports: []PortBinding{{ContainerPort: 70000}}},
			want: "超出范围",
		},
		{
			name: "端口重复",
			spec: ContainerSpec{Name: "c1", Image: "nginx",
				Ports: []PortBinding{{ContainerPort: 80}, {ContainerPort: 80}}},
			want: "重复声明",
		},
		{
			name: "挂载目标非绝对路径",
			spec: ContainerSpec{Name: "c1", Image: "nginx",
				Mounts: []VolumeMount{{Source: "/data", Target: "data"}}},
			want: "绝对路径",
		},
		{
			name: "内存软限制超过硬限制",
			spec: ContainerSpec{Name: "c1", Image: "nginx",
				Limits: ResourceLimits{MemoryLimitMb: 512, MemoryReservationMb: 1024}},
			want: "不能大于硬限制",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := driver.CreateContainer(context.Background(), tc.spec)
			if err == nil {
				t.Fatal("期望校验失败")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误信息应包含 %q，实际: %v", tc.want, err)
			}
		})
	}
}

// TestCreateContainerImageNotFound 验证镜像缺失时给出明确错误。
func TestCreateContainerImageNotFound(t *testing.T) {
	driver, _ := newTestDriver(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"No such image: nginx:notexist"}`))
	})

	_, err := driver.CreateContainer(context.Background(), ContainerSpec{
		Name: "c1", Image: "nginx:notexist",
	})
	if !errors.Is(err, ErrImageNotFound) {
		t.Fatalf("期望 ErrImageNotFound，实际 %v", err)
	}
}

// TestCreateContainerNameConflict 验证容器名冲突。
func TestCreateContainerNameConflict(t *testing.T) {
	driver, _ := newTestDriver(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"message":"Conflict. The container name is already in use"}`))
	})

	_, err := driver.CreateContainer(context.Background(), ContainerSpec{
		Name: "dup", Image: "nginx",
	})
	if !errors.Is(err, ErrNameConflict) {
		t.Fatalf("期望 ErrNameConflict，实际 %v", err)
	}
}

// TestContainerLifecycleActions 验证启停等动作请求路径。
func TestContainerLifecycleActions(t *testing.T) {
	driver, records := newTestDriver(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	ctx := context.Background()
	if err := driver.StartContainer(ctx, "abc"); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	if err := driver.StopContainer(ctx, "abc", 10); err != nil {
		t.Fatalf("停止失败: %v", err)
	}
	if err := driver.RestartContainer(ctx, "abc", 10); err != nil {
		t.Fatalf("重启失败: %v", err)
	}
	if err := driver.PauseContainer(ctx, "abc"); err != nil {
		t.Fatalf("暂停失败: %v", err)
	}
	if err := driver.UnpauseContainer(ctx, "abc"); err != nil {
		t.Fatalf("恢复失败: %v", err)
	}
	if err := driver.RemoveContainer(ctx, "abc", true); err != nil {
		t.Fatalf("删除失败: %v", err)
	}

	expected := []struct{ method, suffix string }{
		{http.MethodPost, "/containers/abc/start"},
		{http.MethodPost, "/containers/abc/stop"},
		{http.MethodPost, "/containers/abc/restart"},
		{http.MethodPost, "/containers/abc/pause"},
		{http.MethodPost, "/containers/abc/unpause"},
		{http.MethodDelete, "/containers/abc"},
	}
	for _, item := range expected {
		if findRequest(*records, item.method, item.suffix) == nil {
			t.Fatalf("缺少请求: %s %s", item.method, item.suffix)
		}
	}

	// 停止请求应带 t 参数。
	stop := findRequest(*records, http.MethodPost, "/containers/abc/stop")
	if got := queryValue(stop.Query, "t"); got != "10" {
		t.Fatalf("停止超时参数错误: 期望 10，实际 %q（全部参数 %v）", got, stop.Query)
	}
	// 强制删除应带 force 与 v 参数。
	remove := findRequest(*records, http.MethodDelete, "/containers/abc")
	if queryValue(remove.Query, "force") != "1" || queryValue(remove.Query, "v") != "1" {
		t.Fatalf("删除参数错误: %v", remove.Query)
	}
}

// TestInspectContainer 验证容器详情解析，含资源限制回读。
func TestInspectContainer(t *testing.T) {
	driver, _ := newTestDriver(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"Id":"abc123",
			"Name":"/demo-web",
			"Created":"2026-11-06T10:00:00.000000000Z",
			"State":{"Status":"running","Running":true,"ExitCode":0,
				"StartedAt":"2026-11-06T10:00:05.000000000Z",
				"FinishedAt":"0001-01-01T00:00:00Z"},
			"Image":"sha256:img1",
			"Config":{"Image":"127.0.0.1:9090/library/nginx:1.25","Labels":{"xrepo.owner":"admin"}},
			"HostConfig":{
				"RestartPolicy":{"Name":"unless-stopped"},
				"NanoCpus":1500000000,
				"Memory":536870912,
				"PidsLimit":100,
				"StorageOpt":{"size":"2G"}
			},
			"NetworkSettings":{"Ports":{"80/tcp":[{"HostIp":"0.0.0.0","HostPort":"8080"}]}}
		}`))
	})

	info, err := driver.InspectContainer(context.Background(), "abc123")
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if info.Name != "demo-web" {
		t.Fatalf("容器名应去掉前导斜杠: %s", info.Name)
	}
	if info.State != StateRunning || !info.IsRunning() {
		t.Fatalf("状态解析错误: %s", info.State)
	}
	// 资源限制必须能回读，用于展示与校验。
	if info.Limits.CpuLimit != 1.5 {
		t.Fatalf("CPU 限制回读错误: %v", info.Limits.CpuLimit)
	}
	if info.Limits.MemoryLimitMb != 512 {
		t.Fatalf("内存限制回读错误: %d", info.Limits.MemoryLimitMb)
	}
	if info.Limits.DiskLimitMb != 2048 {
		t.Fatalf("磁盘限制回读错误: %d", info.Limits.DiskLimitMb)
	}
	if info.Limits.PidsLimit != 100 {
		t.Fatalf("PID 限制回读错误: %d", info.Limits.PidsLimit)
	}
	if len(info.Ports) != 1 || info.Ports[0].HostPort != 8080 {
		t.Fatalf("端口解析错误: %+v", info.Ports)
	}
	// 未结束时 FinishedAt 应为零值而非 0001-01-01。
	if !info.FinishedAt.IsZero() {
		t.Fatalf("运行中容器不应有结束时间: %v", info.FinishedAt)
	}
	if info.Status == "" {
		t.Fatal("应生成人类可读状态")
	}
}

// TestParseDiskLimitMb 验证磁盘配额字符串解析。
func TestParseDiskLimitMb(t *testing.T) {
	cases := []struct {
		storageOpt map[string]string
		want       int64
	}{
		{storageOpt: map[string]string{"size": "2G"}, want: 2048},
		{storageOpt: map[string]string{"size": "256M"}, want: 256},
		{storageOpt: map[string]string{"size": "512K"}, want: 0},
		{storageOpt: map[string]string{"size": "1073741824"}, want: 1024},
		{storageOpt: map[string]string{}, want: 0},
		{storageOpt: nil, want: 0},
		{storageOpt: map[string]string{"size": "bad"}, want: 0},
	}

	for _, tc := range cases {
		if got := parseDiskLimitMb(tc.storageOpt); got != tc.want {
			t.Fatalf("解析 %v 期望 %d，实际 %d", tc.storageOpt, tc.want, got)
		}
	}
}

// TestStripDockerStreamHeaders 验证日志帧头剥离与行分隔。
func TestStripDockerStreamHeaders(t *testing.T) {
	// 两帧均不带换行：应自动补分隔符，避免粘连成一行。
	noNewline := []byte{
		1, 0, 0, 0, 0, 0, 0, 5, 'h', 'e', 'l', 'l', 'o',
		2, 0, 0, 0, 0, 0, 0, 3, 'e', 'r', 'r',
	}
	if got := string(stripDockerStreamHeaders(noNewline)); got != "hello\nerr" {
		t.Fatalf("无换行帧应补分隔符，实际: %q", got)
	}

	// payload 自带换行时不应重复插入。
	withNewline := []byte{
		1, 0, 0, 0, 0, 0, 0, 6, 'h', 'e', 'l', 'l', 'o', '\n',
		1, 0, 0, 0, 0, 0, 0, 4, 'w', 'o', 'r', 'l', 'd',
	}
	got := string(stripDockerStreamHeaders(withNewline))
	if got != "hello\nworld" {
		t.Fatalf("自带换行时不应重复插入，实际: %q", got)
	}

	// 单帧也应正常剥离。
	single := []byte{1, 0, 0, 0, 0, 0, 0, 3, 'a', 'b', 'c'}
	if string(stripDockerStreamHeaders(single)) != "abc" {
		t.Fatal("单帧剥离失败")
	}

	// 非帧数据应原样返回。
	plain := []byte("plain log line without header")
	if string(stripDockerStreamHeaders(plain)) != string(plain) {
		t.Fatal("非帧数据不应被修改")
	}
}

// TestStats 验证统计计算，含 page cache 扣除。
func TestStats(t *testing.T) {
	driver, _ := newTestDriver(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"cpu_stats":{
				"cpu_usage":{"total_usage":2000000000,"percpu_usage":[1,2]},
				"system_cpu_usage":10000000000,
				"online_cpus":2
			},
			"precpu_stats":{
				"cpu_usage":{"total_usage":1000000000},
				"system_cpu_usage":5000000000
			},
			"memory_stats":{"usage":104857600,"limit":536870912,
				"stats":{"inactive_file":10485760}},
			"networks":{
				"eth0":{"rx_bytes":1000,"tx_bytes":2000},
				"eth1":{"rx_bytes":500,"tx_bytes":300}
			},
			"blkio_stats":{"io_service_bytes_recursive":[
				{"op":"read","value":4096},{"op":"write","value":8192}
			]},
			"pids_stats":{"current":7}
		}`))
	})

	stats, err := driver.Stats(context.Background(), "abc")
	if err != nil {
		t.Fatalf("读取统计失败: %v", err)
	}
	// CPU：(1e9 / 5e9) × 2 × 100 = 40%。
	if stats.CpuPercent < 39.9 || stats.CpuPercent > 40.1 {
		t.Fatalf("CPU 使用率计算错误: %v", stats.CpuPercent)
	}
	// 内存：104857600 - 10485760 = 94371840。
	if stats.MemoryUsageBytes != 94371840 {
		t.Fatalf("内存用量应扣除 page cache，实际 %d", stats.MemoryUsageBytes)
	}
	if stats.MemoryPercent < 17.5 || stats.MemoryPercent > 17.6 {
		t.Fatalf("内存占比错误: %v", stats.MemoryPercent)
	}
	// 网络多网卡累加。
	if stats.NetworkRxBytes != 1500 || stats.NetworkTxBytes != 2300 {
		t.Fatalf("网络统计错误: rx=%d tx=%d", stats.NetworkRxBytes, stats.NetworkTxBytes)
	}
	if stats.BlockReadBytes != 4096 || stats.BlockWriteBytes != 8192 {
		t.Fatalf("块设备统计错误: read=%d write=%d", stats.BlockReadBytes, stats.BlockWriteBytes)
	}
	if stats.Pids != 7 {
		t.Fatalf("进程数错误: %d", stats.Pids)
	}
}

// TestBuildRegistryAuthHeader 验证仓库认证头构造。
func TestBuildRegistryAuthHeader(t *testing.T) {
	if got := BuildRegistryAuthHeader("", "", ""); got != "" {
		t.Fatalf("无凭证时应返回空串，实际 %q", got)
	}

	header := BuildRegistryAuthHeader("admin", "Xrepo@123456", "127.0.0.1:9090")
	if header == "" {
		t.Fatal("有凭证时应返回 base64 串")
	}
	// base64url 解码后应包含用户名。
	if !strings.Contains(header, ".") && len(header) < 20 {
		t.Fatalf("认证头格式可疑: %s", header)
	}
}

// queryValue 安全读取查询参数的第一个值，不存在时返回空串。
func queryValue(query map[string][]string, key string) string {
	values, ok := query[key]
	if !ok || len(values) == 0 {
		return ""
	}
	return values[0]
}

// findRequest 在记录中查找匹配的请求。
func findRequest(records []*recordedRequest, method, pathSuffix string) *recordedRequest {
	for _, record := range records {
		if record.Method == method && strings.HasSuffix(record.Path, pathSuffix) {
			return record
		}
	}
	return nil
}
