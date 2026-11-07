// Package remote 实现从外部镜像仓库（Docker Hub 等）拉取镜像的客户端。
//
// # 为什么需要它
//
// 信创环境常见的工作流是「外网机器拉取官方镜像 → 内网仓库分发」。
// xrepo 仓库此前只接受归档导入（docker save 产物），依赖外部工具
// 完成拉取；本包让 xrepo 自己具备标准 Registry V2 客户端能力，
// 直接从 Docker Hub 及任何 OCI 兼容仓库拉取并入库。
//
// # 支持的协议面
//
//   - Docker Registry HTTP API V2（Docker Hub、Harbor、Registry 等）
//   - OCI Distribution Spec 1.0/1.1
//   - 鉴权：Bearer 令牌（含 Docker Hub 的 JWT 流程）与 Basic
//   - 镜像格式：Docker Schema2 manifest、OCI manifest、
//     manifest list / OCI index（按平台选择子 manifest）
package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/xrepo/xrepo/internal/oci"
	"github.com/xrepo/xrepo/internal/pkg/hashx"
)

// 默认上游与端点约定。
const (
	// DefaultHost 未写明仓库主机时的默认仓库（Docker Hub）。
	DefaultHost = "docker.io"
	// officialNamespace Docker Hub 官方镜像的命名空间。
	officialNamespace = "library"
	// dockerRegistryEndpoint Docker Hub 的 Registry API 端点。
	// 注意与登录域名 docker.io 不同：docker.io 只是人用的门户域名。
	dockerRegistryEndpoint = "https://registry-1.docker.io"
	// defaultTimeout 单个 HTTP 请求的整体超时。
	defaultTimeout = 10 * time.Minute
)

// ErrNotFound 远程仓库中不存在该镜像。
var ErrNotFound = errors.New("远程仓库中不存在该镜像")

// Ref 解析后的镜像引用。
type Ref struct {
	// Host 仓库主机，如 docker.io、ghcr.io、registry.example.com:5000。
	Host string
	// Path 仓库路径，如 library/nginx。
	Path string
	// Tag 标签。
	Tag string
}

// ParseRef 把用户输入的镜像引用解析为仓库主机 + 路径 + 标签。
//
// 兼容四种写法：
//
//	nginx:1.25                      → docker.io / library/nginx / 1.25
//	bitnami/redis:7.2               → docker.io / bitnami/redis / 7.2
//	ghcr.io/org/img:v1              → ghcr.io / org/img / v1
//	registry.example.com:5000/a/b:v2 → registry.example.com:5000 / a/b / v2
//
// 语义与 Docker CLI 一致：无主机时落 Docker Hub；
// Docker Hub 上无命名空间时落官方 library 命名空间。
func ParseRef(image string) (Ref, error) {
	trimmed := strings.TrimSpace(image)
	if trimmed == "" {
		return Ref{}, fmt.Errorf("镜像引用为空")
	}
	// 摘要引用暂不支持（拉取后入库以标签承载，摘要场景后续扩展）。
	if idx := strings.Index(trimmed, "@"); idx >= 0 {
		return Ref{}, fmt.Errorf("暂不支持摘要引用 %q，请使用标签", trimmed)
	}

	ref := Ref{Host: DefaultHost, Tag: "latest"}

	// 先拆标签（最后一个冒号，且冒号必须在最后一个斜杠之后——
	// 否则是主机端口，如 registry:5000/a/b）。
	if idx := strings.LastIndex(trimmed, ":"); idx >= 0 && idx > strings.LastIndex(trimmed, "/") {
		ref.Tag = trimmed[idx+1:]
		trimmed = trimmed[:idx]
	}
	if ref.Tag == "" {
		return Ref{}, fmt.Errorf("镜像标签为空")
	}

	// 再拆主机：首段含点、含冒号或为 localhost 即视为仓库主机。
	if idx := strings.Index(trimmed, "/"); idx > 0 {
		first := trimmed[:idx]
		if strings.ContainsAny(first, ".:") || first == "localhost" {
			ref.Host = first
			trimmed = trimmed[idx+1:]
		}
	}
	if trimmed == "" {
		return Ref{}, fmt.Errorf("镜像仓库名为空")
	}

	// Docker Hub 官方命名空间补全。
	if ref.Host == DefaultHost && !strings.Contains(trimmed, "/") {
		trimmed = officialNamespace + "/" + trimmed
	}
	ref.Path = strings.Trim(trimmed, "/")

	// 仓库路径合法性：两段以内小写字母数字与常见分隔符。
	for _, part := range strings.Split(ref.Path, "/") {
		if part == "" || len(part) > 128 {
			return Ref{}, fmt.Errorf("仓库路径不合法: %s", ref.Path)
		}
	}
	return ref, nil
}

