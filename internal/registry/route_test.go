package registry

import (
	"testing"

	"github.com/xrepo/xrepo/internal/pkg/hashx"
)

// TestParseRoute 覆盖 Registry 路径解析的全部分支。
func TestParseRoute(t *testing.T) {
	cases := []struct {
		name       string
		path       string
		wantAction routeAction
		wantRepo   string
		wantRef    string
		wantErr    bool
	}{
		{
			name:       "单段仓库 manifest",
			path:       "nginx/manifests/latest",
			wantAction: actionManifestGet,
			wantRepo:   "nginx",
			wantRef:    "latest",
		},
		{
			name:       "两级仓库 manifest 按摘要",
			path:       "library/nginx/manifests/sha256:abc",
			wantAction: actionManifestGet,
			wantRepo:   "library/nginx",
			wantRef:    "sha256:abc",
		},
		{
			name:       "blob 拉取",
			path:       "library/nginx/blobs/sha256:abc",
			wantAction: actionBlobGet,
			wantRepo:   "library/nginx",
		},
		{
			name:       "开启上传",
			path:       "library/nginx/blobs/uploads/",
			wantAction: actionBlobUploadStart,
			wantRepo:   "library/nginx",
		},
		{
			name:       "标签列表",
			path:       "library/nginx/tags/list",
			wantAction: actionTagsList,
			wantRepo:   "library/nginx",
		},
		{
			name:       "referrers 查询",
			path:       "library/nginx/referrers/sha256:abc",
			wantAction: actionReferrers,
			wantRepo:   "library/nginx",
		},
		{
			name:    "缺少 manifest 引用",
			path:    "library/nginx/manifests/",
			wantErr: true,
		},
		{
			name:    "无法识别的路径",
			path:    "library/nginx/unknown/segment",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			route, err := parseRoute(tc.path)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("期望解析失败: %s", tc.path)
				}
				return
			}
			if err != nil {
				t.Fatalf("解析失败: %v", err)
			}
			if route.Action != tc.wantAction {
				t.Fatalf("动作错误: 期望 %s，实际 %s", tc.wantAction, route.Action)
			}
			if route.Repository != tc.wantRepo {
				t.Fatalf("仓库错误: 期望 %s，实际 %s", tc.wantRepo, route.Repository)
			}
			if tc.wantRef != "" && route.Reference != tc.wantRef {
				t.Fatalf("引用错误: 期望 %s，实际 %s", tc.wantRef, route.Reference)
			}
		})
	}
}

// TestParseContentRangeStart 验证 Content-Range 偏移解析。
func TestParseContentRangeStart(t *testing.T) {
	cases := []struct {
		value   string
		want    int64
		wantErr bool
	}{
		{value: "0-1023", want: 0},
		{value: "1024-2047", want: 1024},
		{value: "bytes 100-200", want: 100},
		{value: "abc", wantErr: true},
		{value: "-100", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			got, err := parseContentRangeStart(tc.value)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("期望解析失败: %s", tc.value)
				}
				return
			}
			if err != nil {
				t.Fatalf("解析失败: %v", err)
			}
			if got != tc.want {
				t.Fatalf("期望 %d，实际 %d", tc.want, got)
			}
		})
	}
}

// ociDigestOf 计算内容的 sha256 摘要，供协议测试复用。
func ociDigestOf(content []byte) (string, error) {
	return hashx.FromBytes(hashx.SHA256, content)
}
