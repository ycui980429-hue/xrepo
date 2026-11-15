package native

// build.go 镜像构建（方案 §6.3 Dockerfile 子集，v1 范围）。
//
// 支持：FROM / COPY / ADD / ENV / WORKDIR / CMD / ENTRYPOINT /
// USER / LABEL / EXPOSE。RUN（临时容器执行 + upper 提交）为下批。
// 构建 v1 的定位：静态站点、配置型镜像（FROM 基础镜像 + COPY 产物），
// 已覆盖 M3 验收场景「build 静态站点镜像推 registry 再拉回」。
//
// 层的构造方式：COPY/ADD 的文件打包为一个新层（gzip tar），
// 叠加到 FROM 基础镜像的层链之后——overlayfs 合并语义天然处理
// 覆盖与新增，无需解包基础镜像。

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/xrepo/xrepo/internal/oci"
)

// BuildRequest 构建请求。
type BuildRequest struct {
	// Dockerfile 内容。
	Dockerfile string
	// ContextDir 构建上下文目录（服务端本地路径）。
	ContextDir string
	// Repository 目标仓库。
	Repository string
	// Tag 目标标签。
	Tag string
	// Operator 操作人。
	Operator string
}

// buildInstruction 解析后的单条指令。
type buildInstruction struct {
	// Keyword 指令名（大写）。
	Keyword string
	// Args 原始参数（首行跨行合并后）。
	Args string
}

// parseDockerfile 解析 Dockerfile：按行切分、处理续行符（\ 结尾）、
// 忽略注释与空行。指令关键字大小写不敏感。
func parseDockerfile(content string) []buildInstruction {
	var instructions []buildInstruction
	var current *buildInstruction

	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if current != nil {
			// 续行：并入当前指令。
			current.Args += " " + line
			if !strings.HasSuffix(line, "\\") {
				current = nil
			} else {
				current.Args = strings.TrimSuffix(current.Args, "\\")
			}
			continue
		}
		fields := strings.SplitN(line, " ", 2)
		if len(fields) != 2 {
			continue
		}
		inst := buildInstruction{
			Keyword: strings.ToUpper(fields[0]),
			Args:    strings.TrimSpace(fields[1]),
		}
		if strings.HasSuffix(inst.Args, "\\") {
			inst.Args = strings.TrimSuffix(inst.Args, "\\")
			current = &inst
		}
		instructions = append(instructions, inst)
	}
	return instructions
}

// buildConfig 累积的镜像配置。
//
// 序列化时映射为标准 OCI ImageConfig 结构（平台在顶层、运行时
// 配置在 config 子对象、层摘要在 rootfs.diff_ids）——解析器按
// 标准字段读取，自定义扁平结构会导致 CMD/ENTRYPOINT 静默丢失。
type buildConfig struct {
	// Os 操作系统。
	Os string
	// Architecture CPU 架构。
	Architecture string
	// Env 环境变量。
	Env []string
	// Cmd 默认命令。
	Cmd []string
	// Entrypoint 入口命令。
	Entrypoint []string
	// WorkingDir 工作目录。
	WorkingDir string
	// User 运行用户。
	User string
	// Labels 元数据标签。
	Labels map[string]string
}

// toOCIConfig 转换为标准 OCI 镜像配置。
func (c *buildConfig) toOCIConfig(layers []string) oci.ImageConfig {
	diffIDs := make([]string, 0, len(layers))
	diffIDs = append(diffIDs, layers...)
	return oci.ImageConfig{
		Architecture: c.Architecture,
		Os:           c.Os,
		Config: oci.ContainerConfig{
			Env:        c.Env,
			Cmd:        c.Cmd,
			Entrypoint: c.Entrypoint,
			WorkingDir: c.WorkingDir,
			User:       c.User,
			Labels:     c.Labels,
		},
		RootFs: oci.RootFs{Type: "layers", DiffIds: diffIDs},
	}
}

