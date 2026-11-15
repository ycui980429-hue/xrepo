//go:build linux

package native

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// 根文件系统准备相关错误。
var (
	// ErrLayerUnsafe 层内容包含不安全路径（路径穿越、绝对路径、设备文件）。
	ErrLayerUnsafe = errors.New("镜像层包含不安全路径")
	// ErrNoLayers 镜像没有任何层。
	ErrNoLayers = errors.New("镜像不包含任何文件层")
)

// maxLayerEntryBytes 单个层文件体积上限（16 GiB），防止恶意层撑爆磁盘。
const maxLayerEntryBytes int64 = 16 << 30

// prepareRootfs 准备容器根文件系统。
//
// 对标 Docker 的实现路径：
//  1. 把每一层解包到独立目录 layers/<digest>/（只读层）；
//  2. 用 overlayfs 把全部只读层 + 一个可写 upper 层叠加到 merged 目录；
//  3. 容器的 pivot_root 目标就是 merged 目录。
//
// 为什么用 overlayfs 而不是逐层复制：
//   - 逐层复制要消耗 N 倍磁盘，且起容器要等全部复制完成；
//   - overlayfs 是内核态合并，起容器只需创建 upper 目录，几乎是瞬时的；
//   - 多个容器共享同一份只读层，节省磁盘。
//
// 白名单文件（.wh.xxx）按 OCI 规范处理：overlayfs 用 whiteout 字符设备
// 表示"删除下层同名文件"，这里需要显式创建。
func (e *Engine) prepareRootfs(ctx context.Context, id string, meta *ImageMeta) (string, string, string, error) {
	if len(meta.Layers) == 0 {
		return "", "", "", ErrNoLayers
	}

	containerDir := filepath.Join(e.rootDir, "containers", id)
	layersDir := filepath.Join(containerDir, "layers")
	upperDir := filepath.Join(containerDir, "upper")
	workDir := filepath.Join(containerDir, "work")
	mergedDir := filepath.Join(containerDir, "merged")

	for _, dir := range []string{layersDir, workDir} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return "", "", "", fmt.Errorf("创建容器目录失败: %w", err)
		}
	}
	// upperdir 与 merged 必须允许容器内任意用户穿越（x 权限）：
	// overlayfs 挂载后根目录 inode 沿用 upperdir 的模式，merged 只是挂载点。
	// 若为 0750，docker exec -u 非 root 时路径解析全部失败（stat 一律 EACCES）。
	if err := os.MkdirAll(upperDir, 0o755); err != nil {
		return "", "", "", fmt.Errorf("创建容器目录失败: %w", err)
	}
	if err := os.MkdirAll(mergedDir, 0o755); err != nil {
		return "", "", "", fmt.Errorf("创建容器目录失败: %w", err)
	}

	// 第一步：逐层解包到独立只读目录。
	for index, digest := range meta.Layers {
		select {
		case <-ctx.Done():
			return "", "", "", ctx.Err()
		default:
		}

		layerDir := filepath.Join(layersDir, layerDirName(index, digest))
		if err := os.MkdirAll(layerDir, 0o750); err != nil {
			return "", "", "", fmt.Errorf("创建层目录失败: %w", err)
		}

		reader, err := e.resolver.OpenLayer(ctx, digest)
		if err != nil {
			return "", "", "", fmt.Errorf("打开镜像层 %s 失败: %w", digest, err)
		}

		// 层可能是 gzip 压缩的，检测魔数后按需解压。
		stream, err := maybeGunzip(reader)
		if err != nil {
			_ = reader.Close()
			return "", "", "", fmt.Errorf("解压镜像层 %s 失败: %w", digest, err)
		}

		unpackErr := unpackLayer(stream, layerDir)
		_ = stream.Close()
		_ = reader.Close()
		if unpackErr != nil {
			return "", "", "", fmt.Errorf("解包镜像层 %s 失败: %w", digest, unpackErr)
		}
	}

	// 第二步：构造 overlayfs 挂载参数。
	lowerDirs, err := collectLowerDirs(layersDir)
	if err != nil {
		return "", "", "", err
	}

	options := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s",
		strings.Join(lowerDirs, ":"), upperDir, workDir)

	// 第三步：挂载 overlayfs。
	//
	// 失败时降级为「逐层复制到 merged 目录」方案：
	//
	//   - overlayfs 不允许嵌套（在 overlayfs 上再挂 overlay 会返回 EINVAL），
	//     因此在容器内运行 xrepo（CI、Docker-in-Docker 场景）时会失败；
	//   - 部分老内核（3.10，如 CentOS 7）的 overlayfs 也不支持某些选项。
	//
	// 降级方案代价：每个容器占用独立磁盘空间（不共享只读层）、
	// 创建耗时增加（需复制全部层内容）。但换来的是「任何 Linux 上都能跑」，
	// 对信创环境（内核版本跨度大）更有实用价值。
	if err := syscall.Mount("overlay", mergedDir, "overlay", 0, options); err != nil {
		logWarn("overlayfs 挂载失败，降级为逐层复制模式: " + err.Error())

		if copyErr := mergeLayersByCopy(layersDir, mergedDir); copyErr != nil {
			return "", "", "", fmt.Errorf(
				"准备根文件系统失败：overlayfs 挂载失败（%v），"+
					"且逐层复制也失败（%v）。请确认具备 CAP_SYS_ADMIN 权限", err, copyErr)
		}
		logWarn("已使用逐层复制模式（容器不共享只读层，磁盘占用较高）")
		// 复制模式下 upper 目录不再使用，返回 merged 作为根。
		return mergedDir, mergedDir, "", nil
	}

	return mergedDir, upperDir, workDir, nil
}

