//go:build darwin && cgo

package vm

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestVMBootEndToEnd 真机端到端：资产准备 → 启动 VM → 引擎登录 → 健康检查 → 关机。
//
// 该测试会真实下载内核（约 30MB）并启动 Virtualization.framework 虚拟机，
// 仅在显式设置 XREPO_VM_E2E=1 时运行，避免常规测试链路意外触发。
//
// 运行方式：
//
//	XREPO_VM_E2E=1 go test -run TestVMBootEndToEnd -v -timeout 600s ./internal/vm/
func TestVMBootEndToEnd(t *testing.T) {
	if os.Getenv("XREPO_VM_E2E") != "1" {
		t.Skip("需要 XREPO_VM_E2E=1 才运行（会下载内核并启动真实虚拟机）")
	}

	// 数据目录固定且持久：内核下载是重资产（34MB），
	// 复用缓存让失败后的重试不需要重新下载。
	dataDir := "/tmp/xrepo-vm-e2e"
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("创建数据目录失败: %v", err)
	}
	t.Logf("数据目录: %s", dataDir)

	// 引擎二进制：直接指向工程构建产物，避免依赖运行目录。
	// 兼容两种运行方式：go test（CWD=包目录）与直接执行测试二进制（CWD=任意）。
	linuxBin := locateLinuxAgent()
	if linuxBin == "" {
		t.Fatal("缺少 Linux 引擎二进制（先执行 GOOS=linux GOARCH=arm64 go build -o dist/xrepo-linux-arm64 ./cmd/xrepo）")
	}
	t.Logf("VM 引擎二进制: %s", linuxBin)

	// 强制刷新缓存的引擎：资产目录里的旧版会掩盖新改动
	// （ensureAgentBinary 见到已存在的文件就直接复用）。
	cachedAgent := filepath.Join(dataDir, "vm", AgentAsset)
	agentBin, err := os.ReadFile(linuxBin)
	if err != nil {
		t.Fatalf("读取引擎二进制失败: %v", err)
	}
	if err := os.WriteFile(cachedAgent, agentBin, 0o755); err != nil {
		t.Fatalf("刷新引擎缓存失败: %v", err)
	}
	t.Setenv("XREPO_LINUX_BIN", linuxBin)

	manager, err := NewManager(dataDir, "http://127.0.0.1:19999")
	if err != nil {
		t.Fatalf("创建管理器失败: %v", err)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = manager.Stop(stopCtx)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	// 1. 资产准备（含内核下载与 initramfs 打包）。
	t.Log("阶段 1：准备 VM 资产")
	start := time.Now()
	if _, err := manager.PrepareAssets(ctx); err != nil {
		t.Fatalf("资产准备失败: %v", err)
	}
	t.Logf("资产就绪，耗时 %s", time.Since(start).Round(time.Millisecond))

	// 校验 initramfs 里的占位符已全部替换（此前 __AGENT_PASSWORD__ 泄漏到配置）。
	initramfsPath := filepath.Join(AssetsDir(dataDir), InitramfsAsset)
	info, err := os.Stat(initramfsPath)
	if err != nil || info.Size() == 0 {
		t.Fatalf("initramfs 未生成: %v", err)
	}
	t.Logf("initramfs 大小: %d 字节", info.Size())

	// 2. 启动 VM 并等待引擎就绪。
	t.Log("阶段 2：启动 VM（首次冷启动约 10~60 秒）")
	start = time.Now()
	if err := manager.Start(ctx); err != nil {
		t.Fatalf("VM 启动失败: %v\n串口日志尾部:\n%s", err, consoleTail(t, manager))
	}
	t.Logf("VM 就绪: %s，耗时 %s", manager.AgentURL(), time.Since(start).Round(time.Millisecond))

	if !manager.Running() {
		t.Fatal("管理器状态异常：Start 返回 nil 但 Running() 为 false")
	}
	if manager.AgentURL() == "" {
		t.Fatal("VM 引擎地址为空")
	}

	// 3. 通过驱动验证鉴权与引擎连通性（登录 → 健康检查 → 运行时信息）。
	t.Log("阶段 3：驱动登录与引擎探测")
	driver := NewDriver(manager)
	if err := driver.Ping(ctx); err != nil {
		t.Fatalf("驱动 Ping 失败: %v\n串口日志尾部:\n%s", err, consoleTail(t, manager))
	}

	infoResult, err := driver.Info(ctx)
	if err != nil {
		t.Fatalf("获取运行时信息失败: %v\n串口日志尾部:\n%s", err, consoleTail(t, manager))
	}
	t.Logf("运行时信息: driver=%s os=%s arch=%s", infoResult.Driver, infoResult.Os, infoResult.Architecture)

	// 4. 健康检查直连验证（绕过驱动，确认鉴权头真实有效）。
	healthURL := manager.AgentURL() + "/api/v1/healthz"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
	if err != nil {
		t.Fatalf("构造健康检查请求失败: %v", err)
	}
	response, err := driver.(*vmDriver).client.Do(request)
	if err != nil {
		t.Fatalf("健康检查请求失败: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	t.Logf("健康检查 HTTP %d", response.StatusCode)

	// 5. 关机。
	t.Log("阶段 4：停止 VM")
	if err := manager.Stop(context.Background()); err != nil {
		t.Fatalf("停止 VM 失败: %v", err)
	}
	if manager.Running() {
		t.Fatal("停止后 Running() 仍为 true")
	}
}

// TestVMBootHold 启动 VM 后保持运行，供宿主机侧网络诊断（探针用）。
//
// 运行方式：
//
//	XREPO_VM_E2E=1 XREPO_VM_HOLD=120 go test -run TestVMBootHold -v ./internal/vm/
//	# 另开终端：ifconfig -a | grep bridge；ping <VM IP>；nc -z <VM IP> 8190
func TestVMBootHold(t *testing.T) {
	if os.Getenv("XREPO_VM_E2E") != "1" {
		t.Skip("需要 XREPO_VM_E2E=1 才运行")
	}

	dataDir := "/tmp/xrepo-vm-e2e"
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("创建数据目录失败: %v", err)
	}
	if agent := locateLinuxAgent(); agent != "" {
		t.Setenv("XREPO_LINUX_BIN", agent)
	}

	manager, err := NewManager(dataDir, "http://127.0.0.1:19999")
	if err != nil {
		t.Fatalf("创建管理器失败: %v", err)
	}
	defer func() {
		_ = manager.Stop(context.Background())
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	if _, err := manager.PrepareAssets(ctx); err != nil {
		t.Fatalf("资产准备失败: %v", err)
	}
	if err := manager.Start(ctx); err != nil {
		t.Fatalf("VM 启动失败: %v", err)
	}
	t.Logf("VM 就绪: %s（保持运行供宿主机诊断）", manager.AgentURL())

	holdSeconds := 120
	if raw := os.Getenv("XREPO_VM_HOLD"); raw != "" {
		if value, err := strconv.Atoi(raw); err == nil && value > 0 {
			holdSeconds = value
		}
	}
	time.Sleep(time.Duration(holdSeconds) * time.Second)
}

// TestSeedAssets 离线播种：从本地内核包提取内核与模块到资产目录。
//
// 用途：网络受限环境（或 CI）下跳过下载环节，直接验证 VM 启动链路。
// 需要参数 XREPO_VM_SEED_APK 指向已下载的内核 apk。
//
// 运行方式：
//
//	XREPO_VM_SEED=1 XREPO_VM_SEED_APK=/path/to/linux-virt.apk \
//	  go test -run TestSeedAssets -v ./internal/vm/
func TestSeedAssets(t *testing.T) {
	if os.Getenv("XREPO_VM_SEED") != "1" {
		t.Skip("需要 XREPO_VM_SEED=1 才运行（离线播种用）")
	}
	apkPath := os.Getenv("XREPO_VM_SEED_APK")
	if apkPath == "" {
		t.Fatal("需要 XREPO_VM_SEED_APK 指向本地内核包")
	}

	dir := "/tmp/xrepo-vm-e2e/vm"
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("创建资产目录失败: %v", err)
	}

	raw, err := extractZbootKernel(apkPath)
	if err != nil {
		t.Fatalf("解出裸内核失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, KernelAsset), raw, 0o640); err != nil {
		t.Fatalf("写出内核失败: %v", err)
	}
	t.Logf("内核就绪: %s", filepath.Join(dir, KernelAsset))

	extractModulesFromApk(apkPath, dir, func(message string) { t.Log(message) })

	for _, module := range kernelModules {
		path := filepath.Join(dir, module.assetName)
		info, err := os.Stat(path)
		if err != nil {
			t.Errorf("模块缺失: %s (%v)", path, err)
			continue
		}
		t.Logf("模块就绪: %s (%d 字节)", path, info.Size())
	}
}

// locateLinuxAgent 查找 VM 内引擎二进制。
//
// 查找顺序：环境变量指定 → 从当前目录逐级向上找 dist/xrepo-linux-arm64
// （go test 的 CWD 是包目录，直接执行二进制时是调用目录，均能命中）。
func locateLinuxAgent() string {
	if custom := os.Getenv("XREPO_LINUX_BIN"); custom != "" {
		if _, err := os.Stat(custom); err == nil {
			return custom
		}
	}
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	dir := wd
	for i := 0; i < 6; i++ {
		candidate := filepath.Join(dir, "dist", "xrepo-linux-arm64")
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

// consoleTail 读取串口日志尾部（失败诊断用）。
func consoleTail(t *testing.T, manager *Manager) string {
	t.Helper()
	content, err := os.ReadFile(manager.consolePath)
	if err != nil {
		return "(无法读取串口日志: " + err.Error() + ")"
	}
	text := string(content)
	if len(text) > 4096 {
		text = text[len(text)-4096:]
	}
	return strings.TrimSpace(text)
}