// Build 执行构建，产出镜像并入库。
//
// 流程：解析 Dockerfile → FROM 取基础镜像（层链 + 配置）→
// COPY/ADD 生成新层并入库 → 配置指令逐条改写 → 提交 manifest。
func (e *Engine) Build(ctx context.Context, req BuildRequest) (string, error) {
	instructions := parseDockerfile(req.Dockerfile)
	if len(instructions) == 0 {
		return "", fmt.Errorf("Dockerfile 为空")
	}
	if instructions[0].Keyword != "FROM" {
		return "", fmt.Errorf("第一条指令必须是 FROM")
	}

	var layerDigests []string
	config := &buildConfig{Labels: map[string]string{}}
	// 多阶段构建：阶段别名 → 层链与配置（被后续阶段 FROM 引用）。
	stageOutputs := map[string][]string{}
	stageConfigs := map[string]*buildConfig{}
	stageAlias := ""
	contextDir := filepath.Clean(req.ContextDir)

	for _, inst := range instructions {
		switch inst.Keyword {
		case "FROM":
			// 切换阶段前保存上一阶段产物（多阶段引用的前提）。
			if stageAlias != "" {
				stageOutputs[stageAlias] = append([]string{}, layerDigests...)
				stageConfigs[stageAlias] = cloneBuildConfig(config)
				stageAlias = ""
			}
			fields := strings.Fields(inst.Args)
			base := fields[0]
			// 阶段别名：FROM builder AS build-stage。
			if len(fields) >= 3 && strings.EqualFold(fields[1], "AS") {
				stageAlias = fields[2]
			}
			// 基础可以是前一阶段（多阶段构建）：复用其层链与配置。
			if stageLayers, ok := stageOutputs[base]; ok {
				layerDigests = append([]string{}, stageLayers...)
				if stageConfig, ok2 := stageConfigs[base]; ok2 {
					config = cloneBuildConfig(stageConfig)
				}
				continue
			}
			meta, err := e.resolver.Resolve(ctx, base)
			if err != nil {
				return "", fmt.Errorf("解析基础镜像 %s 失败: %w", base, err)
			}
			layerDigests = append(layerDigests, meta.Layers...)
			// 继承基础镜像配置（CMD/ENTRYPOINT 的继承语义与 docker 一致）。
			config.Env = meta.Env
			config.Cmd = meta.Cmd
			config.Entrypoint = meta.Entrypoint
			config.WorkingDir = meta.WorkingDir
			config.User = meta.User
			// 平台继承：构建产物与基础镜像同架构，缺省为 linux。
			config.Os = meta.Os
			if config.Os == "" {
				config.Os = "linux"
			}
			config.Architecture = meta.Architecture

		case "COPY", "ADD":
			fields := strings.Fields(inst.Args)
			if len(fields) < 2 {
				return "", fmt.Errorf("%s 需要源与目标参数", inst.Keyword)
			}
			dest := fields[len(fields)-1]
			sources := fields[:len(fields)-1]
			layerDigest, err := e.buildCopyLayer(ctx, contextDir, sources, dest)
			if err != nil {
				return "", fmt.Errorf("%s 失败: %w", inst.Keyword, err)
			}
			layerDigests = append(layerDigests, layerDigest)

		case "ENV":
			// ENV KEY=VALUE [KEY2=VALUE2 ...] 或 ENV KEY VALUE。
			fields := strings.Fields(inst.Args)
			if len(fields) == 0 {
				return "", fmt.Errorf("ENV 缺少参数")
			}
			// ENV KEY=VALUE [KEY2=VALUE2 ...]：逐个收集。
			// ENV KEY VALUE：两段形式（旧语法）。
			if strings.Contains(fields[0], "=") {
				config.Env = append(config.Env, fields...)
			} else if len(fields) >= 2 {
				config.Env = append(config.Env, fields[0]+"="+fields[1])
			} else {
				return "", fmt.Errorf("ENV 参数不合法: %s", inst.Args)
			}

		case "WORKDIR":
			config.WorkingDir = inst.Args

		case "USER":
			config.User = inst.Args

		case "LABEL":
			for _, kv := range strings.Fields(inst.Args) {
				parts := strings.SplitN(kv, "=", 2)
				if len(parts) == 2 {
					config.Labels[parts[0]] = parts[1]
				}
			}

		case "CMD":
			config.Cmd = shellOrJSON(inst.Args)

		case "ENTRYPOINT":
			config.Entrypoint = shellOrJSON(inst.Args)

		case "RUN":
			// 构建期执行：在已累积层之上跑命令，写入打包为新层。
			// 确保构建根目录存在（引擎可能在未启动容器时首次构建）。
			if err := os.MkdirAll(e.rootDir, 0o750); err != nil {
				return "", fmt.Errorf("创建引擎工作目录失败: %w", err)
			}
			runWorkDir, dirErr := os.MkdirTemp(e.rootDir, "build-")
			if dirErr != nil {
				return "", fmt.Errorf("创建构建工作目录失败: %w", dirErr)
			}
			runResult, runErr := e.runBuildCommand(ctx, layerDigests, inst.Args, runWorkDir)
			_ = os.RemoveAll(runWorkDir)
			if runErr != nil {
				if runResult != nil && runResult.output != "" {
					return "", fmt.Errorf("%w\n命令输出：%s", runErr, runResult.output)
				}
				return "", runErr
			}
			if runResult.layerDigest != "" {
				layerDigests = append(layerDigests, runResult.layerDigest)
			}

		case "EXPOSE", "ARG", "MAINTAINER", "SHELL", "VOLUME":
			// EXPOSE/ARG/SHELL/VOLUME 记录为标签暂不生效（v1 边界，
			// RUN 与 ARG 插值在下批）。
			if inst.Keyword == "EXPOSE" || inst.Keyword == "ARG" {
				config.Labels["io.xrepo."+strings.ToLower(inst.Keyword)] = inst.Args
			}

		default:
			return "", fmt.Errorf("暂不支持的指令: %s", inst.Keyword)
		}
	}

	// 记录最后一个阶段的产物（供调试/多阶段引用）。
	if stageAlias != "" {
		stageOutputs[stageAlias] = append([]string{}, layerDigests...)
		stageConfigs[stageAlias] = cloneBuildConfig(config)
	}

	// 提交：config blob → manifest。
	configJSON, err := json.Marshal(config.toOCIConfig(layerDigests))
	if err != nil {
		return "", err
	}
	configDigest, err := e.resolver.PutBlobFromReader(ctx,
		bytes.NewReader(configJSON), oci.MediaTypeOCIConfig)
	if err != nil {
		return "", fmt.Errorf("存储镜像配置失败: %w", err)
	}

	manifest := oci.Manifest{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeOCIManifest,
		Config:        oci.Descriptor{MediaType: oci.MediaTypeOCIConfig, Digest: configDigest},
	}
	// 描述符 Size 为 OCI 规范必填：此前留空（序列化为 0），
	// docker-archive 导出按 0 写 tar 头，实际内容超长即报
	// "archive/tar: write too long"。
	if configSize, sizeErr := e.resolver.BlobSize(ctx, configDigest); sizeErr == nil {
		manifest.Config.Size = configSize
	}
	for _, digest := range layerDigests {
		descriptor := oci.Descriptor{
			MediaType: oci.MediaTypeOCILayerGzip, Digest: digest,
		}
		if layerSize, sizeErr := e.resolver.BlobSize(ctx, digest); sizeErr == nil {
			descriptor.Size = layerSize
		}
		manifest.Layers = append(manifest.Layers, descriptor)
	}
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return "", err
	}
	if err := e.resolver.PutManifestForBuild(ctx, req.Repository, req.Tag, manifestJSON); err != nil {
		return "", fmt.Errorf("镜像入库失败: %w", err)
	}
	return configDigest, nil
}