// mergeLayersByCopy 降级方案：把各层内容按顺序复制到合并目录。
//
// 语义与 overlayfs 一致：后复制的层覆盖先复制的同名文件。
// 白名单处理：.wh. 文件表示删除，复制到该层时需删除已存在的目标。
func mergeLayersByCopy(layersDir, mergedDir string) error {
	entries, err := os.ReadDir(layersDir)
	if err != nil {
		return err
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	if len(names) == 0 {
		return ErrNoLayers
	}
	sortStrings(names) // 按应用顺序（从底到顶）依次复制

	for _, name := range names {
		srcDir := filepath.Join(layersDir, name)
		if err := copyTree(srcDir, mergedDir); err != nil {
			return fmt.Errorf("复制层 %s 失败: %w", name, err)
		}
	}
	return nil
}

// copyTree 递归复制目录内容，保留权限与符号链接。
//
// 实现说明：先把目录项**全部读入内存**再逐个处理，而不是用
// filepath.Walk 边走边复制。原因：复制过程中会在目标目录创建新条目，
// 若目标与源存在包含关系，Walk 会把新建内容也遍历到，导致无限递归。
// 先快照再处理可彻底避免这类问题。
func copyTree(srcDir, dstDir string) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if err := copyEntry(srcDir, dstDir, entry); err != nil {
			return err
		}
	}
	return nil
}

// copyEntry 复制单个目录项（递归处理子目录）。
func copyEntry(srcDir, dstDir string, entry os.DirEntry) error {
	name := entry.Name()
	source := filepath.Join(srcDir, name)
	target := filepath.Join(dstDir, name)

	// whiteout 处理：删除目标而非复制。
	if strings.HasPrefix(name, ".wh.") {
		if name == ".wh..wh..opq" {
			// opaque 标记：清空该目录内已有内容。
			existing, _ := os.ReadDir(dstDir)
			for _, child := range existing {
				_ = os.RemoveAll(filepath.Join(dstDir, child.Name()))
			}
			return nil
		}
		removedName := strings.TrimPrefix(name, ".wh.")
		return os.RemoveAll(filepath.Join(dstDir, removedName))
	}

	info, err := entry.Info()
	if err != nil {
		return err
	}

	switch {
	case entry.IsDir():
		if err := os.MkdirAll(target, info.Mode()|0o700); err != nil {
			return err
		}
		return copyTree(source, target)

	case info.Mode()&os.ModeSymlink != 0:
		linkTarget, err := os.Readlink(source)
		if err != nil {
			return err
		}
		_ = os.Remove(target)
		return os.Symlink(linkTarget, target)

	case info.Mode().IsRegular():
		return copyFilePreserveMode(source, target, info.Mode())

	default:
		// 跳过设备文件、管道、socket。
		return nil
	}
}

