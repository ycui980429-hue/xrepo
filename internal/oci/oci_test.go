package oci

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testLayerContent 测试用层内容（模拟未压缩 tar）。
var testLayerContent = []byte("fake-layer-tar-content-for-xrepo-tests")

// testImageConfig 测试用镜像配置 JSON。
func testImageConfig(arch, osName string) []byte {
	config := map[string]any{
		"architecture": arch,
		"os":           osName,
		"created":      "2024-01-01T00:00:00Z",
		"config": map[string]any{
			"Env":        []string{"PATH=/usr/local/bin"},
			"Entrypoint": []string{"/bin/sh"},
		},
		"rootfs": map[string]any{
			"type":     "layers",
			"diff_ids": []string{"sha256:0000000000000000000000000000000000000000000000000000000000000000"},
		},
	}
	raw, _ := json.Marshal(config)
	return raw
}

// TestSplitRepoTag 覆盖镜像引用拆分。
func TestSplitRepoTag(t *testing.T) {
	cases := []struct {
		ref        string
		repository string
		tag        string
	}{
		{ref: "nginx:1.25", repository: "nginx", tag: "1.25"},
		{ref: "library/nginx", repository: "library/nginx", tag: "latest"},
		{ref: "localhost:5000/library/nginx:1.0", repository: "localhost:5000/library/nginx", tag: "1.0"},
		{ref: "nginx@sha256:abc", repository: "nginx", tag: "latest"},
	}

	for _, tc := range cases {
		t.Run(tc.ref, func(t *testing.T) {
			repository, tag := SplitRepoTag(tc.ref)
			if repository != tc.repository || tag != tc.tag {
				t.Fatalf("拆分错误: 期望 (%s, %s)，实际 (%s, %s)",
					tc.repository, tc.tag, repository, tag)
			}
		})
	}
}

// TestNormalizeRepositoryName 覆盖仓库名规范化。
func TestNormalizeRepositoryName(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{input: "nginx", want: "library/nginx"},
		{input: "library/nginx", want: "library/nginx"},
		{input: "/library/nginx/", want: "library/nginx"},
		{input: "docker.io/library/nginx", want: "library/nginx"},
		{input: "localhost:5000/team/api", want: "team/api"},
	}

	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			if got := normalizeRepositoryName(tc.input); got != tc.want {
				t.Fatalf("期望 %s，实际 %s", tc.want, got)
			}
		})
	}
}

// TestMediaTypeHelpers 覆盖媒体类型判断。
func TestMediaTypeHelpers(t *testing.T) {
	if !IsManifestMediaType(MediaTypeOCIManifest) {
		t.Fatal("OCI manifest 应识别为 manifest")
	}
	if !IsManifestMediaType(MediaTypeDockerManifest) {
		t.Fatal("Docker manifest 应识别为 manifest")
	}
	if IsManifestMediaType(MediaTypeOCIIndex) {
		t.Fatal("index 不应识别为 manifest")
	}
	if !IsIndexMediaType(MediaTypeOCIIndex) {
		t.Fatal("OCI index 应识别为 index")
	}
	if !IsLayerMediaType(MediaTypeOCILayerGzip) {
		t.Fatal("gzip 层应识别为层")
	}
	if !IsConfigMediaType(MediaTypeOCIConfig) {
		t.Fatal("OCI config 应识别为配置")
	}

	if got := KindOf(MediaTypeOCIIndex); got != "index" {
		t.Fatalf("KindOf 错误: %s", got)
	}
	if got := KindOf(MediaTypeOCILayer); got != "imageLayer" {
		t.Fatalf("KindOf 错误: %s", got)
	}
}

