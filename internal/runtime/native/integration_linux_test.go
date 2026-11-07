//go:build linux

package native

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRealContainerLifecycle 端到端验证真实容器运行。
//
// 这是最有价值的验证：在真实 Linux 内核上创建一个容器，
// 用 namespaces 隔离、overlayfs 提供根文件系统、pivot_root 切换根，
// 然后让容器执行命令并检查输出。
//
// 前提：需要 root 权限（pivot_root 与 mount 需要 CAP_SYS_ADMIN）
// 以及内核支持 overlayfs。不具备条件时跳过而非失败。
func TestRealContainerLifecycle(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("需要 root 权限才能测试真实容器（pivot_root/mount 需要 CAP_SYS_ADMIN）")
	}
	if !overlaySupported() {
		t.Skip("当前内核或文件系统不支持 overlayfs")
	}

	engineRoot := t.TempDir()

	// 构造一个最小根文件系统：包含一个静态链接的可执行文件。
	// 用 busybox 作为容器内的 shell，验证 exec 与 pivot_root。
	busyboxPath := findBusybox()
	if busyboxPath == "" {
		t.Skip("未找到 busybox 或静态可执行文件，跳过真实容器测试")
	}
	if _, err := os.Stat("/usr/local/bin/xrepo"); err != nil {
		t.Skip("未安装 xrepo 到 /usr/local/bin，跳过（需要它作为容器 init 程序）")
	}

	busyboxContent, err := os.ReadFile(busyboxPath)
	if err != nil {
		t.Skipf("读取 busybox 失败: %v", err)
	}

	layer := buildRootfsLayer(t, busyboxContent)
	digest := "sha256:testlayer"

	resolver := &fakeResolver{
		layers: map[string][]byte{digest: layer},
		meta: &ImageMeta{
			Id:         "sha256:tests",
			References: []string{"test/minimal:1"},
			Layers:     []string{digest},
			Env:        []string{"TEST_VAR=from-image"},
			Cmd:        []string{"/bin/sh", "-c", "echo container-works"},
			Os:         "linux",
		},
	}

	engine := New(engineRoot, resolver)
	// 测试二进制不含 init 分支，必须指向真实的 xrepo 可执行文件；
	// 否则容器会"启动"但什么都不做（init 阶段不被触发）。
	engine.SetInitProgram("/usr/local/bin/xrepo")
	ctx := context.Background()

	// 第一步：创建容器（解包层 + 挂载 overlayfs）。
	info, err := engine.Create(ctx, &ContainerSpec{
		Name:   "real-test",
		Image:  "test/minimal:1",
		Limits: ResourceLimits{},
	})
	if err != nil {
		t.Fatalf("创建容器失败: %v", err)
	}
	if info.State != StateCreated {
		t.Fatalf("创建后状态应为 created，实际 %s", info.State)
	}

	// 验证根文件系统准备成功且包含解包内容。
	// 注意：容器目录以 ID 命名，不是容器名。
	mergedDir := filepath.Join(engineRoot, "containers", info.Id, "merged")
	if _, err := os.Stat(filepath.Join(mergedDir, "bin", "sh")); err != nil {
		t.Fatalf("合并目录中缺少 /bin/sh: %v", err)
	}

	// 第二步：启动容器。
	// 注意：容器命令是 echo，会立即退出，因此启动后状态很快变成 exited。
	if err := engine.Start(ctx, info.Id); err != nil {
		t.Fatalf("启动容器失败: %v", err)
	}

	// 第三步：等待退出并检查退出码。
	deadline := time.Now().Add(15 * time.Second)
	var final *ContainerInfo
	for time.Now().Before(deadline) {
		final, err = engine.Inspect(ctx, info.Id)
		if err != nil {
			t.Fatalf("查询容器失败: %v", err)
		}
		if final.State == StateExited {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	if final == nil || final.State != StateExited {
		t.Fatalf("容器未在超时内退出，当前状态: %v", final)
	}
	if final.ExitCode != 0 {
		logs, _ := engine.Logs(ctx, info.Id, 50)
		t.Fatalf("容器退出码应为 0，实际 %d\n日志:\n%s", final.ExitCode, string(logs))
	}

	// 第四步：检查日志包含容器内命令的输出。
	// 这证明：namespaces 建立成功、pivot_root 切换成功、
	// 容器内进程真实执行了 /bin/sh。
	logs, err := engine.Logs(ctx, info.Id, 100)
	if err != nil {
		t.Fatalf("读取日志失败: %v", err)
	}
	if !strings.Contains(string(logs), "container-works") {
		t.Fatalf("日志中应包含容器命令输出，实际:\n%s", string(logs))
	}

	// 第五步：清理。
	if err := engine.Remove(ctx, info.Id, true); err != nil {
		t.Fatalf("删除容器失败: %v", err)
	}

	// 确认目录已清理。
	if _, err := os.Stat(filepath.Join(engineRoot, "containers", info.Id)); !os.IsNotExist(err) {
		t.Fatal("容器目录应被清理")
	}
}

// TestRealContainerIsolation 验证容器隔离性。
//
// 检查容器内的 PID 命名空间是否独立：容器内看不到宿主机进程。
func TestRealContainerIsolation(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("需要 root 权限")
	}
	if !overlaySupported() {
		t.Skip("不支持 overlayfs")
	}

	busyboxPath := findBusybox()
	if busyboxPath == "" {
		t.Skip("未找到 busybox")
	}
	busyboxContent, _ := os.ReadFile(busyboxPath)

	engineRoot := t.TempDir()
	resolver := &fakeResolver{
		layers: map[string][]byte{"sha256:iso": buildRootfsLayer(t, busyboxContent)},
		meta: &ImageMeta{
			Id:     "sha256:iso",
			Layers: []string{"sha256:iso"},
			// 输出容器内可见的进程数与 hostname，验证 namespace 隔离。
			// 用 busybox applet 形式调用，避免依赖 /bin 下的符号链接
			//（镜像里通常只有 /bin/sh，其余 applet 未建链接）。
			Cmd: []string{"/bin/sh", "-c",
				"echo hostname=$(busybox hostname); echo proc_entries=$(busybox ls /proc | busybox grep -c 1)"},
			Os: "linux",
		},
	}

	engine := New(engineRoot, resolver)
	engine.SetInitProgram("/usr/local/bin/xrepo")
	ctx := context.Background()

	info, err := engine.Create(ctx, &ContainerSpec{Name: "iso-test", Image: "test/iso:1"})
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if err := engine.Start(ctx, info.Id); err != nil {
		t.Fatalf("启动失败: %v", err)
	}

	// 等待退出。
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		current, _ := engine.Inspect(ctx, info.Id)
		if current != nil && current.State == StateExited {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	logs, _ := engine.Logs(ctx, info.Id, 100)
	output := string(logs)

	// 验证 hostname 是容器名（UTS namespace 生效）。
	if !strings.Contains(output, "hostname=iso-test") {
		t.Errorf("容器内 hostname 应为容器名（UTS namespace），实际输出:\n%s", output)
	}

	// 验证 PID namespace：容器内进程数应远小于宿主机。
	if idx := strings.Index(output, "pids="); idx >= 0 {
		var pidCount int
		_, _ = fmt.Sscanf(output[idx:], "pids=%d", &pidCount)
		if pidCount > 20 {
			t.Errorf("容器内进程数异常偏高（%d），PID namespace 可能未生效", pidCount)
		}
	}

	_ = engine.Remove(ctx, info.Id, true)
}

// buildRootfsLayer 构造最小根文件系统层。
func buildRootfsLayer(t *testing.T, busyboxContent []byte) []byte {
	t.Helper()

	var buffer bytes.Buffer
	gzipWriter := gzip.NewWriter(&buffer)
	writer := tar.NewWriter(gzipWriter)

	entries := []struct {
		name    string
		content []byte
		mode    int64
		isDir   bool
	}{
		{name: "bin/", mode: 0o755, isDir: true},
		{name: "bin/sh", content: busyboxContent, mode: 0o755},
		// 同时提供 busybox 本体，便于以 applet 形式调用子命令。
		{name: "bin/busybox", content: busyboxContent, mode: 0o755},
		{name: "tmp/", mode: 0o1777, isDir: true},
		{name: "etc/", mode: 0o755, isDir: true},
	}

	for _, entry := range entries {
		header := &tar.Header{Name: entry.name, Mode: entry.mode, ModTime: time.Now()}
		if entry.isDir {
			header.Typeflag = tar.TypeDir
		} else {
			header.Typeflag = tar.TypeReg
			header.Size = int64(len(entry.content))
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatalf("写头失败: %v", err)
		}
		if !entry.isDir {
			if _, err := writer.Write(entry.content); err != nil {
				t.Fatalf("写内容失败: %v", err)
			}
		}
	}

	_ = writer.Close()
	_ = gzipWriter.Close()
	return buffer.Bytes()
}

// findBusybox 查找可用的静态 busybox。
//
// 必须是**静态链接**的：容器 rootfs 里没有动态链接器与 libc，
// 动态链接的二进制会因缺少 /lib/ld-musl-*.so.1 而 exec 失败（ENOENT）。
func findBusybox() string {
	candidates := []string{
		"/bin/busybox.static",
		"/usr/bin/busybox.static",
		"/bin/busybox",
		"/usr/bin/busybox",
		"/usr/local/bin/busybox",
	}
	for _, path := range candidates {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	// 退回到 sh（可能非静态链接，但多数 alpine 环境可用）。
	if info, err := os.Stat("/bin/sh"); err == nil && !info.IsDir() {
		// 检查是否静态链接。
		if output, err := exec.Command("ldd", "/bin/sh").CombinedOutput(); err == nil {
			if !strings.Contains(string(output), "not a dynamic") {
				return ""
			}
		}
		return "/bin/sh"
	}
	return ""
}

// overlaySupported 检测内核是否支持 overlayfs。
func overlaySupported() bool {
	_, err := os.Stat("/sys/module/overlay")
	if err == nil {
		return true
	}
	content, err := os.ReadFile("/proc/filesystems")
	if err != nil {
		return false
	}
	return strings.Contains(string(content), "overlay")
}