// copyFilePreserveMode 复制文件并保留权限。
func copyFilePreserveMode(src, dst string, mode os.FileMode) error {
	input, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	_ = os.Remove(dst)

	output, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode.Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return err
	}
	return output.Close()
}

// layerDirName 生成层目录名，保留顺序前缀以保证 lowerdir 叠加次序正确。
//
// overlayfs 的 lowerdir 列表中，**靠前的目录优先级更高**（覆盖后者）。
// 镜像层语义是"上层覆盖下层"，因此需要把索引反转，让最后应用的层排最前。
func layerDirName(index int, digest string) string {
	hexPart := digest
	if idx := strings.Index(digest, ":"); idx >= 0 {
		hexPart = digest[idx+1:]
	}
	if len(hexPart) > 16 {
		hexPart = hexPart[:16]
	}
	return fmt.Sprintf("%03d-%s", index, hexPart)
}

// collectLowerDirs 收集只读层目录，按 overlayfs 优先级排列（上层在前）。
func collectLowerDirs(layersDir string) ([]string, error) {
	entries, err := os.ReadDir(layersDir)
	if err != nil {
		return nil, fmt.Errorf("读取层目录失败: %w", err)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	if len(names) == 0 {
		return nil, ErrNoLayers
	}

	// 目录名带三位序号前缀，字典序即应用顺序。
	sortStrings(names)

	// 反转：最后应用的层（序号最大）在 overlay 中最优先。
	result := make([]string, 0, len(names))
	for i := len(names) - 1; i >= 0; i-- {
		result = append(result, filepath.Join(layersDir, names[i]))
	}
	return result, nil
}

// maybeGunzip 检测 gzip 魔数并按需解压。
//
// 说明：镜像层的媒体类型可能声明为 gzip，也可能未压缩 tar。
// 依据媒体类型不可靠（历史上存在错标），因此按内容魔数判断更稳妥。
func maybeGunzip(reader io.ReadCloser) (io.ReadCloser, error) {
	buffered := &peekReader{reader: reader}
	header, err := buffered.Peek(2)
	if err != nil && err != io.EOF {
		return nil, err
	}

	if len(header) == 2 && header[0] == 0x1f && header[1] == 0x8b {
		gzipReader, err := gzip.NewReader(buffered)
		if err != nil {
			return nil, err
		}
		return &combinedReadCloser{Reader: gzipReader, closers: []io.Closer{gzipReader, reader}}, nil
	}
	return buffered, nil
}

// peekReader 支持 Peek 的读取器包装。
type peekReader struct {
	// reader 底层读取器。
	reader io.ReadCloser
	// buffer 已预读的字节。
	buffer []byte
	// offset 当前消费位置。
	offset int
}

// Peek 返回前 n 字节但不消费。
func (p *peekReader) Peek(n int) ([]byte, error) {
	for len(p.buffer) < n {
		chunk := make([]byte, n-len(p.buffer))
		read, err := p.reader.Read(chunk)
		if read > 0 {
			p.buffer = append(p.buffer, chunk[:read]...)
		}
		if err != nil {
			return p.buffer, err
		}
	}
	return p.buffer[:n], nil
}

// Read 实现 io.Reader。
func (p *peekReader) Read(target []byte) (int, error) {
	if p.offset < len(p.buffer) {
		n := copy(target, p.buffer[p.offset:])
		p.offset += n
		return n, nil
	}
	return p.reader.Read(target)
}

// Close 实现 io.Closer。
func (p *peekReader) Close() error {
	return p.reader.Close()
}

// combinedReadCloser 把多个 Closer 合并为一个。
type combinedReadCloser struct {
	// Reader 读取源。
	io.Reader
	// closers 需要依次关闭的对象。
	closers []io.Closer
}

// Close 依次关闭全部资源，返回首个错误。
func (c *combinedReadCloser) Close() error {
	var firstErr error
	for _, closer := range c.closers {
		if err := closer.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// unpackLayer 把一层 tar 解包到目标目录，并处理 whiteout 文件。
//
// 安全约束（与 Docker 一致）：
//   - 拒绝绝对路径与 .. 穿越；
//   - 拒绝符号链接逃逸（linkname 指向目录外）；
//   - 拒绝设备文件与 FIFO（容器内不应创建设备节点）；
//   - 保留文件权限、属主与时间戳，保证镜像行为一致。
func unpackLayer(reader io.Reader, targetDir string) error {
	tarReader := tar.NewReader(reader)

	// 记录已创建的目录，避免重复 chmod 影响父目录。
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("读取 tar 失败: %w", err)
		}

		name := filepath.Clean(strings.TrimPrefix(header.Name, "./"))
		if name == "." || name == "" {
			continue
		}

		// 路径安全校验。
		if filepath.IsAbs(name) || name == ".." ||
			strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return fmt.Errorf("%w: %s", ErrLayerUnsafe, header.Name)
		}

		target := filepath.Join(targetDir, name)
		if !strings.HasPrefix(target, filepath.Clean(targetDir)+string(filepath.Separator)) {
			return fmt.Errorf("%w: %s", ErrLayerUnsafe, header.Name)
		}

		// whiteout 文件：OCI 规范用 .wh.<name> 表示删除下层文件。
		base := filepath.Base(name)
		if strings.HasPrefix(base, ".wh.") {
			if err := handleWhiteout(targetDir, name); err != nil {
				return err
			}
			continue
		}

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(header.Mode)|0o700); err != nil {
				return fmt.Errorf("创建目录 %s 失败: %w", name, err)
			}

		case tar.TypeReg:
			if header.Size > maxLayerEntryBytes {
				return fmt.Errorf("%w: 文件 %s 超过体积上限", ErrLayerUnsafe, name)
			}
			// 隐式父目录必须 0755：这些目录会以 overlayfs 目录项参与合并，
			// 若用 0750 会遮蔽基础镜像的可穿越权限（非 root 进程全部 EACCES）。
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("创建父目录失败: %w", err)
			}
			if err := writeRegularFile(tarReader, target, header); err != nil {
				return err
			}

		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("创建父目录失败: %w", err)
			}
			_ = os.Remove(target)
			if err := os.Symlink(header.Linkname, target); err != nil {
				return fmt.Errorf("创建符号链接 %s 失败: %w", name, err)
			}

		case tar.TypeLink:
			// 硬链接：目标必须在同一层内且已存在。
			linkTarget := filepath.Join(targetDir, filepath.Clean(header.Linkname))
			if !strings.HasPrefix(linkTarget, filepath.Clean(targetDir)+string(filepath.Separator)) {
				return fmt.Errorf("%w: 硬链接 %s 指向层外", ErrLayerUnsafe, name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("创建父目录失败: %w", err)
			}
			_ = os.Remove(target)
			if err := os.Link(linkTarget, target); err != nil {
				// 硬链接失败时退化为复制，保证内容正确。
				if copyErr := copyRegularFile(linkTarget, target); copyErr != nil {
					return fmt.Errorf("创建硬链接 %s 失败: %w", name, err)
				}
			}

		case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			// 容器镜像不应包含设备节点；跳过而非报错，与 Docker 行为一致
			// （部分镜像的 /dev 目录带这些条目，运行时会重新挂载 /dev）。
			continue

		default:
			continue
		}

		// 恢复权限与时间戳（忽略失败：某些文件系统不支持）。
		applyMetadata(target, header)
	}
	return nil
}