// buildDockerArchive 构造一个 docker save 结构的 tar 归档字节。
func buildDockerArchive(t *testing.T, repoTag, arch string) []byte {
	t.Helper()

	layer := testLayerContent
	layerDigest, _ := digestOfBytes(layer)
	config := testImageConfig(arch, "linux")
	configDigest, _ := digestOfBytes(config)

	layerDir := strings.TrimPrefix(layerDigest, "sha256:")
	configName := strings.TrimPrefix(configDigest, "sha256:") + ".json"

	manifest := []map[string]any{{
		"Config":   configName,
		"RepoTags": []string{repoTag},
		"Layers":   []string{layerDir + "/layer.tar"},
	}}
	manifestRaw, _ := json.Marshal(manifest)

	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)

	write := func(name string, content []byte) {
		if err := writer.WriteHeader(&tar.Header{
			Name: name, Mode: 0o640, Size: int64(len(content)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("写归档头失败: %v", err)
		}
		if _, err := writer.Write(content); err != nil {
			t.Fatalf("写归档内容失败: %v", err)
		}
	}

	write("manifest.json", manifestRaw)
	write(configName, config)
	write(layerDir+"/layer.tar", layer)
	write(layerDir+"/VERSION", []byte("1.0"))

	if err := writer.Close(); err != nil {
		t.Fatalf("关闭归档失败: %v", err)
	}
	return buffer.Bytes()
}

// TestParseDockerArchive 验证 docker save 归档解析。
func TestParseDockerArchive(t *testing.T) {
	archiveBytes := buildDockerArchive(t, "library/nginx:1.25", "amd64")
	workDir := t.TempDir()

	archive, err := ExtractArchive(bytes.NewReader(archiveBytes), workDir)
	if err != nil {
		t.Fatalf("解析归档失败: %v", err)
	}

	if archive.Format != FormatDockerArchive {
		t.Fatalf("格式识别错误: %s", archive.Format)
	}
	if len(archive.Images) != 1 {
		t.Fatalf("镜像数量错误: %d", len(archive.Images))
	}

	image := archive.Images[0]
	if image.Repository != "library/nginx" {
		t.Fatalf("仓库名错误: %s", image.Repository)
	}
	if image.Tag != "1.25" {
		t.Fatalf("标签错误: %s", image.Tag)
	}
	if image.RootMediaType != MediaTypeOCIManifest {
		t.Fatalf("顶层媒体类型应归一化为 OCI manifest: %s", image.RootMediaType)
	}
	if image.Platform == nil || image.Platform.Architecture != "amd64" {
		t.Fatalf("平台解析错误: %+v", image.Platform)
	}
	if len(image.Manifests) != 1 {
		t.Fatalf("manifest 数量错误: %d", len(image.Manifests))
	}
	if len(image.Manifests[0].Layers) != 1 {
		t.Fatalf("层数量错误: %d", len(image.Manifests[0].Layers))
	}

	// 归档必须登记全部 blob 路径。
	paths := archive.BlobPaths()
	if len(paths) < 3 {
		t.Fatalf("blob 数量应至少为 3（manifest/config/layer），实际 %d", len(paths))
	}
	for digest, path := range paths {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("blob 文件不可读 %s: %v", digest, err)
		}
	}
	if archive.TotalBytes <= 0 {
		t.Fatalf("总字节数应大于 0，实际 %d", archive.TotalBytes)
	}
}

