// Command mkarchive 生成用于测试的镜像归档文件。
//
// 用途：在没有 Docker 守护进程的信创内网或 CI 环境中，快速生成
// 与 `docker save` 结构一致（或 OCI Image Layout）的归档，用于验证
// xrepo 的导入导出链路。
//
// 用法：
//
//	go run ./test/tools/mkarchive -repo library/demo -tag v1 \
//	  -format docker -arch amd64 -out /tmp/demo.tar
//
// 生成内容包含一个可解包的 layer.tar、一个合法的镜像配置 JSON，
// 以及 manifest.json / repositories（docker 格式）或 index.json（OCI 格式）。
package main

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
)

// dockerManifestEntry docker save 的 manifest.json 元素。
type dockerManifestEntry struct {
	Config   string   `json:"Config"`
	RepoTags []string `json:"RepoTags"`
	Layers   []string `json:"Layers"`
}

// descriptor OCI 描述符。
type descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// ociManifest OCI manifest。
type ociManifest struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType"`
	Config        descriptor   `json:"config"`
	Layers        []descriptor `json:"layers"`
}

// ociIndex OCI index。
type ociIndex struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType"`
	Manifests     []descriptor `json:"manifests"`
}

// main 程序入口。
func main() {
	var (
		repository = flag.String("repo", "library/demo", "仓库名，如 library/nginx")
		tag        = flag.String("tag", "v1", "标签名")
		format     = flag.String("format", "docker", "归档格式：docker 或 oci")
		arch       = flag.String("arch", "amd64", "CPU 架构：amd64 / arm64 / loong64")
		out        = flag.String("out", "image.tar", "输出文件路径")
	)
	flag.Parse()

	if err := run(*repository, *tag, *format, *arch, *out); err != nil {
		fmt.Fprintf(os.Stderr, "生成归档失败：%v\n", err)
		os.Exit(1)
	}
	fmt.Printf("已生成归档：%s（%s:%s，%s，格式 %s）\n", *out, *repository, *tag, *arch, *format)
}