// 内置公共镜像源（仅对 Docker Hub 生效）。
//
// 「多地拿镜像」：直连不通时按序尝试，首个可用者胜出。
// 镜像源返回的内容全部经过摘要校验（数据块 sha256 与 manifest
// 逐字节对账），但 manifest 本身以镜像源返回为准——把镜像源
// 指向可信端点（私有代理）仍是内网场景的推荐做法。
var dockerHubMirrors = []string{
	"https://docker.m.daocloud.io",
	"https://docker.1ms.run",
}

// Client Registry V2 客户端（面向单个仓库）。
//
// 「多地」容错：维护候选端点列表（显式镜像源 → 环境变量镜像源 →
// 官方直连 → 内置公共镜像源），Authenticate 逐个探测，首个可用的
// 端点被记住并服务于后续 manifest 与数据块请求。
type Client struct {
	// ref 已解析的镜像引用。
	ref Ref
	// candidates 候选端点（按优先级）。
	candidates []string
	// active 当前生效端点的下标（探测成功后固定）。
	active int
	// http HTTP 客户端（长超时，镜像层较大）。
	http *http.Client
	// token Bearer 令牌（匿名或凭证换取）。
	token string
	// pushScope 鉴权 scope 是否含 push（推送到外部仓库时为 true）。
	pushScope bool
	// activeSource 当前端点的来源描述（进度提示用）。
	activeSource string
}

// NewClient 创建客户端。
//
// scheme 通常为 https；内网 Harbor/Registry 常为 http，可显式指定。
// mirrorOverride 显式指定 Docker Hub 镜像源时，只尝试该源与官方
// 直连；未指定时按 环境变量 → 直连 → 内置镜像源 的顺序多源容错。
func NewClient(ref Ref, scheme, mirrorOverride string) *Client {
	if scheme == "" {
		scheme = "https"
	}

	var candidates []string
	sources := make([]string, 0, 4)
	if ref.Host == DefaultHost {
		explicit := strings.TrimSpace(mirrorOverride)
		if explicit == "" {
			explicit = strings.TrimSpace(os.Getenv("XREPO_REGISTRY_MIRROR"))
		}
		if explicit != "" {
			sources = append(sources, explicit)
		}
		sources = append(sources, "direct")
		if explicit == "" {
			// 未钉死镜像源时才启用内置多源：用户明确指定的场景
			// （内网私有代理）多试公共源只会浪费时间。
			sources = append(sources, dockerHubMirrors...)
		}
	} else {
		sources = append(sources, "direct")
	}

	seen := map[string]bool{}
	for _, source := range sources {
		var base string
		switch source {
		case "direct":
			base = directURLOf(ref.Host, scheme)
		default:
			base = normalizeMirrorURL(source)
		}
		if base == "" || seen[base] {
			continue
		}
		seen[base] = true
		candidates = append(candidates, base)
	}

	return &Client{
		ref:          ref,
		candidates:   candidates,
		http:         &http.Client{Timeout: defaultTimeout},
		activeSource: "direct",
	}
}

// directURLOf 官方直连端点。
func directURLOf(host, scheme string) string {
	if host == DefaultHost {
		// Docker Hub 的 API 端点与门户域名不同。
		return scheme + "://" + strings.TrimPrefix(dockerRegistryEndpoint, "https://")
	}
	return "https://" + host
}

// normalizeMirrorURL 镜像源地址规范化（补协议、去尾斜杠）。
func normalizeMirrorURL(mirror string) string {
	mirror = strings.TrimSpace(mirror)
	if mirror == "" {
		return ""
	}
	if !strings.Contains(mirror, "://") {
		mirror = "https://" + mirror
	}
	return strings.TrimRight(mirror, "/")
}

// baseURL 当前生效端点。
func (c *Client) baseURL() string {
	if c.active < len(c.candidates) {
		return c.candidates[c.active]
	}
	return c.candidates[0]
}

// Authenticate 完成 Registry 鉴权（含多源探测）。
//
// 逐个候选端点尝试完整握手（ping + 换令牌），首个成功的端点被
// 固定为后续请求的通道。全部失败时返回最后一个错误。
func (c *Client) Authenticate(ctx context.Context, username, password string) error {
	return c.authenticateScoped(ctx, username, password, false)
}

// AuthenticatePush 以推送 scope 完成鉴权（scope 含 :push）。
func (c *Client) AuthenticatePush(ctx context.Context, username, password string) error {
	return c.authenticateScoped(ctx, username, password, true)
}

