//go:build linux

package native

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 层解包相关测试。
//
// 说明：unpackLayer / collectLowerDirs 等依赖 tar 解包与
// overlayfs 路径语义，这些逻辑只在 Linux 引擎中编译，
// 因此测试文件也带 linux 构建标签。
// 交叉验证方式：GOOS=linux go test -c 编译测试二进制，
// 在 Linux 机器上运行。

func TestUnpackLayer(t *testing.T) {
	targetDir := t.TempDir()
	layer := buildLayer(t, map[string]string{
		"etc/hostname":     "xrepo-container",
		"bin/sh":           "#!/bin/sh\n",
		"usr/share/doc/zh": "中文内容测试",
	})

	if err := unpackLayer(bytes.NewReader(layer), targetDir); err != nil {
		t.Fatalf("解包失败: %v", err)
	}

	// 校验文件内容与目录结构。
	for name, want := range map[string]string{
		"etc/hostname":     "xrepo-container",
		"bin/sh":           "#!/bin/sh\n",
		"usr/share/doc/zh": "中文内容测试",
	} {
		content, err := os.ReadFile(filepath.Join(targetDir, name))
		if err != nil {
			t.Fatalf("读取 %s 失败: %v", name, err)
		}
		if string(content) != want {
			t.Fatalf("%s 内容错误: %q", name, string(content))
		}
	}

	info, err := os.Stat(filepath.Join(targetDir, "etc"))
	if err != nil || !info.IsDir() {
		t.Fatalf("目录未创建: %v", err)
	}
}

// TestUnpackLayerRejectsTraversal 验证路径穿越被拒绝。
//
// 安全要求：恶意镜像不能通过 ../ 写出到容器目录之外，
// 否则可以覆盖宿主机任意文件。
func TestUnpackLayerRejectsTraversal(t *testing.T) {
	targetDir := t.TempDir()

	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	_ = writer.WriteHeader(&tar.Header{
		Name: "../../../etc/passwd", Mode: 0o644, Size: 4, Typeflag: tar.TypeReg,
	})
	_, _ = writer.Write([]byte("evil"))
	_ = writer.Close()

	err := unpackLayer(bytes.NewReader(buffer.Bytes()), targetDir)
	if err == nil {
		t.Fatal("路径穿越应被拒绝")
	}
	if !errors.Is(err, ErrLayerUnsafe) {
		t.Fatalf("应返回 ErrLayerUnsafe，实际 %v", err)
	}

	// 确认没有写出到容器目录之外。
	// 说明：../../ 从 t.TempDir() 出发会指向系统临时目录上层，
	// 因此应检查"解包目录的父目录"下没有出现 etc/passwd 被创建。
	escaped := filepath.Join(filepath.Dir(targetDir), "..", "..", "..", "etc", "passwd")
	if _, statErr := os.Stat(escaped); statErr == nil {
		content, _ := os.ReadFile(escaped)
		if strings.Contains(string(content), "evil") {
			t.Fatal("文件逃逸到容器目录之外，存在路径穿越漏洞")
		}
	}
}

// TestUnpackLayerRejectsAbsolutePath 验证绝对路径被拒绝。
func TestUnpackLayerRejectsAbsolutePath(t *testing.T) {
	targetDir := t.TempDir()

	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	_ = writer.WriteHeader(&tar.Header{
		Name: "/etc/shadow", Mode: 0o644, Size: 4, Typeflag: tar.TypeReg,
	})
	_, _ = writer.Write([]byte("evil"))
	_ = writer.Close()

	if err := unpackLayer(bytes.NewReader(buffer.Bytes()), targetDir); err == nil {
		t.Fatal("绝对路径应被拒绝")
	}
}

// TestUnpackLayerSymlink 验证符号链接创建。
func TestUnpackLayerSymlink(t *testing.T) {
	targetDir := t.TempDir()

	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	_ = writer.WriteHeader(&tar.Header{
		Name: "usr/bin/sh", Mode: 0o755, Size: 3, Typeflag: tar.TypeReg,
	})
	_, _ = writer.Write([]byte("#!/"))
	_ = writer.WriteHeader(&tar.Header{
		Name: "bin/sh", Linkname: "usr/bin/sh", Typeflag: tar.TypeSymlink,
	})
	_ = writer.Close()

	if err := unpackLayer(bytes.NewReader(buffer.Bytes()), targetDir); err != nil {
		t.Fatalf("解包失败: %v", err)
	}

	linkPath := filepath.Join(targetDir, "bin/sh")
	info, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatalf("符号链接未创建: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("应为符号链接，实际 %v", info.Mode())
	}
}