// run 生成并写出归档。
func run(repository, tag, format, arch, outPath string) error {
	// 构造一个最小可解包的层内容（含一个文本文件）。
	layerBytes, err := buildLayer(repository)
	if err != nil {
		return err
	}

	configRaw, err := json.MarshalIndent(map[string]any{
		"architecture": arch,
		"os":           "linux",
		"created":      "2024-06-01T10:00:00Z",
		"config": map[string]any{
			"Env":        []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin"},
			"Cmd":        []string{"/bin/sh"},
			"WorkingDir": "/",
			"Labels":     map[string]string{"maintainer": "xrepo"},
		},
		"rootfs": map[string]any{
			"type":     "layers",
			"diff_ids": []string{digestOf(layerBytes)},
		},
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化配置失败: %w", err)
	}

	file, err := os.Create(outPath)
	if err != nil {
		return fmt.Errorf("创建输出文件失败: %w", err)
	}
	defer func() { _ = file.Close() }()

	writer := tar.NewWriter(file)
	defer func() { _ = writer.Close() }()

	switch strings.ToLower(format) {
	case "docker":
		return writeDockerArchive(writer, repository, tag, layerBytes, configRaw)
	case "oci":
		return writeOCIArchive(writer, repository, tag, layerBytes, configRaw)
	default:
		return fmt.Errorf("不支持的格式: %s（可选 docker / oci）", format)
	}
}

// buildLayer 构造层内容：一个合法的小型 tar。
func buildLayer(repository string) ([]byte, error) {
	var buffer strings.Builder
	_ = buffer

	file, err := os.CreateTemp("", "layer-*.tar")
	if err != nil {
		return nil, fmt.Errorf("创建临时层文件失败: %w", err)
	}
	tempPath := file.Name()
	defer func() { _ = os.Remove(tempPath) }()

	writer := tar.NewWriter(file)
	content := []byte("这一层由 xrepo mkarchive 生成，仅用于链路测试。\nrepository=" + repository + "\n")
	if err := writer.WriteHeader(&tar.Header{
		Name: "etc/xrepo-test.txt", Mode: 0o644,
		Size: int64(len(content)), Typeflag: tar.TypeReg,
	}); err != nil {
		return nil, fmt.Errorf("写入层头失败: %w", err)
	}
	if _, err := writer.Write(content); err != nil {
		return nil, fmt.Errorf("写入层内容失败: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("关闭层失败: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("关闭层文件失败: %w", err)
	}

	return os.ReadFile(tempPath)
}

// writeDockerArchive 写出 docker save 兼容归档。
func writeDockerArchive(writer *tar.Writer, repository, tag string, layer, config []byte) error {
	layerDigest := digestOf(layer)
	configDigest := digestOf(config)

	layerDir := hexOf(layerDigest)
	configName := hexOf(configDigest) + ".json"

	manifest := []dockerManifestEntry{{
		Config:   configName,
		RepoTags: []string{repository + ":" + tag},
		Layers:   []string{layerDir + "/layer.tar"},
	}}
	manifestRaw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 manifest 失败: %w", err)
	}
	repositories := map[string]map[string]string{
		repository: {tag: hexOf(layerDigest)},
	}
	repositoriesRaw, err := json.MarshalIndent(repositories, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 repositories 失败: %w", err)
	}

	entries := []struct {
		name    string
		content []byte
	}{
		{name: "manifest.json", content: manifestRaw},
		{name: "repositories", content: repositoriesRaw},
		{name: configName, content: config},
		{name: layerDir + "/layer.tar", content: layer},
		{name: layerDir + "/VERSION", content: []byte("1.0")},
		{name: layerDir + "/json", content: []byte(`{"id":"xrepo-test"}`)},
	}
	for _, entry := range entries {
		if err := writeEntry(writer, entry.name, entry.content); err != nil {
			return err
		}
	}
	return nil
}

// writeOCIArchive 写出 OCI Image Layout 归档。
func writeOCIArchive(writer *tar.Writer, repository, tag string, layer, config []byte) error {
	layerDigest := digestOf(layer)
	configDigest := digestOf(config)

	manifest := ociManifest{
		SchemaVersion: 2,
		MediaType:     "application/vnd.oci.image.manifest.v1+json",
		Config: descriptor{
			MediaType: "application/vnd.oci.image.config.v1+json",
			Digest:    configDigest,
			Size:      int64(len(config)),
		},
		Layers: []descriptor{{
			MediaType: "application/vnd.oci.image.layer.v1.tar",
			Digest:    layerDigest,
			Size:      int64(len(layer)),
		}},
	}
	manifestRaw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 manifest 失败: %w", err)
	}
	manifestDigest := digestOf(manifestRaw)

	index := ociIndex{
		SchemaVersion: 2,
		MediaType:     "application/vnd.oci.image.index.v1+json",
		Manifests: []descriptor{{
			MediaType: "application/vnd.oci.image.manifest.v1+json",
			Digest:    manifestDigest,
			Size:      int64(len(manifestRaw)),
			Annotations: map[string]string{
				"org.opencontainers.image.ref.name": tag,
				"io.xrepo.repository":               repository,
				"io.xrepo.tag":                      tag,
			},
		}},
	}
	indexRaw, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 index 失败: %w", err)
	}

	entries := []struct {
		name    string
		content []byte
	}{
		{name: "oci-layout", content: []byte(`{"imageLayoutVersion":"1.0.0"}`)},
		{name: "index.json", content: indexRaw},
		{name: blobName(manifestDigest), content: manifestRaw},
		{name: blobName(configDigest), content: config},
		{name: blobName(layerDigest), content: layer},
	}
	for _, entry := range entries {
		if err := writeEntry(writer, entry.name, entry.content); err != nil {
			return err
		}
	}
	return nil
}

// writeEntry 写出一条归档记录。
func writeEntry(writer *tar.Writer, name string, content []byte) error {
	if err := writer.WriteHeader(&tar.Header{
		Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg,
	}); err != nil {
		return fmt.Errorf("写入 %s 头失败: %w", name, err)
	}
	if _, err := writer.Write(content); err != nil {
		return fmt.Errorf("写入 %s 内容失败: %w", name, err)
	}
	return nil
}

// digestOf 计算 sha256 摘要。
func digestOf(content []byte) string {
	sum := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// hexOf 提取摘要的十六进制部分。
func hexOf(digest string) string {
	parts := strings.SplitN(digest, ":", 2)
	if len(parts) == 2 {
		return parts[1]
	}
	return digest
}

// blobName 计算 OCI Layout 中的 blob 路径。
func blobName(digest string) string {
	return "blobs/" + strings.Replace(digest, ":", "/", 1)
}