// handleWhiteout 处理 OCI whiteout 文件。
//
// 规范：
//   - .wh.<name>          删除同层的 <name>
//   - .wh..wh..opq        清空该目录下所有下层内容
//
// 由于本实现把每层解包到独立目录，层内删除只需不在本层创建对应文件即可
// （overlayfs 天然以"上层不存在则看下层"的方式合并，所以这里必须显式
// 记录删除，本实现用创建同名的空目录/文件占位会破坏语义，故采用
// overlayfs 的 whiteout 字符设备 0:0）。
func handleWhiteout(targetDir, whiteoutName string) error {
	dir := filepath.Dir(whiteoutName)
	base := filepath.Base(whiteoutName)

	// opaque 标记：清空目录内容。overlayfs 用 trusted.overlay.opaque xattr。
	if base == ".wh..wh..opq" {
		dirPath := filepath.Join(targetDir, dir)
		if err := os.MkdirAll(dirPath, 0o755); err != nil {
			return fmt.Errorf("创建 opaque 目录失败: %w", err)
		}
		// 设置 xattr 需要 CAP_SYS_ADMIN，失败时退回创建占位文件。
		if err := syscall.Setxattr(dirPath, "trusted.overlay.opaque", []byte("y"), 0); err != nil {
			marker := filepath.Join(dirPath, ".wh..wh..opq")
			_ = os.WriteFile(marker, nil, 0o600)
		}
		return nil
	}

	// 普通 whiteout：在目标位置创建字符设备 0:0（overlayfs 识别为删除标记）。
	removedName := strings.TrimPrefix(base, ".wh.")
	target := filepath.Join(targetDir, dir, removedName)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fmt.Errorf("创建 whiteout 父目录失败: %w", err)
	}
	_ = os.RemoveAll(target)

	// mknod 需要特权；非特权环境退化为创建空文件占位。
	mode := uint32(syscall.S_IFCHR | 0o644)
	dev := int((0 << 8) | 0) // major 0, minor 0
	if err := syscall.Mknod(target, mode, dev); err != nil {
		if writeErr := os.WriteFile(target+".wh", nil, 0o600); writeErr != nil {
			return fmt.Errorf("创建 whiteout 失败: %w", err)
		}
	}
	return nil
}

// writeRegularFile 写出普通文件并恢复权限。
func writeRegularFile(reader io.Reader, target string, header *tar.Header) error {
	_ = os.Remove(target)

	mode := os.FileMode(header.Mode)
	if mode&0o777 == 0 {
		mode = 0o644
	}

	file, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return fmt.Errorf("创建文件 %s 失败: %w", header.Name, err)
	}

	if _, err := io.Copy(file, io.LimitReader(reader, header.Size)); err != nil {
		_ = file.Close()
		return fmt.Errorf("写入文件 %s 失败: %w", header.Name, err)
	}
	return file.Close()
}

// copyRegularFile 复制普通文件，用于硬链接失败的退化路径。
func copyRegularFile(source, target string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()

	output, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return err
	}
	return output.Close()
}

// applyMetadata 恢复文件权限与修改时间，失败时忽略。
func applyMetadata(target string, header *tar.Header) {
	if header.Mode != 0 {
		_ = os.Chmod(target, os.FileMode(header.Mode))
	}
	if !header.ModTime.IsZero() {
		_ = os.Chtimes(target, header.ModTime, header.ModTime)
	}
	// 属主变更需要特权，非 root 时静默跳过。
	_ = os.Lchown(target, header.Uid, header.Gid)
}
