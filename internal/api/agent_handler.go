package api

// agent_handler.go 宿主机 → VM 引擎的文件同步端点。
//
// VM 模式下容器运行在 macOS 内嵌虚拟机内，宿主机侧的卷目录与构建
// 上下文对 VM 不可见。macOS 侧驱动把目录打包为 tar 流推送到本端点，
// 引擎在自身数据目录下解包，并把绝对路径回传给调用方改写挂载/构建
// 参数。镜像仓库主服务也暴露同一路由：管理员可向自身数据目录推送
// 目录（语义一致，供未来多引擎复用）。

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/logx"
	"github.com/xrepo/xrepo/internal/pkg/resp"
)

// AgentUpload 接收 tar 流并解包到数据目录 agent/ 子树。
//
// 查询参数 path 为相对子路径（如 volumes/ab12…、buildctx/cd34…），
// 服务端强制约束在 agent/ 根内，拒绝绝对路径与目录穿越。
// 返回解包后的绝对路径，供调用方作为 VM 侧挂载源/构建上下文。
func (h *Handler) AgentUpload(c *gin.Context) {
	rel := strings.Trim(c.Query("path"), "/")
	if rel == "" {
		respondError(c, errs.Newf(codes.ParamInvalid, "缺少目标子路径 path"))
		return
	}
	if rel == "." || strings.Contains(rel, "..") || strings.Contains(rel, "\\") {
		respondError(c, errs.Newf(codes.ParamInvalid, "目标子路径不合法: %s", rel))
		return
	}

	root := filepath.Join(h.services.Config.Storage.RootDir, "agent")
	target := filepath.Join(root, filepath.FromSlash(rel))
	// 双重校验：拼装后的路径必须仍在 agent 根内。
	if !strings.HasPrefix(target, root+string(os.PathSeparator)) {
		respondError(c, errs.Newf(codes.ParamInvalid, "目标子路径不合法: %s", rel))
		return
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		respondError(c, errs.Wrapf(codes.StorageError, err, "创建目标目录失败"))
		return
	}

	// 分块协议：客户端把 tar 流切成 ≤512KB 的块串行上传
	// （vz vsock 的客户端大块写入不可靠，实测 14MB 只到 2KB），
	// 服务端按序缓存分块，收齐后拼接解包，校验和兜底完整性。
	qChunk := c.Query("chunk")
	qTotal := c.Query("total")
	qChecksum := c.Query("checksum")
	qFinalize := c.Query("finalize")

	chunkRoot := filepath.Join(h.services.Config.Storage.RootDir, "agent", ".chunks", rel)

	// 拼接解包：把缓存的全部分块按序合并，校验和兜底后解到 target。
	syncFrom := func(total int) error {
		parts, readErr := os.ReadDir(chunkRoot)
		if readErr != nil || len(parts) != total {
			return fmt.Errorf("分块数量不完整: 期望 %d 实际 %d", total, len(parts))
		}
		merged := make([]byte, 0, 4<<20)
		for _, partEntry := range parts {
			data, readPartErr := os.ReadFile(filepath.Join(chunkRoot, partEntry.Name()))
			if readPartErr != nil {
				return fmt.Errorf("读取分块 %s 失败: %w", partEntry.Name(), readPartErr)
			}
			merged = append(merged, data...)
		}
		if qChecksum != "" {
			sum := sha256.Sum256(merged)
			if hex.EncodeToString(sum[:]) != qChecksum {
				return fmt.Errorf("分块拼接校验和不匹配")
			}
		}
		if err := untarStream(bytes.NewReader(merged), target); err != nil {
			return fmt.Errorf("解包 tar 流失败: %w", err)
		}
		return nil
	}
	finish := func() {
		_ = os.RemoveAll(chunkRoot)
		resp.Ok(c, gin.H{"path": target})
	}

	// finalize 请求：分块已全部上传，直接拼接解包。
	if qChunk == "" {
		if qFinalize == "" {
			respondError(c, errs.Newf(codes.ParamInvalid, "缺少分块参数 chunk"))
			return
		}
		parts, readErr := os.ReadDir(chunkRoot)
		if readErr != nil || len(parts) == 0 {
			respondError(c, errs.Newf(codes.StorageError, "分块缓存为空，无法拼接"))
			return
		}
		if err := syncFrom(len(parts)); err != nil {
			// 引擎视角的完整现场：agent/ 下到底有什么、chunks 目录状态。
			var agentList []string
			if entries, listErr := os.ReadDir(filepath.Join(h.services.Config.Storage.RootDir, "agent")); listErr == nil {
				for _, entry := range entries {
					agentList = append(agentList, entry.Name()+"/")
				}
			}
			chunkStat, chunkStatErr := os.Stat(chunkRoot)
			logx.Error("agent/upload finalize 失败", err, "target", target,
				"cachedParts", len(parts), "chunkRootStat", fmt.Sprintf("%v %v", chunkStat != nil, chunkStatErr),
				"agentEntries", agentList)
			// 保留 .chunks 现场：排查「缓存为空」类问题时需要看到实际落盘情况。
			respondError(c, errs.Wrapf(codes.ArchiveInvalid, err, "同步目录完成失败"))
			return
		}
		finish()
		return
	}

	index, idxErr := strconv.Atoi(qChunk)
	total, totalErr := strconv.Atoi(qTotal)
	if idxErr != nil || totalErr != nil || index < 0 || total <= 0 || index >= total {
		respondError(c, errs.Newf(codes.ParamInvalid,
			"分块参数不合法: chunk=%s total=%s", qChunk, qTotal))
		return
	}

	if err := os.MkdirAll(chunkRoot, 0o755); err != nil {
		respondError(c, errs.Wrapf(codes.StorageError, err, "创建分块缓存目录失败"))
		return
	}
	partPath := filepath.Join(chunkRoot, fmt.Sprintf("part-%05d", index))
	part, partErr := os.Create(partPath)
	if partErr != nil {
		respondError(c, errs.Wrapf(codes.StorageError, partErr, "写入分块失败"))
		return
	}
	written, copyErr := io.Copy(part, io.LimitReader(c.Request.Body, 16<<20))
	closeErr := part.Close()
	if copyErr != nil || closeErr != nil || written == 0 {
		respondError(c, errs.Newf(codes.StorageError,
			"分块 %d 落盘失败: written=%d copyErr=%v closeErr=%v",
			index, written, copyErr, closeErr))
		return
	}

	logx.Warn("agent/upload 块落盘", "rel", rel, "chunk", index,
		"total", total, "written", written)

	// 未收齐：直接确认，等待后续分块。响应带落盘路径，便于两端比对。
	if index != total-1 {
		resp.Ok(c, gin.H{"received": index, "chunkRoot": chunkRoot, "written": written})
		return
	}

	// 最后一块：拼接全部分块并解包到目标目录。
	if err := syncFrom(total); err != nil {
		logx.Error("agent/upload 解包失败", err, "target", target, "cachedTotal", total)
		// 保留 .chunks 现场，便于排查。
		respondError(c, errs.Wrapf(codes.ArchiveInvalid, err, "解包 tar 流失败"))
		return
	}

	finish()
}

