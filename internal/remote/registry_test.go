package remote

import (
	"testing"

	"github.com/xrepo/xrepo/internal/oci"
)

// TestParseRef 镜像引用解析：覆盖 Docker Hub 官方镜像、
// 命名空间镜像、第三方仓库与带端口的自建仓库。
func TestParseRef(t *testing.T) {
	cases := []struct {
		input string
		host  string
		path  string
		tag   string
		fail  bool
	}{
		{input: "nginx:1.25", host: "docker.io", path: "library/nginx", tag: "1.25"},
		{input: "nginx", host: "docker.io", path: "library/nginx", tag: "latest"},
		{input: "bitnami/redis:7.2", host: "docker.io", path: "bitnami/redis", tag: "7.2"},
		{input: "ghcr.io/org/img:v1", host: "ghcr.io", path: "org/img", tag: "v1"},
		{input: "quay.io/a/b", host: "quay.io", path: "a/b", tag: "latest"},
		{input: "registry.example.com:5000/a/b:v2", host: "registry.example.com:5000", path: "a/b", tag: "v2"},
		{input: "localhost:5000/foo:dev", host: "localhost:5000", path: "foo", tag: "dev"},
		{input: "", fail: true},
		{input: "nginx@", fail: true},
		{input: "nginx@sha256:abc", fail: true},
	}
	for _, tc := range cases {
		ref, err := ParseRef(tc.input)
		if tc.fail {
			if err == nil {
				t.Errorf("ParseRef(%q) 应失败，实际成功: %+v", tc.input, ref)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseRef(%q) 失败: %v", tc.input, err)
			continue
		}
		if ref.Host != tc.host || ref.Path != tc.path || ref.Tag != tc.tag {
			t.Errorf("ParseRef(%q) = %s/%s:%s，期望 %s/%s:%s",
				tc.input, ref.Host, ref.Path, ref.Tag, tc.host, tc.path, tc.tag)
		}
	}
}

// indexSample 多架构 index 样例：arm64、amd64 与 attestation 清单。
const indexSample = `{
  "manifests": [
    {"digest": "sha256:att001", "mediaType": "application/vnd.oci.image.manifest.v1+json",
     "platform": {"architecture": "unknown", "os": "unknown"}},
    {"digest": "sha256:amd64001", "mediaType": "application/vnd.oci.image.manifest.v1+json",
     "platform": {"architecture": "amd64", "os": "linux"}},
    {"digest": "sha256:arm64001", "mediaType": "application/vnd.oci.image.manifest.v1+json",
     "platform": {"architecture": "arm64", "os": "linux"}}
  ]
}`

// TestSelectManifest 平台选择：精确匹配优先，attestation 清单被跳过。
func TestSelectManifest(t *testing.T) {
	digest, platform, err := SelectManifest([]byte(indexSample), "linux", "arm64")
	if err != nil {
		t.Fatalf("选择失败: %v", err)
	}
	if digest != "sha256:arm64001" {
		t.Errorf("arm64 应选中 arm64001，实际 %s", digest)
	}
	if platform == nil || platform.Architecture != "arm64" {
		t.Errorf("平台信息不正确: %v", platform)
	}

	digest, _, err = SelectManifest([]byte(indexSample), "linux", "amd64")
	if err != nil {
		t.Fatalf("选择失败: %v", err)
	}
	if digest != "sha256:amd64001" {
		t.Errorf("amd64 应选中 amd64001，实际 %s", digest)
	}

	// 同架构其他 OS 也能命中（回退语义）。
	digest, _, err = SelectManifest([]byte(indexSample), "darwin", "arm64")
	if err != nil || digest != "sha256:arm64001" {
		t.Errorf("darwin/arm64 应回退到 linux/arm64，实际 %s（err=%v）", digest, err)
	}
}

// TestParseChallenge 鉴权质询解析。
func TestParseChallenge(t *testing.T) {
	challenge := `Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/nginx:pull"`
	params := parseChallenge(challenge)
	if params["realm"] != "https://auth.docker.io/token" ||
		params["service"] != "registry.docker.io" ||
		params["scope"] != "repository:library/nginx:pull" {
		t.Errorf("质询解析不正确: %v", params)
	}
}

// 编译期使用检查。
var _ = oci.MediaTypeOCIIndex
