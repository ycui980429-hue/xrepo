package native

// build_run.go 构建期 RUN 指令（方案 §6.3）。
//
// 实现思路（与 Docker 的层提交语义一致）：
//  1. 把已累积的层解开成 rootfs 目录；
//  2. 用 overlayfs（upper/work/merged）包一层，容器内写入落在 upper；
//  3. re-exec 容器 init 在 merged 里执行 RUN 命令（复用已验证的
//     namespace / pivot_root / 安全基线路径）；
//  4. 命令成功（退出码 0）后把 upper 打包为新的镜像层。
//
// 为什么复用容器 init 而非直接 chroot 执行：init 已完成 mount 传播、
// pivot_root、/proc /dev 挂载与 capability 裁剪，构建环境与运行环境
// 一致，产物行为可预期（例如 RUN 里能看到 /proc）。

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// buildRunResult RUN 执行结果。
type buildRunResult struct {
	// layerDigest 产出层摘要（gzip tar 的 sha256）。
	layerDigest string
	// output 命令输出（用于失败时回显与日志）。
	output string
}

// runBuildCommand 在给定层链之上执行 RUN 命令，返回新增层。
//
// 复用运行时 prepareRootfs：它已实现「逐层解包 + overlay 挂载 +
// 无 overlay 时逐层复制降级」，构建与运行的环境完全一致。
func (e *Engine) runBuildCommand(ctx context.Context, layers []string,
	command, workDir string) (*buildRunResult, error) {

	// 1. 准备 rootfs（overlay 或复制降级，两种模式返回的 upper 不同）。
	meta := &ImageMeta{Layers: layers}
	// 标识用构建工作目录名，保证多次 RUN 不互相覆盖。
	buildId := "build-" + sanitizeBuildId(filepath.Base(workDir))
	rootfs, upperDir, _, err := e.prepareRootfs(ctx, buildId, meta)
	if err != nil {
		return nil, fmt.Errorf("准备构建根文件系统失败: %w", err)
	}
	// 复制降级模式下 upperDir 与 rootfs 相同（整目录即产物）。
	packDir := upperDir
	if packDir == "" {
		packDir = rootfs
	}

	// 2. 通过容器 init 在 rootfs 内执行命令。
	output, exitCode, runErr := e.execInRootfs(ctx, rootfs, command)
	if runErr != nil {
		return nil, runErr
	}
	if exitCode != 0 {
		return &buildRunResult{output: output}, fmt.Errorf(
			"RUN 命令失败（退出码 %d）：%s\n输出：%s",
			exitCode, command, truncateOutput(output, 2000))
	}

	// 3. 打包写入内容为新层。
	layerDigest, err := e.packUpperLayer(ctx, packDir)
	if err != nil {
		return nil, err
	}
	return &buildRunResult{layerDigest: layerDigest, output: output}, nil
}

// execInRootfs 在 rootfs 内以容器 init 路径执行命令，返回输出与退出码。
func (e *Engine) execInRootfs(ctx context.Context, rootfs, command string) (string, int, error) {
	// init 参数与容器启动一致：rootfs + shell 形式的 cmd。
	args := []string{
		"__native_init__",
		"rootfs=" + rootfs,
		"hostname=build",
		"cmd=" + encodeArgs([]string{"/bin/sh", "-c", command}),
	}

	initProgram := e.initProgram
	if initProgram == "" {
		if execPath, err := os.Executable(); err == nil {
			initProgram = execPath
		} else {
			initProgram = "/proc/self/exe"
		}
	}

	cmd := exec.CommandContext(ctx, initProgram, args...)
	// 构建期使用独立 namespace：挂载与 PID 隔离，不污染宿主。
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: syscall.CLONE_NEWNS | syscall.CLONE_NEWPID |
			syscall.CLONE_NEWUTS | syscall.CLONE_NEWIPC,
		Setpgid: true,
	}
	output, err := cmd.CombinedOutput()
	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return string(output), -1, fmt.Errorf("执行构建命令失败: %w", err)
		}
	}
	return string(output), exitCode, nil
}