// untarStream 把 tar 流解包到 target 目录。
//
// 安全约束：跳过绝对路径与包含 .. 的条目（防目录穿越）；
// 设备/套接字等非常规类型忽略（文件同步场景不需要）。
func untarStream(r io.Reader, target string) error {
	reader := tar.NewReader(r)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}

		name := filepath.Clean(header.Name)
		if filepath.IsAbs(name) || strings.HasPrefix(name, "..") {
			continue
		}
		dest := filepath.Join(target, name)
		if !strings.HasPrefix(dest, target+string(os.PathSeparator)) &&
			dest != target {
			continue
		}

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dest, os.FileMode(header.Mode)|0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			file, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY,
				os.FileMode(header.Mode)|0o600)
			if err != nil {
				return err
			}
			// 完整性校验：实际写入字节数必须等于头部声明值。
			// io.Copy 会把「截断导致的 EOF」当正常结束吞掉，少一个
			// 这个校验，被截断的 tar 会静默解出一半还返回 200。
			written, copyErr := io.Copy(file, io.LimitReader(reader, header.Size))
			closeErr := file.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			if written != header.Size {
				return fmt.Errorf("条目 %s 写入 %d 字节，声明 %d——tar 流被截断",
					header.Name, written, header.Size)
			}
			if err := os.Chmod(dest, os.FileMode(header.Mode)); err != nil {
				return err
			}
		case tar.TypeSymlink:
			_ = os.MkdirAll(filepath.Dir(dest), 0o755)
			_ = os.Remove(dest)
			_ = os.Symlink(header.Linkname, dest)
		}
	}
}