// buildOCILayout 构造一个 OCI Image Layout 的 tar 归档。
func buildOCILayout(t *testing.T, repository, tag, arch string) []byte {
	t.Helper()

	layer := testLayerContent
	layerDigest, _ := digestOfBytes(layer)
	config := testImageConfig(arch, "linux")
	configDigest, _ := digestOfBytes(config)

	manifest := Manifest{
		SchemaVersion: 2,
		MediaType:     MediaTypeOCIManifest,
		Config: Descriptor{
			MediaType: MediaTypeOCIConfig,
			Digest:    configDigest,
			Size:      int64(len(config)),
		},
		Layers: []Descriptor{{
			MediaType: MediaTypeOCILayer,
			Digest:    layerDigest,
			Size:      int64(len(layer)),
		}},
	}
	manifestRaw, _ := json.Marshal(manifest)
	manifestDigest, _ := digestOfBytes(manifestRaw)

	index := Index{
		SchemaVersion: 2,
		MediaType:     MediaTypeOCIIndex,
		Manifests: []Descriptor{{
			MediaType: MediaTypeOCIManifest,
			Digest:    manifestDigest,
			Size:      int64(len(manifestRaw)),
			Annotations: map[string]string{
				"org.opencontainers.image.ref.name": tag,
				"io.xrepo.repository":               repository,
				"io.xrepo.tag":                      tag,
			},
		}},
	}
	indexRaw, _ := json.Marshal(index)

	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)

	write := func(name string, content []byte) {
		if err := writer.WriteHeader(&tar.Header{
			Name: name, Mode: 0o640, Size: int64(len(content)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("写归档头失败: %v", err)
		}
		if _, err := writer.Write(content); err != nil {
			t.Fatalf("写归档内容失败: %v", err)
		}
	}

	blobPath := func(digest string) string {
		parts := strings.SplitN(digest, ":", 2)
		return filepath.ToSlash(filepath.Join("blobs", parts[0], parts[1]))
	}

	write("oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))
	write("index.json", indexRaw)
	write(blobPath(manifestDigest), manifestRaw)
	write(blobPath(configDigest), config)
	write(blobPath(layerDigest), layer)

	if err := writer.Close(); err != nil {
		t.Fatalf("关闭归档失败: %v", err)
	}
	return buffer.Bytes()
}

// TestParseOCILayout 验证 OCI Layout 归档解析。
func TestParseOCILayout(t *testing.T) {
	archiveBytes := buildOCILayout(t, "library/redis", "7.2", "arm64")
	workDir := t.TempDir()

	archive, err := ExtractArchive(bytes.NewReader(archiveBytes), workDir)
	if err != nil {
		t.Fatalf("解析归档失败: %v", err)
	}

	if archive.Format != FormatOCILayout {
		t.Fatalf("格式识别错误: %s", archive.Format)
	}
	if len(archive.Images) != 1 {
		t.Fatalf("镜像数量错误: %d", len(archive.Images))
	}
	image := archive.Images[0]
	if image.Repository != "library/redis" || image.Tag != "7.2" {
		t.Fatalf("仓库或标签错误: %s:%s", image.Repository, image.Tag)
	}
	if image.Platform == nil || image.Platform.Architecture != "arm64" {
		t.Fatalf("平台解析错误: %+v", image.Platform)
	}
	if archive.BlobCount != 3 {
		t.Fatalf("blob 数量应为 3，实际 %d", archive.BlobCount)
	}
}

// TestExtractRejectsPathTraversal 验证归档路径穿越被拒绝。
func TestExtractRejectsPathTraversal(t *testing.T) {
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)

	if err := writer.WriteHeader(&tar.Header{
		Name: "../../etc/passwd", Mode: 0o640, Size: 4, Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatalf("写归档头失败: %v", err)
	}
	if _, err := writer.Write([]byte("evil")); err != nil {
		t.Fatalf("写归档内容失败: %v", err)
	}
	_ = writer.Close()

	workDir := t.TempDir()
	if _, err := ExtractArchive(bytes.NewReader(buffer.Bytes()), workDir); err == nil {
		t.Fatal("路径穿越归档应被拒绝")
	}

	// 确认文件未逃逸到工作目录之外。
	if _, err := os.Stat(filepath.Join(workDir, "..", "etc", "passwd")); err == nil {
		t.Fatal("文件不应被写出到工作目录之外")
	}
}

// TestExtractRejectsSymlink 验证归档内符号链接被拒绝。
func TestExtractRejectsSymlink(t *testing.T) {
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)

	if err := writer.WriteHeader(&tar.Header{
		Name: "evil-link", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink,
	}); err != nil {
		t.Fatalf("写归档头失败: %v", err)
	}
	_ = writer.Close()

	if _, err := ExtractArchive(bytes.NewReader(buffer.Bytes()), t.TempDir()); err == nil {
		t.Fatal("符号链接归档应被拒绝")
	}
}

// TestExtractRejectsUnknownFormat 验证无法识别的归档被拒绝。
func TestExtractRejectsUnknownFormat(t *testing.T) {
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	if err := writer.WriteHeader(&tar.Header{
		Name: "readme.txt", Mode: 0o640, Size: 4, Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatalf("写归档头失败: %v", err)
	}
	if _, err := writer.Write([]byte("none")); err != nil {
		t.Fatalf("写归档内容失败: %v", err)
	}
	_ = writer.Close()

	if _, err := ExtractArchive(bytes.NewReader(buffer.Bytes()), t.TempDir()); err == nil {
		t.Fatal("无法识别的归档应被拒绝")
	}
}

// TestExportOCILayoutRoundTrip 验证导出为 OCI Layout 后可再次解析（往返一致性）。
func TestExportOCILayoutRoundTrip(t *testing.T) {
	// 先构造 OCI Layout 并解析，得到归档与 blob 路径。
	sourceBytes := buildOCILayout(t, "library/nginx", "1.25", "amd64")
	sourceDir := t.TempDir()
	source, err := ExtractArchive(bytes.NewReader(sourceBytes), sourceDir)
	if err != nil {
		t.Fatalf("解析源归档失败: %v", err)
	}

	image := source.Images[0]
	exportSource := &FileExportSource{
		RootManifestRaw: image.RootRaw,
		RootMediaType:   image.RootMediaType,
		Blobs:           source.BlobPaths(),
		Resolved:        flattenBlobDigests(source.BlobPaths()),
	}

	var exported bytes.Buffer
	if err := Export(&exported, exportSource, ExportOptions{
		Format:     ExportOCILayout,
		Repository: image.Repository,
		Tag:        image.Tag,
	}); err != nil {
		t.Fatalf("导出失败: %v", err)
	}

	// 重新解析导出结果，验证镜像信息一致。
	targetDir := t.TempDir()
	target, err := ExtractArchive(bytes.NewReader(exported.Bytes()), targetDir)
	if err != nil {
		t.Fatalf("解析导出结果失败: %v", err)
	}
	if len(target.Images) != 1 {
		t.Fatalf("导出后镜像数量错误: %d", len(target.Images))
	}
	if target.Images[0].Repository != "library/nginx" || target.Images[0].Tag != "1.25" {
		t.Fatalf("导出后仓库信息错误: %s:%s",
			target.Images[0].Repository, target.Images[0].Tag)
	}
	if target.Images[0].RootDigest != image.RootDigest {
		t.Fatalf("导出后摘要变化: %s → %s", image.RootDigest, target.Images[0].RootDigest)
	}
}

// TestExportDockerArchiveRoundTrip 验证导出为 docker-archive 后可再次解析。
func TestExportDockerArchiveRoundTrip(t *testing.T) {
	sourceBytes := buildOCILayout(t, "library/busybox", "1.36", "amd64")
	sourceDir := t.TempDir()
	source, err := ExtractArchive(bytes.NewReader(sourceBytes), sourceDir)
	if err != nil {
		t.Fatalf("解析源归档失败: %v", err)
	}

	image := source.Images[0]
	exportSource := &FileExportSource{
		RootManifestRaw: image.RootRaw,
		RootMediaType:   image.RootMediaType,
		Blobs:           source.BlobPaths(),
		Resolved:        flattenBlobDigests(source.BlobPaths()),
	}

	var exported bytes.Buffer
	if err := Export(&exported, exportSource, ExportOptions{
		Format:     ExportDockerArchive,
		Repository: image.Repository,
		Tag:        image.Tag,
	}); err != nil {
		t.Fatalf("导出失败: %v", err)
	}

	targetDir := t.TempDir()
	target, err := ExtractArchive(bytes.NewReader(exported.Bytes()), targetDir)
	if err != nil {
		t.Fatalf("解析导出结果失败: %v", err)
	}
	if target.Format != FormatDockerArchive {
		t.Fatalf("格式识别错误: %s", target.Format)
	}
	if len(target.Images) != 1 {
		t.Fatalf("镜像数量错误: %d", len(target.Images))
	}
	if target.Images[0].Repository != "library/busybox" || target.Images[0].Tag != "1.36" {
		t.Fatalf("导出后仓库信息错误: %s:%s",
			target.Images[0].Repository, target.Images[0].Tag)
	}
}

// TestExportRejectsIndexForDockerArchive 验证多架构索引不能导出为 docker-archive。
func TestExportRejectsIndexForDockerArchive(t *testing.T) {
	indexRaw, _ := json.Marshal(Index{
		SchemaVersion: 2,
		MediaType:     MediaTypeOCIIndex,
		Manifests:     []Descriptor{},
	})

	source := &FileExportSource{
		RootManifestRaw: indexRaw,
		RootMediaType:   MediaTypeOCIIndex,
		Blobs:           map[string]string{},
		Resolved:        []string{},
	}

	var buffer bytes.Buffer
	err := Export(&buffer, source, ExportOptions{
		Format:     ExportDockerArchive,
		Repository: "library/nginx",
		Tag:        "latest",
	})
	if err == nil {
		t.Fatal("多架构索引导出 docker-archive 应报错")
	}
}

// flattenBlobDigests 把 blob 路径映射的键收集为切片。
func flattenBlobDigests(blobs map[string]string) []string {
	out := make([]string, 0, len(blobs))
	for digest := range blobs {
		out = append(out, digest)
	}
	return out
}