// TestUnpackLayerSkipsDevices 验证设备文件被跳过而非报错。
//
// 原因：部分基础镜像的 /dev 目录带有设备节点，运行时由引擎重新挂载 /dev，
// 因此解包阶段跳过即可，不应因此拒绝整个镜像（与 Docker 行为一致）。
func TestUnpackLayerSkipsDevices(t *testing.T) {
	targetDir := t.TempDir()

	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	_ = writer.WriteHeader(&tar.Header{
		Name: "dev/null", Typeflag: tar.TypeChar, Mode: 0o666,
	})
	_ = writer.WriteHeader(&tar.Header{
		Name: "etc/ok", Mode: 0o644, Size: 2, Typeflag: tar.TypeReg,
	})
	_, _ = writer.Write([]byte("ok"))
	_ = writer.Close()

	if err := unpackLayer(bytes.NewReader(buffer.Bytes()), targetDir); err != nil {
		t.Fatalf("设备文件应被跳过而不是报错: %v", err)
	}

	if _, err := os.Stat(filepath.Join(targetDir, "etc/ok")); err != nil {
		t.Fatal("后续文件应正常解包")
	}
}

// TestMaybeGunzip 验证 gzip 自动识别。
func TestMaybeGunzip(t *testing.T) {
	plain := []byte("plain tar content")
	compressed := buildGzipLayer(t, map[string]string{"a.txt": "hello"})

	// 未压缩内容应原样返回。
	reader, err := maybeGunzip(io.NopCloser(bytes.NewReader(plain)))
	if err != nil {
		t.Fatalf("处理未压缩内容失败: %v", err)
	}
	got, _ := io.ReadAll(reader)
	_ = reader.Close()
	if !bytes.Equal(got, plain) {
		t.Fatalf("未压缩内容不应被改动")
	}

	// gzip 内容应被解压。
	reader, err = maybeGunzip(io.NopCloser(bytes.NewReader(compressed)))
	if err != nil {
		t.Fatalf("处理 gzip 内容失败: %v", err)
	}
	decompressed, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		t.Fatalf("读取解压内容失败: %v", err)
	}
	// 解压后应是合法 tar。
	if _, err := tar.NewReader(bytes.NewReader(decompressed)).Next(); err != nil {
		t.Fatalf("解压结果不是合法 tar: %v", err)
	}
}

// TestLayerDirName 验证层目录命名。
func TestLayerDirName(t *testing.T) {
	name := layerDirName(3, "sha256:abcdef1234567890abcdef")
	if !strings.HasPrefix(name, "003-") {
		t.Fatalf("应带三位序号前缀，实际 %s", name)
	}
	if strings.Contains(name, "sha256") {
		t.Fatalf("不应包含算法前缀，实际 %s", name)
	}
	if len(name) > 24 {
		t.Fatalf("目录名过长: %s", name)
	}
}

// TestCollectLowerDirsOrder 验证叠加顺序。
//
// 关键语义：overlayfs 的 lowerdir 列表中靠前的优先级更高。
// 镜像的"上层覆盖下层"必须体现为"序号大的排在前面"。
func TestCollectLowerDirsOrder(t *testing.T) {
	layersDir := t.TempDir()
	for _, name := range []string{"000-aaa", "001-bbb", "002-ccc"} {
		if err := os.MkdirAll(filepath.Join(layersDir, name), 0o750); err != nil {
			t.Fatalf("创建目录失败: %v", err)
		}
	}

	dirs, err := collectLowerDirs(layersDir)
	if err != nil {
		t.Fatalf("收集失败: %v", err)
	}
	if len(dirs) != 3 {
		t.Fatalf("应收集 3 层，实际 %d", len(dirs))
	}

	// 最后一个（002）应排最前，第一个（000）排最后。
	if !strings.Contains(dirs[0], "002-ccc") {
		t.Fatalf("最新层应优先，实际首位 %s", dirs[0])
	}
	if !strings.Contains(dirs[2], "000-aaa") {
		t.Fatalf("最底层应最后，实际末位 %s", dirs[2])
	}
}

// TestCollectLowerDirsEmpty 验证空目录报错。
func TestCollectLowerDirsEmpty(t *testing.T) {
	if _, err := collectLowerDirs(t.TempDir()); !errors.Is(err, ErrNoLayers) {
		t.Fatalf("空目录应返回 ErrNoLayers，实际 %v", err)
	}
}

// TestSanitizeCgroupName 验证 cgroup 目录名净化。
func TestSanitizeCgroupName(t *testing.T) {
	cases := map[string]string{
		"web-01": "web-01",
		"web_01": "web_01",
		"web.01": "web.01",
		"web 01": "web-01",
		"web/01": "web-01",
		"":       "container",
	}

	for input, want := range cases {
		if got := sanitizeCgroupName(input); got != want {
			t.Fatalf("%q 期望 %q，实际 %q", input, want, got)
		}
	}
}

// TestParseStatFields 验证 /proc/stat 解析。
//
// 关键点：comm 字段可能含空格与括号，必须从最后一个 ')' 后解析。
func TestParseStatFields(t *testing.T) {
	line := "1234 (my process (v2)) S 1 1234 1234 0 -1 4194304 100 0 0 0 " +
		"50 30 0 0 20 0 4 0 12345 1000000 200 18446744073709551615"
	fields := parseStatFields(line)

	if len(fields) < 20 {
		t.Fatalf("字段解析过少: %d", len(fields))
	}
	if fields[0] != "S" {
		t.Fatalf("state 应解析为 S，实际 %s", fields[0])
	}
}
