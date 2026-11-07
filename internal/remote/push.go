//go:build linux || darwin

package remote

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Push 把本地镜像（manifest + 各层）推送到外部 Registry。
//
// Docker Registry v2 上传流程：
//  1. 逐块：POST /v2/<name>/blobs/uploads/ 取上传会话（Location）；
//  2. PUT <Location>&digest=<摘要> 上传整块内容；
//  3. 已存在的块（HEAD 命中）直接跳过（与 pull 的去重对称）；
//  4. PUT /v2/<name>/manifests/<tag> 提交清单。
//
// 鉴权：与拉取共用同一客户端（Authenticate 需 push scope——
// 登记规则时 scope 由调用方传入）。
func (c *Client) PushBlob(ctx context.Context, digest string, content []byte) (bool, error) {
	// 已存在则跳过（HEAD 探测）。
	headURL := c.baseURL() + "/v2/" + c.ref.Path + "/blobs/" + digest
	response, err := c.do(ctx, http.MethodHead, headURL, "")
	if err == nil {
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if response.StatusCode == http.StatusOK {
			return true, nil // 上游已有该块。
		}
	}

	// 开启上传会话。
	initURL := c.baseURL() + "/v2/" + c.ref.Path + "/blobs/uploads/"
	response, err = c.do(ctx, http.MethodPost, initURL, "")
	if err != nil {
		return false, fmt.Errorf("开启上传会话失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusAccepted {
		return false, fmt.Errorf("开启上传会话返回 HTTP %d", response.StatusCode)
	}

	location := response.Header.Get("Location")
	if location == "" {
		return false, fmt.Errorf("上传会话缺少 Location")
	}
	if !strings.HasPrefix(location, "http") {
		// 相对路径：补齐端点。
		location = c.baseURL() + location
	}

	// 整块 PUT（镜像层通常几 MB 到几百 MB，一次性上传足够；
	// 分块续传属远期增强）。
	separator := "?"
	if strings.Contains(location, "?") {
		separator = "&"
	}
	putURL := location + separator + "digest=" + digest
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, putURL, bytes.NewReader(content))
	if err != nil {
		return false, err
	}
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set("Content-Length", fmt.Sprintf("%d", len(content)))
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	putResponse, err := c.http.Do(request)
	if err != nil {
		return false, fmt.Errorf("上传数据块失败: %w", err)
	}
	defer func() { _ = putResponse.Body.Close() }()
	if putResponse.StatusCode >= 300 {
		return false, fmt.Errorf("上传数据块返回 HTTP %d", putResponse.StatusCode)
	}
	return false, nil
}

// PushManifest 提交 manifest 到指定标签。
func (c *Client) PushManifest(ctx context.Context, tag string, content []byte, mediaType string) error {
	manifestURL := c.baseURL() + "/v2/" + c.ref.Path + "/manifests/" + tag
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, manifestURL, bytes.NewReader(content))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", mediaType)
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("提交 manifest 失败: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode >= 300 {
		return fmt.Errorf("提交 manifest 返回 HTTP %d", response.StatusCode)
	}
	return nil
}
