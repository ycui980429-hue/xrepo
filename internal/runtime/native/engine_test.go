package native

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeResolver 测试用镜像解析器。
type fakeResolver struct {
	// layers 层摘要到内容的映射。
	layers map[string][]byte
	// meta 镜像元信息。
	meta *ImageMeta
}

// Resolve 返回预置的元信息。
func (f *fakeResolver) Resolve(ctx context.Context, reference string) (*ImageMeta, error) {
	if f.meta == nil {
		return nil, errors.New("镜像不存在")
	}
	return f.meta, nil
}

// OpenLayer 返回预置的层内容。
func (f *fakeResolver) OpenLayer(ctx context.Context, digest string) (io.ReadCloser, error) {
	content, ok := f.layers[digest]
	if !ok {
		return nil, errors.New("层不存在")
	}
	return io.NopCloser(bytes.NewReader(content)), nil
}

// HasImage 判断镜像是否存在。
func (f *fakeResolver) HasImage(ctx context.Context, reference string) bool {
	return f.meta != nil
}

// buildLayer 构造一个最小可用的层 tar。
func buildLayer(t *testing.T, files map[string]string) []byte {
	t.Helper()

	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)

	// 目录必须显式写入，便于验证目录创建逻辑。
	written := make(map[string]bool)
	for name, content := range files {
		dir := filepath.Dir(name)
		if dir != "." && !written[dir] {
			if err := writer.WriteHeader(&tar.Header{
				Name: dir + "/", Mode: 0o755, Typeflag: tar.TypeDir,
			}); err != nil {
				t.Fatalf("写目录头失败: %v", err)
			}
			written[dir] = true
		}
		if err := writer.WriteHeader(&tar.Header{
			Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("写文件头失败: %v", err)
		}
		if _, err := writer.Write([]byte(content)); err != nil {
			t.Fatalf("写文件内容失败: %v", err)
		}
	}
	_ = writer.Close()
	return buffer.Bytes()
}

// buildGzipLayer 构造 gzip 压缩的层。
func buildGzipLayer(t *testing.T, files map[string]string) []byte {
	t.Helper()

	raw := buildLayer(t, files)
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write(raw); err != nil {
		t.Fatalf("压缩失败: %v", err)
	}
	_ = writer.Close()
	return buffer.Bytes()
}

// TestSupportedPlatform 验证平台判定。
//
// 这是整个引擎最重要的前提：macOS 没有 Linux 内核能力，必须明确拒绝。
func TestSupportedPlatform(t *testing.T) {
	err := CheckSupport()

	if runtime.GOOS == "linux" {
		if err != nil {
			t.Fatalf("Linux 上应支持自研引擎: %v", err)
		}
		return
	}

	if err == nil {
		t.Fatalf("%s 上不应报告支持容器", runtime.GOOS)
	}
	// 错误信息必须给出可操作的方案，而不是只说不支持。
	message := err.Error()
	for _, keyword := range []string{"namespace", "Linux"} {
		if !strings.Contains(message, keyword) {
			t.Errorf("错误信息应提到 %q，实际: %s", keyword, message)
		}
	}
}

// TestIsInitStage 验证 init 阶段识别。
//
// 说明：init 阶段只在 Linux 上存在（依赖 pivot_root），
// 非 Linux 平台的 IsInitStage 恒为 false，这是有意为之——
// 保证容器逻辑不会被误触发。
func TestIsInitStage(t *testing.T) {
	if runtime.GOOS != "linux" {
		if IsInitStage([]string{"xrepo", "__native_init__"}) {
			t.Fatal("非 Linux 平台不应识别 init 阶段")
		}
		return
	}

	cases := []struct {
		name string
		args []string
		want bool
	}{
		{name: "正常命令", args: []string{"xrepo", "serve"}, want: false},
		{name: "init 阶段", args: []string{"xrepo", "__native_init__", "rootfs=/x"}, want: true},
		{name: "无参数", args: []string{"xrepo"}, want: false},
		{name: "空参数", args: nil, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsInitStage(tc.args); got != tc.want {
				t.Fatalf("期望 %v，实际 %v", tc.want, got)
			}
		})
	}
}

// TestPickEnv 验证环境变量合并。
func TestPickEnv(t *testing.T) {
	spec := &ContainerSpec{
		Name: "test-ct",
		Env:  []string{"FOO=override", "BAR=user"},
	}
	meta := &ImageMeta{
		Env: []string{"FOO=image", "BAZ=image-only", "PATH=/custom"},
	}

	env := pickEnv(spec, meta)
	envMap := make(map[string]string, len(env))
	for _, item := range env {
		if idx := strings.Index(item, "="); idx > 0 {
			envMap[item[:idx]] = item[idx+1:]
		}
	}

	// 用户变量应覆盖镜像变量。
	if envMap["FOO"] != "override" {
		t.Fatalf("用户变量应覆盖镜像变量，实际 %s", envMap["FOO"])
	}
	if envMap["BAR"] != "user" {
		t.Fatalf("用户独有变量应保留，实际 %s", envMap["BAR"])
	}
	if envMap["BAZ"] != "image-only" {
		t.Fatalf("镜像独有变量应保留，实际 %s", envMap["BAZ"])
	}
	// 默认变量必须在场。
	for _, key := range []string{"PATH", "HOSTNAME", "HOME"} {
		if envMap[key] == "" {
			t.Fatalf("缺少默认变量 %s", key)
		}
	}
	if envMap["HOSTNAME"] != "test-ct" {
		t.Fatalf("HOSTNAME 应为容器名，实际 %s", envMap["HOSTNAME"])
	}
}

// TestPickEntrypointAndCommand 验证命令拼接语义。
func TestPickEntrypointAndCommand(t *testing.T) {
	meta := &ImageMeta{
		Entrypoint: []string{"/docker-entrypoint.sh"},
		Cmd:        []string{"nginx", "-g", "daemon off;"},
	}

	// 未覆盖：使用镜像默认值。
	spec := &ContainerSpec{}
	if got := pickEntrypoint(spec, meta); got[0] != "/docker-entrypoint.sh" {
		t.Fatalf("应使用镜像 entrypoint，实际 %v", got)
	}
	if got := pickCommand(spec, meta); got[0] != "nginx" {
		t.Fatalf("应使用镜像 cmd，实际 %v", got)
	}

	// 用户覆盖。
	overridden := &ContainerSpec{Command: []string{"sh"}, Entrypoint: []string{"/bin/sh"}}
	if got := pickEntrypoint(overridden, meta); got[0] != "/bin/sh" {
		t.Fatalf("应使用用户 entrypoint，实际 %v", got)
	}
	if got := pickCommand(overridden, meta); got[0] != "sh" {
		t.Fatalf("应使用用户 cmd，实际 %v", got)
	}
}

// TestResourceLimitsIsZero 验证零值判定。
func TestResourceLimitsIsZero(t *testing.T) {
	if !(ResourceLimits{}).IsZero() {
		t.Fatal("空限制应判定为零值")
	}
	if (ResourceLimits{CpuLimit: 1}).IsZero() {
		t.Fatal("设置了 CPU 不应判定为零值")
	}
	if (ResourceLimits{MemoryLimitMb: 1}).IsZero() {
		t.Fatal("设置了内存不应判定为零值")
	}
}
