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
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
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

	contentType := c.GetHeader("Content-Type")
	if contentType != "" && !strings.HasPrefix(contentType, "application/x-tar") {
		respondError(c, errs.Newf(codes.ParamInvalid, "仅支持 application/x-tar 请求体"))
		return
	}

	if err := untarStream(c.Request.Body, target); err != nil {
		respondError(c, errs.Wrapf(codes.ArchiveInvalid, err, "解包 tar 流失败"))
		return
	}

	resp.Ok(c, gin.H{"path": target})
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
			if _, err := io.Copy(file, reader); err != nil {
				_ = file.Close()
				return err
			}
			if err := file.Close(); err != nil {
				return err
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