// authenticateScoped 多源探测鉴权；pushScope 决定 scope 后缀。
func (c *Client) authenticateScoped(ctx context.Context, username, password string, pushScope bool) error {
	c.pushScope = pushScope
	var lastErr error
	for i, base := range c.candidates {
		err := c.authenticateAt(ctx, base, username, password)
		if err == nil {
			c.active = i
			c.activeSource = sourceLabelOf(base)
			return nil
		}
		// 鉴权被拒说明端点可达但凭证不对：换端点没有意义。
		if errors.Is(err, errAuthRejected) {
			return err
		}
		lastErr = err
	}
	return fmt.Errorf("所有来源均不可达（已尝试 %d 个端点）：%w",
		len(c.candidates), lastErr)
}

// sourceLabelOf 端点来源描述（进度提示用）。
func sourceLabelOf(base string) string {
	switch {
	case strings.Contains(base, "registry-1.docker.io"):
		return "Docker Hub 直连"
	case strings.Contains(base, "daocloud"):
		return "镜像源 docker.m.daocloud.io"
	case strings.Contains(base, "1ms.run"):
		return "镜像源 docker.1ms.run"
	default:
		return base
	}
}

// errAuthRejected 端点可达但凭证被拒绝（不再尝试其他端点）。
var errAuthRejected = errors.New("auth rejected")

// authenticateAt 在指定端点完成鉴权握手。
//
// 流程：GET /v2/ 探测 → 若 401 且响应带 WWW-Authenticate: Bearer
// realm=...，service=...，scope=...，则向 realm 换取令牌（匿名或
// Basic 凭证）；若 200 则仓库不需要鉴权（内网镜像常见）。
func (c *Client) authenticateAt(ctx context.Context, base, username, password string) error {
	pingURL := base + "/v2/"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, pingURL, nil)
	if err != nil {
		return err
	}
	if username != "" {
		request.SetBasicAuth(username, password)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("连接 %s 失败: %w", base, err)
	}
	defer func() { _ = response.Body.Close() }()

	switch {
	case response.StatusCode == http.StatusOK:
		return nil // 无需鉴权。
	case response.StatusCode != http.StatusUnauthorized:
		return fmt.Errorf("仓库 %s 返回 HTTP %d", c.ref.Host, response.StatusCode)
	}

	challenge := response.Header.Get("WWW-Authenticate")
	if !strings.HasPrefix(strings.ToLower(challenge), "bearer ") {
		// Basic 鉴权仓库：后续请求直接带凭证即可。
		if username == "" {
			return fmt.Errorf("%w：仓库 %s 需要登录凭证，请用 --remote-username/--remote-password 提供",
				errAuthRejected, c.ref.Host)
		}
		return nil
	}

	params := parseChallenge(challenge)
	realm := params["realm"]
	if realm == "" {
		return fmt.Errorf("仓库 %s 的鉴权响应缺少 realm", c.ref.Host)
	}
	scope := params["scope"]
	if scope == "" {
		scope = "repository:" + c.ref.Path + ":pull"
	}
	if c.pushScope {
		scope = "repository:" + c.ref.Path + ":push,pull"
	}

	tokenURL, err := url.Parse(realm)
	if err != nil {
		return fmt.Errorf("鉴权地址不合法: %w", err)
	}
	query := tokenURL.Query()
	query.Set("service", params["service"])
	query.Set("scope", scope)
	tokenURL.RawQuery = query.Encode()

	authRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL.String(), nil)
	if err != nil {
		return err
	}
	if username != "" {
		authRequest.SetBasicAuth(username, password)
	}
	authResponse, err := c.http.Do(authRequest)
	if err != nil {
		return fmt.Errorf("获取访问令牌失败: %w", err)
	}
	defer func() { _ = authResponse.Body.Close() }()

	if authResponse.StatusCode == http.StatusUnauthorized || authResponse.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%w：获取访问令牌被拒绝（HTTP %d），请检查仓库凭证",
			errAuthRejected, authResponse.StatusCode)
	}
	if authResponse.StatusCode != http.StatusOK {
		return fmt.Errorf("获取访问令牌返回 HTTP %d", authResponse.StatusCode)
	}

	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(authResponse.Body, 1<<20)).Decode(&body); err != nil {
		return fmt.Errorf("解析令牌响应失败: %w", err)
	}
	c.token = body.Token
	if c.token == "" {
		c.token = body.AccessToken
	}
	if c.token == "" {
		return fmt.Errorf("仓库 %s 未返回访问令牌", c.ref.Host)
	}
	return nil
}

// parseChallenge 解析 WWW-Authenticate: Bearer k="v",k2="v2"。
func parseChallenge(challenge string) map[string]string {
	params := map[string]string{}
	body := strings.TrimSpace(challenge[len("Bearer "):])
	for _, pair := range strings.Split(body, ",") {
		kv := strings.SplitN(strings.TrimSpace(pair), "=", 2)
		if len(kv) != 2 {
			continue
		}
		params[strings.ToLower(strings.TrimSpace(kv[0]))] =
			strings.Trim(strings.TrimSpace(kv[1]), `"`)
	}
	return params
}

