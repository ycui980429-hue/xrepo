package vm

// driver_filesync.go 宿主机 → VM 引擎的目录同步与远端构建。
//
// VM 内引擎对宿主机文件系统不可见，两个场景需要先把目录推过去：
//  1. 卷挂载（-v /host/dir:/container/dir）：先同步目录，再把挂载源
//     改写为 VM 内绝对路径；
//  2. 镜像构建（xrepo build）：构建上下文先同步，再调 VM 内原生构建，
//     构建产物由调用方从 VM 导出并回灌宿主机仓库（见 service 层）。

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// vmPathPrefix VM 引擎侧同步目录的统一前缀（相对引擎数据目录）。
const vmPathPrefix = "agent"

// UploadDir 把宿主机目录打包为 tar 并推送到 VM 引擎。
//
// 目标子路径由目录内容摘要决定（同步幂等：同内容同路径），
// 返回 VM 内的绝对路径，供挂载源/构建上下文改写使用。
func (d *vmDriver) UploadDir(ctx context.Context, localDir string) (string, error) {
	info, err := os.Stat(localDir)
	if err != nil {
		return "", fmt.Errorf("宿主机目录不可读 %s: %w", localDir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("同步目标不是目录: %s", localDir)
	}

	body, err := tarDirectory(localDir)
	if err != nil {
		return "", fmt.Errorf("打包目录失败: %w", err)
	}

	rel := vmPathPrefix + "/" + subPathOf(localDir)
	baseURL, err := d.ensureRunning(ctx)
	if err != nil {
		return "", err
	}

	status, content, err := d.postBody(ctx, baseURL,
		"/api/v1/agent/upload?path="+rel, "application/x-tar", body)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("同步目录到 VM 失败（HTTP %d）: %s", status, truncateBody(content))
	}

	var payload struct {
		Data struct {
			Path string `json:"path"`
		} `json:"data"`
	}
	if err := json.Unmarshal(content, &payload); err != nil || payload.Data.Path == "" {
		return "", fmt.Errorf("解析同步结果失败: %s", truncateBody(content))
	}
	return payload.Data.Path, nil
}

// BuildRemote 在 VM 内执行镜像构建。
//
// contextDir 必须是 VM 内路径（先经 UploadDir 同步）。返回镜像 ID。
func (d *vmDriver) BuildRemote(ctx context.Context, tag, dockerfile, contextDir string) (string, error) {
	payload, err := json.Marshal(map[string]string{
		"tag":        tag,
		"dockerfile": dockerfile,
		"contextDir": contextDir,
	})
	if err != nil {
		return "", err
	}
	status, content, err := d.request(ctx, http.MethodPost, "/api/v1/images/build", payload)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("VM 内构建失败（HTTP %d）: %s", status, truncateBody(content))
	}
	var result struct {
		Data struct {
			ImageId string `json:"imageId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(content, &result); err != nil {
		return "", fmt.Errorf("解析构建结果失败: %s", truncateBody(content))
	}
	return result.Data.ImageId, nil
}

// ExportImageStream 从 VM 引擎导出镜像归档流（docker-archive 格式），
// 供宿主机回灌导入。调用方负责关闭返回的 reader。
func (d *vmDriver) ExportImageStream(ctx context.Context, repository, tag string) (io.ReadCloser, error) {
	baseURL, err := d.ensureRunning(ctx)
	if err != nil {
		return nil, err
	}
	url := baseURL + "/api/v1/images/export?repository=" +
		repository + "&reference=" + tag + "&format=docker-archive"

	return d.authorizedStream(ctx, baseURL, url)
}

// postBody 携带原始请求体 POST 到 VM 引擎（自动登录重试）。
// baseURL 用于 401 时的重新登录。
func (d *vmDriver) postBody(ctx context.Context, baseURL, path, contentType string, body []byte) (int, []byte, error) {
	url := baseURL + path
	do := func() (int, []byte, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		request.Header.Set("Content-Type", contentType)
		request.Header.Set("Authorization", "Bearer "+d.currentToken())
		response, err := d.client.Do(request)
		if err != nil {
			return 0, nil, err
		}
		defer func() { _ = response.Body.Close() }()
		content, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
		return response.StatusCode, content, err
	}

	status, content, err := do()
	if err != nil {
		// vsock 连接抖动重试一次（与 request 一致）。
		if ctx.Err() == nil {
			status, content, err = do()
		}
		if err != nil {
			return 0, nil, err
		}
	}
	if status != http.StatusUnauthorized {
		return status, content, nil
	}
	if _, err := d.login(ctx, baseURL); err != nil {
		// 登录失败时仍返回原响应，让上层按状态码报错。
		return status, content, nil
	}
	return do()
}

// authorizedStream 发起 GET 并返回原始响应流（不限制大小）。
// 401 时重登一次再试。baseURL 用于重登。
func (d *vmDriver) authorizedStream(ctx context.Context, baseURL, url string) (io.ReadCloser, error) {
	do := func() (*http.Response, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		request.Header.Set("Authorization", "Bearer "+d.currentToken())
		return d.client.Do(request)
	}

	response, err := do()
	if err != nil {
		return nil, fmt.Errorf("连接 VM 引擎失败: %w", err)
	}
	if response.StatusCode == http.StatusUnauthorized {
		_ = response.Body.Close()
		if _, loginErr := d.login(ctx, baseURL); loginErr != nil {
			return nil, fmt.Errorf("登录 VM 引擎失败: %w", loginErr)
		}
		if response, err = do(); err != nil {
			return nil, err
		}
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return nil, fmt.Errorf("导出镜像失败（HTTP %d）", response.StatusCode)
	}
	return response.Body, nil
}

// tarDirectory 把目录打包为 tar 字节流（保留相对路径与权限）。
func tarDirectory(src string) ([]byte, error) {
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)

	err := filepath.Walk(src, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)

		link := ""
		mode := info.Mode()
		if mode&os.ModeSymlink != 0 {
			link, err = os.Readlink(path)
			if err != nil {
				return err
			}
		}

		header := &tar.Header{
			Name:    rel,
			Mode:    int64(mode.Perm()),
			ModTime: info.ModTime(),
		}
		switch {
		case mode.IsDir():
			header.Typeflag = tar.TypeDir
			if err := writer.WriteHeader(header); err != nil {
				return err
			}
			return nil
		case mode&os.ModeSymlink != 0:
			header.Typeflag = tar.TypeSymlink
			header.Linkname = link
			if err := writer.WriteHeader(header); err != nil {
				return err
			}
			return nil
		case mode.IsRegular():
			header.Typeflag = tar.TypeReg
			header.Size = info.Size()
		default:
			return nil // 设备/套接字等跳过。
		}

		if err := writer.WriteHeader(header); err != nil {
			return err
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		_, err = io.Copy(writer, file)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// subPathOf 由目录绝对路径生成稳定的同步子路径（内容无关、位置相关）：
// agent/<sha256(abs)[:16]>，同一目录多次同步落在同一路径（幂等覆盖）。
func subPathOf(localDir string) string {
	abs, err := filepath.Abs(localDir)
	if err != nil {
		abs = localDir
	}
	digest := sha256.Sum256([]byte(abs))
	return hex.EncodeToString(digest[:])[:16]
}

// truncateBody 截断响应体用于错误信息。
func truncateBody(content []byte) string {
	text := string(content)
	if len(text) > 300 {
		text = text[:300] + "…"
	}
	return text
}