// packUpperLayer 把 overlay 的 upper 目录打包为 gzip tar 层并入库。
//
// whiteout 处理：overlay 的删除标记是字符设备 0:0，OCI 规范要求
// 层内以 .wh.<name> 空文件表达——这里按规范转换，确保产出的层
// 可被其他工具正确应用。
func (e *Engine) packUpperLayer(ctx context.Context, upperDir string) (string, error) {
	tmpFile, err := os.CreateTemp("", "xrepo-build-layer-*.tar.gz")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(tmpFile.Name()) }()

	gzipWriter := gzip.NewWriter(tmpFile)
	tarWriter := tar.NewWriter(gzipWriter)

	walkErr := filepath.Walk(upperDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if path == upperDir {
			return nil
		}
		rel, relErr := filepath.Rel(upperDir, path)
		if relErr != nil {
			return relErr
		}
		name := filepath.ToSlash(rel)

		// whiteout：字符设备 0:0 → .wh.<basename> 空文件。
		if info.Mode()&os.ModeDevice != 0 {
			if stat, ok := info.Sys().(*syscall.Stat_t); ok &&
				stat.Rdev == 0 && info.Mode()&os.ModeCharDevice != 0 {
				whiteout := filepath.Join(filepath.Dir(name),
					".wh."+filepath.Base(name))
				return tarWriter.WriteHeader(&tar.Header{
					Name: filepath.ToSlash(whiteout), Typeflag: tar.TypeReg,
					Mode: 0o000, Size: 0, ModTime: time.Now(),
				})
			}
			return nil // 其他设备文件跳过。
		}
		if info.IsDir() {
			return tarWriter.WriteHeader(&tar.Header{
				Name: name, Typeflag: tar.TypeDir, Mode: 0o755,
				ModTime: info.ModTime(),
			})
		}
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, linkErr := os.Readlink(path)
			if linkErr != nil {
				return linkErr
			}
			return tarWriter.WriteHeader(&tar.Header{
				Name: name, Typeflag: tar.TypeSymlink, Linkname: linkTarget,
				Mode: 0o777, ModTime: info.ModTime(),
			})
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if err := tarWriter.WriteHeader(&tar.Header{
			Name: name, Typeflag: tar.TypeReg, Mode: int64(info.Mode().Perm()),
			Size: info.Size(), ModTime: info.ModTime(),
		}); err != nil {
			return err
		}
		file, openErr := os.Open(path)
		if openErr != nil {
			return openErr
		}
		defer func() { _ = file.Close() }()
		_, copyErr := io.Copy(tarWriter, file)
		return copyErr
	})
	if walkErr != nil {
		_ = tarWriter.Close()
		_ = gzipWriter.Close()
		_ = tmpFile.Close()
		return "", fmt.Errorf("打包构建层失败: %w", walkErr)
	}
	_ = tarWriter.Close()
	_ = gzipWriter.Close()
	_ = tmpFile.Close()

	file, err := os.Open(tmpFile.Name())
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	return e.resolver.PutBlobFromReader(ctx, file, mediaTypeOCILayerGzip)
}

// shortDigestBuild 摘要截短（构建日志用）。
func shortDigestBuild(digest string) string {
	if len(digest) > 19 {
		return digest[:19] + "…"
	}
	return digest
}

// truncateOutput 截断命令输出（避免超长日志淹没终端）。
func truncateOutput(output string, limit int) string {
	output = strings.TrimSpace(output)
	if len(output) <= limit {
		return output
	}
	return output[:limit] + "…（已截断）"
}

// mediaTypeOCILayerGzip 层媒体类型（避免与 oci 包循环引用）。
const mediaTypeOCILayerGzip = "application/vnd.oci.image.layer.v1.tar+gzip"



// sanitizeBuildId 清理构建标识中的非法字符（目录名安全）。
func sanitizeBuildId(raw string) string {
	out := make([]rune, 0, len(raw))
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '-' || r == '_' {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return "tmp"
	}
	return string(out)
}