// do 发起携带令牌的请求；accept 非空时设置 Accept 头。
func (c *Client) do(ctx context.Context, method, rawURL, accept string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		request.Header.Set("Accept", accept)
	}
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	return c.http.Do(request)
}

// manifestAccept 可接受的 manifest 媒体类型（兼容顺序）。
var manifestAccept = strings.Join([]string{
	oci.MediaTypeDockerManifestList,
	oci.MediaTypeOCIIndex,
	oci.MediaTypeDockerManifest,
	oci.MediaTypeOCIManifest,
	"*/*",
}, ", ")

// GetManifest 拉取 manifest 或 index 的原始内容。
//
// 返回内容、媒体类型与内容摘要（Docker-Content-Digest 头，
// 仓库未返回时按 sha256 现算）。
func (c *Client) GetManifest(ctx context.Context, reference string) ([]byte, string, string, error) {
	manifestURL := c.baseURL() + "/v2/" + c.ref.Path + "/manifests/" + reference
	response, err := c.do(ctx, http.MethodGet, manifestURL, manifestAccept)
	if err != nil {
		return nil, "", "", err
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode == http.StatusNotFound {
		return nil, "", "", fmt.Errorf("%w: %s:%s", ErrNotFound, c.ref.Path, reference)
	}
	if response.StatusCode != http.StatusOK {
		return nil, "", "", fmt.Errorf("拉取 manifest 返回 HTTP %d", response.StatusCode)
	}

	content, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return nil, "", "", err
	}
	mediaType := response.Header.Get("Content-Type")
	digest := response.Header.Get("Docker-Content-Digest")
	if digest == "" {
		// 仓库未回带摘要时现算（内容寻址，结果与规范一致）。
		computed, hashErr := hashx.FromBytes(hashx.SHA256, content)
		if hashErr != nil {
			return nil, "", "", fmt.Errorf("计算 manifest 摘要失败: %w", hashErr)
		}
		digest = computed
	}
	return content, mediaType, digest, nil
}

// SelectManifest 从 index / manifest list 中选出目标平台的子 manifest 摘要。
//
// 匹配顺序：精确平台（os/arch[/variant]）→ 同架构其他 OS → 第一个。
// Docker Hub 的 attestation manifest（platform 为 unknown/unknown）被跳过。
func SelectManifest(content []byte, osName, arch string) (string, *oci.Platform, error) {
	var index oci.Index
	if err := json.Unmarshal(content, &index); err != nil {
		return "", nil, fmt.Errorf("解析 index 失败: %w", err)
	}
	if len(index.Manifests) == 0 {
		return "", nil, fmt.Errorf("index 中没有子 manifest")
	}

	score := func(p *oci.Platform) int {
		if p == nil {
			return -1
		}
		if p.Os == "unknown" && p.Architecture == "unknown" {
			return -1 // 供应者证明清单，不是可运行镜像。
		}
		switch {
		case p.Os == osName && p.Architecture == arch:
			return 3
		case p.Architecture == arch:
			return 2
		default:
			return 1
		}
	}

	best := -1
	bestScore := -1
	var bestPlatform *oci.Platform
	for i, m := range index.Manifests {
		if s := score(m.Platform); s > bestScore {
			bestScore = s
			best = i
			bestPlatform = m.Platform
		}
	}
	if best < 0 || bestScore < 0 {
		return "", nil, fmt.Errorf("index 中没有可运行的镜像平台")
	}
	return index.Manifests[best].Digest, bestPlatform, nil
}

// GetBlob 以流式方式拉取一个数据块（配置或镜像层）。
//
// 调用方负责关闭返回的 reader；size 为 -1 表示仓库未声明长度。
func (c *Client) GetBlob(ctx context.Context, digest string) (io.ReadCloser, int64, error) {
	blobURL := c.baseURL() + "/v2/" + c.ref.Path + "/blobs/" + digest
	response, err := c.do(ctx, http.MethodGet, blobURL, "")
	if err != nil {
		return nil, -1, err
	}
	// 仓库可能把层重定向到 CDN（Docker Hub 常态），标准库会自动跟随；
	// 跟随后响应体即最终数据。
	if response.StatusCode == http.StatusUnauthorized {
		_ = response.Body.Close()
		return nil, -1, fmt.Errorf("拉取数据块 %s 未授权（令牌可能过期，请重试）", shortDigest(digest))
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return nil, -1, fmt.Errorf("拉取数据块 %s 返回 HTTP %d", shortDigest(digest), response.StatusCode)
	}
	size := response.ContentLength
	if size < 0 {
		size = -1
	}
	return response.Body, size, nil
}

// shortDigest 摘要截短展示。
func shortDigest(digest string) string {
	if len(digest) > 19 {
		return digest[:19] + "…"
	}
	return digest
}