// shellOrJSON 解析 CMD/ENTRYPOINT 参数：JSON 数组形式原样解析，
// shell 形式（如 CMD echo hi）转为 ["/bin/sh","-c",...]。
func shellOrJSON(args string) []string {
	trimmed := strings.TrimSpace(args)
	if strings.HasPrefix(trimmed, "[") {
		var arr []string
		if err := json.Unmarshal([]byte(trimmed), &arr); err == nil {
			return arr
		}
	}
	return []string{"/bin/sh", "-c", trimmed}
}

// buildCopyLayer 把上下文文件打包为新层（gzip tar），返回层摘要。
//
// 支持多源与目录递归；目标路径 dest 为容器内绝对路径。
func (e *Engine) buildCopyLayer(ctx context.Context, contextDir string, sources []string, dest string) (string, error) {
	tmpFile, err := os.CreateTemp("", "xrepo-layer-*.tar.gz")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(tmpFile.Name()) }()

	gzipWriter := gzip.NewWriter(tmpFile)
	tarWriter := tar.NewWriter(gzipWriter)

	for _, src := range sources {
		srcPath := filepath.Join(contextDir, src)
		if _, err := os.Stat(srcPath); err != nil {
			_ = tarWriter.Close()
			_ = gzipWriter.Close()
			_ = tmpFile.Close()
			return "", fmt.Errorf("上下文文件不存在: %s", src)
		}
		// COPY 语义：源为目录且以 / 结尾时复制其内容（与 docker 一致），
		// 否则复制整个条目（目录会保留自身名字）。
		sourceRoot := srcPath
		baseForJoin := ""
		if info, statErr := os.Stat(srcPath); statErr == nil && info.IsDir() &&
			strings.HasSuffix(src, "/") {
			baseForJoin = filepath.Base(srcPath)
		}

		// 遍历并写入（目录递归）。
		err = filepath.Walk(sourceRoot, func(path string, info os.FileInfo, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			// 相对源根计算路径；目录内容复制时去掉源目录名这一层。
			rel, relErr := filepath.Rel(sourceRoot, path)
			if relErr != nil {
				return relErr
			}
			if baseForJoin != "" && rel != "." {
				// 内容复制：保持相对路径即可（不加源目录名）。
			} else if baseForJoin == "" && rel != "." {
				rel = filepath.Join(filepath.Base(sourceRoot), rel)
			}
			// tar 路径必须是相对路径（前导 / 会被解包器判为不安全）。
			target := filepath.ToSlash(filepath.Join(strings.TrimPrefix(dest, "/"), rel))
			if rel == "." {
				target = strings.TrimPrefix(dest, "/")
			}
			if info.IsDir() {
				return tarWriter.WriteHeader(&tar.Header{
					Name: target, Typeflag: tar.TypeDir, Mode: 0o755,
					ModTime: info.ModTime(),
				})
			}
			if !info.Mode().IsRegular() {
				return nil // v1 跳过符号链接与特殊文件。
			}
			if err := tarWriter.WriteHeader(&tar.Header{
				Name: target, Typeflag: tar.TypeReg, Mode: int64(info.Mode().Perm()),
				Size: info.Size(), ModTime: info.ModTime(),
			}); err != nil {
				return err
			}
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			defer func() { _ = file.Close() }()
			_, err = io.Copy(tarWriter, file)
			return err
		})
		if err != nil {
			_ = tarWriter.Close()
			_ = gzipWriter.Close()
			_ = tmpFile.Close()
			return "", err
		}
	}
	_ = tarWriter.Close()
	_ = gzipWriter.Close()
	_ = tmpFile.Close()

	// 层摘要按压缩后内容计算（与 OCI 对 gzipped layer 的定义一致）。
	file, reopenErr := os.Open(tmpFile.Name())
	if reopenErr != nil {
		return "", reopenErr
	}
	defer func() { _ = file.Close() }()
	digest, err := e.resolver.PutBlobFromReader(ctx, file, oci.MediaTypeOCILayerGzip)
	if err != nil {
		return "", fmt.Errorf("存储层失败: %w", err)
	}
	return digest, nil
}

// cloneBuildConfig 深拷贝构建配置（多阶段切换用）。
func cloneBuildConfig(src *buildConfig) *buildConfig {
	if src == nil {
		return &buildConfig{Labels: map[string]string{}}
	}
	dst := &buildConfig{
		Os: src.Os, Architecture: src.Architecture,
		WorkingDir: src.WorkingDir, User: src.User,
		Env:        append([]string{}, src.Env...),
		Cmd:        append([]string{}, src.Cmd...),
		Entrypoint: append([]string{}, src.Entrypoint...),
		Labels:     map[string]string{},
	}
	for k, v := range src.Labels {
		dst.Labels[k] = v
	}
	return dst
}
