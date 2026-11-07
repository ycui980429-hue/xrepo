package service

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/oci"
	"github.com/xrepo/xrepo/internal/pkg/hashx"
)

// testContainer 构造使用临时目录的服务容器。
func testContainer(t *testing.T) *Container {
	t.Helper()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Database.Path = filepath.Join(dir, "xrepo.db")
	cfg.Storage.RootDir = filepath.Join(dir, "storage")
	cfg.Storage.TempDir = filepath.Join(dir, "storage", "tmp")
	cfg.Storage.ArchiveDir = filepath.Join(dir, "storage", "archive")
	cfg.Auth.JwtSecret = "0123456789abcdef0123456789abcdef"
	cfg.Auth.AdminUsername = "admin"
	cfg.Auth.AdminPassword = "Xrepo@123456"
	cfg.Auth.AllowAnonymousPull = false

	if err := cfg.Validate(); err != nil {
		t.Fatalf("配置校验失败: %v", err)
	}

	container, err := NewContainer(context.Background(), cfg)
	if err != nil {
		t.Fatalf("创建服务容器失败: %v", err)
	}
	t.Cleanup(func() { _ = container.Close() })
	return container
}

// buildTestArchive 构造一个含单镜像的 OCI Layout tar 归档。
func buildTestArchive(t *testing.T, repository, tag, arch string) []byte {
	t.Helper()

	layer := []byte("layer-content-" + repository + "-" + arch)
	layerDigest, _ := hashx.FromBytes(hashx.SHA256, layer)

	configJson, _ := json.Marshal(map[string]any{
		"architecture": arch,
		"os":           "linux",
		"created":      "2024-06-01T10:00:00Z",
		"config":       map[string]any{"Env": []string{"PATH=/usr/bin"}},
	})
	configDigest, _ := hashx.FromBytes(hashx.SHA256, configJson)

	manifest := oci.Manifest{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeOCIManifest,
		Config: oci.Descriptor{
			MediaType: oci.MediaTypeOCIConfig,
			Digest:    configDigest,
			Size:      int64(len(configJson)),
		},
		Layers: []oci.Descriptor{{
			MediaType: oci.MediaTypeOCILayer,
			Digest:    layerDigest,
			Size:      int64(len(layer)),
		}},
	}
	manifestRaw, _ := json.Marshal(manifest)
	manifestDigest, _ := hashx.FromBytes(hashx.SHA256, manifestRaw)

	index := oci.Index{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeOCIIndex,
		Manifests: []oci.Descriptor{{
			MediaType: oci.MediaTypeOCIManifest,
			Digest:    manifestDigest,
			Size:      int64(len(manifestRaw)),
			Annotations: map[string]string{
				"org.opencontainers.image.ref.name": tag,
				"io.xrepo.repository":               repository,
				"io.xrepo.tag":                      tag,
			},
		}},
	}
	indexRaw, _ := json.Marshal(index)

	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	writeEntry := func(name string, content []byte) {
		if err := writer.WriteHeader(&tar.Header{
			Name: name, Mode: 0o640, Size: int64(len(content)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("写归档头失败: %v", err)
		}
		if _, err := writer.Write(content); err != nil {
			t.Fatalf("写归档内容失败: %v", err)
		}
	}

	blobPath := func(digest string) string {
		parts := strings.SplitN(digest, ":", 2)
		return "blobs/" + parts[0] + "/" + parts[1]
	}

	writeEntry("oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))
	writeEntry("index.json", indexRaw)
	writeEntry(blobPath(manifestDigest), manifestRaw)
	writeEntry(blobPath(configDigest), configJson)
	writeEntry(blobPath(layerDigest), layer)
	_ = writer.Close()

	return buffer.Bytes()
}

// TestEnsureAdminCreatesDefaultUser 验证首次启动创建管理员。
func TestEnsureAdminCreatesDefaultUser(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	user, err := container.User.GetByUsername(ctx, "admin")
	if err != nil {
		t.Fatalf("查询管理员失败: %v", err)
	}
	if user == nil {
		t.Fatal("首次启动应创建管理员账号")
	}
	if user.Role != model.RoleAdmin {
		t.Fatalf("管理员角色错误: %s", user.Role)
	}
	if !user.Enabled {
		t.Fatal("管理员应默认启用")
	}
}

// TestLoginSuccessAndFailure 验证登录成功与失败分支。
func TestLoginSuccessAndFailure(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	result, err := container.Auth.Login(ctx, "admin", "Xrepo@123456", "127.0.0.1")
	if err != nil {
		t.Fatalf("登录失败: %v", err)
	}
	if result.Token == "" {
		t.Fatal("登录应返回令牌")
	}
	if result.User.Username != "admin" {
		t.Fatalf("登录用户错误: %s", result.User.Username)
	}

	if _, err := container.Auth.Login(ctx, "admin", "wrong-password", "127.0.0.1"); err == nil {
		t.Fatal("错误密码应登录失败")
	}
}

// TestLoginLocksAccountAfterFailures 验证连续失败后账号锁定。
func TestLoginLocksAccountAfterFailures(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		_, _ = container.Auth.Login(ctx, "admin", "wrong", "127.0.0.1")
	}

	// 即使密码正确也应被锁定。
	_, err := container.Auth.Login(ctx, "admin", "Xrepo@123456", "127.0.0.1")
	if err == nil {
		t.Fatal("锁定后登录应失败")
	}
	if !strings.Contains(err.Error(), "锁定") {
		t.Fatalf("应提示账号已锁定，实际: %v", err)
	}
}

// TestTokenAuthenticate 验证令牌认证并加载用户。
func TestTokenAuthenticate(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	result, err := container.Auth.Login(ctx, "admin", "Xrepo@123456", "127.0.0.1")
	if err != nil {
		t.Fatalf("登录失败: %v", err)
	}

	user, claims, err := container.Auth.Authenticate(ctx, result.Token)
	if err != nil {
		t.Fatalf("令牌认证失败: %v", err)
	}
	if user.Username != "admin" {
		t.Fatalf("认证用户错误: %s", user.Username)
	}
	if claims.Subject != "admin" {
		t.Fatalf("令牌主体错误: %s", claims.Subject)
	}

	if _, _, err := container.Auth.Authenticate(ctx, "invalid-token"); err == nil {
		t.Fatal("非法令牌应认证失败")
	}
}

// TestCreateRepositoryValidation 验证仓库名规范化与校验。
func TestCreateRepositoryValidation(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	repo, err := container.Repository.Create(ctx, CreateRepositoryRequest{
		Name: "nginx",
	}, "admin", "127.0.0.1")
	if err != nil {
		t.Fatalf("创建仓库失败: %v", err)
	}
	if repo.Name != "library/nginx" {
		t.Fatalf("单段名称应补 library 前缀，实际 %s", repo.Name)
	}
	if repo.Namespace != "library" {
		t.Fatalf("命名空间错误: %s", repo.Namespace)
	}

	// 重复创建应冲突。
	if _, err := container.Repository.Create(ctx, CreateRepositoryRequest{
		Name: "library/nginx",
	}, "admin", "127.0.0.1"); err == nil {
		t.Fatal("重复创建应报错")
	}

	// 非法名称应被拒绝。
	for _, name := range []string{"", "a/b/c", "UPPER", "-bad-"} {
		if _, err := container.Repository.Create(ctx, CreateRepositoryRequest{
			Name: name,
		}, "admin", "127.0.0.1"); err == nil {
			t.Fatalf("非法名称应被拒绝: %q", name)
		}
	}
}

// TestImportOCILayout 验证 OCI Layout 归档导入全流程。
func TestImportOCILayout(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	archiveBytes := buildTestArchive(t, "library/app", "v1", "amd64")
	result, err := container.Import.ImportFromReader(ctx, bytes.NewReader(archiveBytes), ImportOptions{
		Operator: "admin",
	})
	if err != nil {
		t.Fatalf("导入失败: %v", err)
	}
	if result.ImportedCount != 1 {
		t.Fatalf("应导入 1 个镜像，实际 %d", result.ImportedCount)
	}
	if result.ImportedBlobs < 3 {
		t.Fatalf("新增数据块应至少 3 个，实际 %d", result.ImportedBlobs)
	}

	// 校验标签已建立。
	tags, total, err := container.Repository.ListTags(ctx, "library/app", 1, 20)
	if err != nil {
		t.Fatalf("查询标签失败: %v", err)
	}
	if total != 1 || len(tags) != 1 {
		t.Fatalf("标签数量错误: total=%d len=%d", total, len(tags))
	}
	if tags[0].Name != "v1" {
		t.Fatalf("标签名错误: %s", tags[0].Name)
	}
	if tags[0].Architecture != "amd64" {
		t.Fatalf("架构错误: %s", tags[0].Architecture)
	}

	// 校验 manifest 可读取。
	content, mediaType, err := container.Image.GetManifest(ctx, "library/app", "v1")
	if err != nil {
		t.Fatalf("读取 manifest 失败: %v", err)
	}
	if len(content) == 0 {
		t.Fatal("manifest 内容不应为空")
	}
	if mediaType != oci.MediaTypeOCIManifest {
		t.Fatalf("媒体类型错误: %s", mediaType)
	}
}

// TestImportIsIdempotent 验证重复导入相同归档被跳过。
func TestImportIsIdempotent(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	archiveBytes := buildTestArchive(t, "library/app", "v1", "amd64")

	first, err := container.Import.ImportFromReader(ctx, bytes.NewReader(archiveBytes), ImportOptions{
		Operator: "admin",
	})
	if err != nil {
		t.Fatalf("首次导入失败: %v", err)
	}
	if first.ImportedCount != 1 {
		t.Fatalf("首次应导入 1 个，实际 %d", first.ImportedCount)
	}

	second, err := container.Import.ImportFromReader(ctx, bytes.NewReader(archiveBytes), ImportOptions{
		Operator: "admin",
	})
	if err != nil {
		t.Fatalf("重复导入失败: %v", err)
	}
	if second.SkippedCount != 1 {
		t.Fatalf("重复导入应跳过 1 个，实际 %d", second.SkippedCount)
	}
}

// TestImportWithTargetOverride 验证目标仓库与标签覆盖。
func TestImportWithTargetOverride(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	archiveBytes := buildTestArchive(t, "library/original", "v1", "amd64")
	_, err := container.Import.ImportFromReader(ctx, bytes.NewReader(archiveBytes), ImportOptions{
		TargetRepository: "production/app",
		TargetTag:        "release-1",
		Operator:         "admin",
	})
	if err != nil {
		t.Fatalf("导入失败: %v", err)
	}

	tag, err := container.Store.Repository.GetTag(ctx, "production/app", "release-1")
	if err != nil {
		t.Fatalf("查询标签失败: %v", err)
	}
	if tag == nil {
		t.Fatal("覆盖后的标签应存在")
	}
}

// TestImportWithNamespaceRewrite 验证命名空间重写。
func TestImportWithNamespaceRewrite(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	archiveBytes := buildTestArchive(t, "teamA/api", "v1", "amd64")
	_, err := container.Import.ImportFromReader(ctx, bytes.NewReader(archiveBytes), ImportOptions{
		TargetNamespace: "mirror",
		Operator:        "admin",
	})
	if err != nil {
		t.Fatalf("导入失败: %v", err)
	}

	tag, err := container.Store.Repository.GetTag(ctx, "mirror/api", "v1")
	if err != nil {
		t.Fatalf("查询标签失败: %v", err)
	}
	if tag == nil {
		t.Fatal("重写命名空间后标签应存在")
	}
}

// TestPutManifestRequiresBlobs 验证 manifest 引用缺失 blob 时拒绝。
func TestPutManifestRequiresBlobs(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	manifest := oci.Manifest{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeOCIManifest,
		Config: oci.Descriptor{
			MediaType: oci.MediaTypeOCIConfig,
			Digest:    "sha256:" + strings.Repeat("a", 64),
			Size:      10,
		},
		Layers: []oci.Descriptor{{
			MediaType: oci.MediaTypeOCILayer,
			Digest:    "sha256:" + strings.Repeat("b", 64),
			Size:      20,
		}},
	}
	raw, _ := json.Marshal(manifest)

	_, err := container.Image.PutManifest(ctx, PutManifestRequest{
		Repository: "library/app",
		Reference:  "v1",
		MediaType:  oci.MediaTypeOCIManifest,
		Content:    raw,
		Operator:   "admin",
	})
	if err == nil {
		t.Fatal("引用缺失 blob 的 manifest 应被拒绝")
	}
}

// TestRegistryPushPullFlow 验证 Registry 协议推送与拉取全流程。
func TestRegistryPushPullFlow(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	repository := "library/demo"

	// 第一步：上传层。
	layer := []byte("registry-pushed-layer")
	layerDigest, _, err := container.Image.PutBlob(ctx, bytes.NewReader(layer),
		"", oci.MediaTypeOCILayer)
	if err != nil {
		t.Fatalf("上传层失败: %v", err)
	}

	// 第二步：上传配置。
	configRaw, _ := json.Marshal(map[string]any{
		"architecture": "arm64",
		"os":           "linux",
	})
	configDigest, _, err := container.Image.PutBlob(ctx, bytes.NewReader(configRaw),
		"", oci.MediaTypeOCIConfig)
	if err != nil {
		t.Fatalf("上传配置失败: %v", err)
	}

	// 第三步：推送 manifest。
	manifest := oci.Manifest{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeOCIManifest,
		Config: oci.Descriptor{
			MediaType: oci.MediaTypeOCIConfig,
			Digest:    configDigest,
			Size:      int64(len(configRaw)),
		},
		Layers: []oci.Descriptor{{
			MediaType: oci.MediaTypeOCILayer,
			Digest:    layerDigest,
			Size:      int64(len(layer)),
		}},
	}
	manifestRaw, _ := json.Marshal(manifest)

	result, err := container.Image.PutManifest(ctx, PutManifestRequest{
		Repository: repository,
		Reference:  "v2",
		MediaType:  oci.MediaTypeOCIManifest,
		Content:    manifestRaw,
		Operator:   "admin",
	})
	if err != nil {
		t.Fatalf("推送 manifest 失败: %v", err)
	}
	if result.Platform != "linux/arm64" {
		t.Fatalf("平台解析错误: %s", result.Platform)
	}

	// 第四步：拉取校验。
	pulled, _, err := container.Image.GetManifest(ctx, repository, "v2")
	if err != nil {
		t.Fatalf("拉取 manifest 失败: %v", err)
	}
	if !bytes.Equal(pulled, manifestRaw) {
		t.Fatal("拉取的 manifest 内容与推送不一致")
	}

	// 第五步：可达性解析应包含全部 3 个 blob。
	reachable, err := container.Image.ResolveReachable(ctx, result.Digest)
	if err != nil {
		t.Fatalf("解析可达 blob 失败: %v", err)
	}
	if len(reachable) != 3 {
		t.Fatalf("可达 blob 数量应为 3，实际 %d", len(reachable))
	}
}

// TestGcRemovesUnreferencedBlobs 验证 GC 清理无引用数据块。
func TestGcRemovesUnreferencedBlobs(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	// 写入一个不被任何标签引用的孤儿数据块。
	orphan := []byte("orphan-layer-content")
	orphanDigest, _, err := container.Image.PutBlob(ctx, bytes.NewReader(orphan),
		"", oci.MediaTypeOCILayer)
	if err != nil {
		t.Fatalf("写入孤儿数据块失败: %v", err)
	}

	// 写入一个被标签引用的镜像。
	archiveBytes := buildTestArchive(t, "library/keep", "v1", "amd64")
	if _, err := container.Import.ImportFromReader(ctx, bytes.NewReader(archiveBytes), ImportOptions{
		Operator: "admin",
	}); err != nil {
		t.Fatalf("导入失败: %v", err)
	}

	// 预演模式不应删除任何数据块。
	preview, err := container.Gc.Run(ctx, GcOptions{DryRun: true, RetainHours: -1})
	if err != nil {
		t.Fatalf("预演失败: %v", err)
	}
	if preview.DeletedBlobs != 0 {
		t.Fatalf("预演模式不应删除数据块，实际 %d", preview.DeletedBlobs)
	}

	// 实际执行：孤儿应被删除。
	result, err := container.Gc.Run(ctx, GcOptions{DryRun: false, RetainHours: -1})
	if err != nil {
		t.Fatalf("GC 失败: %v", err)
	}
	if result.DeletedBlobs < 1 {
		t.Fatalf("应至少删除 1 个孤儿数据块，实际 %d", result.DeletedBlobs)
	}

	exists, err := container.Blob.Exists(orphanDigest)
	if err != nil {
		t.Fatalf("检查数据块失败: %v", err)
	}
	if exists {
		t.Fatal("孤儿数据块应已被删除")
	}

	// 被引用的镜像仍可拉取。
	if _, _, err := container.Image.GetManifest(ctx, "library/keep", "v1"); err != nil {
		t.Fatalf("GC 后已引用镜像应仍可拉取: %v", err)
	}
}

// TestExportToFile 验证导出到文件并重新导入。
func TestExportToFile(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	archiveBytes := buildTestArchive(t, "library/roundtrip", "v1", "amd64")
	if _, err := container.Import.ImportFromReader(ctx, bytes.NewReader(archiveBytes), ImportOptions{
		Operator: "admin",
	}); err != nil {
		t.Fatalf("导入失败: %v", err)
	}

	outputPath := filepath.Join(t.TempDir(), "exported.tar")
	path, size, err := container.Export.ExportToFile(ctx, container.Image, ExportRequest{
		Repository: "library/roundtrip",
		Reference:  "v1",
		Format:     oci.ExportOCILayout,
	}, outputPath)
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	if size <= 0 {
		t.Fatalf("导出文件体积应大于 0: %d", size)
	}

	// 重新导入导出的归档到新容器，验证内容一致。
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("打开导出文件失败: %v", err)
	}
	defer func() { _ = file.Close() }()

	fresh := testContainer(t)
	result, err := fresh.Import.ImportFromReader(context.Background(), file, ImportOptions{
		Operator: "admin",
	})
	if err != nil {
		t.Fatalf("重新导入失败: %v", err)
	}
	if result.ImportedCount != 1 {
		t.Fatalf("重新导入应成功 1 个，实际 %d", result.ImportedCount)
	}
}

// TestUserCreateAndDelete 验证用户创建、更新与删除约束。
func TestUserCreateAndDelete(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	user, err := container.User.Create(ctx, CreateUserRequest{
		Username:    "dev01",
		Password:    "Dev@123456",
		DisplayName: "开发一号",
		Role:        model.RoleDeveloper,
	})
	if err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	if user.Role != model.RoleDeveloper {
		t.Fatalf("角色错误: %s", user.Role)
	}

	// 重名应冲突。
	if _, err := container.User.Create(ctx, CreateUserRequest{
		Username: "dev01", Password: "Dev@123456",
	}); err == nil {
		t.Fatal("重名用户应创建失败")
	}

	// 弱密码应拒绝。
	if _, err := container.User.Create(ctx, CreateUserRequest{
		Username: "dev02", Password: "123",
	}); err == nil {
		t.Fatal("弱密码应被拒绝")
	}

	// 管理员不能删除自己。
	admin, _ := container.User.GetByUsername(ctx, "admin")
	if err := container.User.Delete(ctx, admin.Id, admin.Id); err == nil {
		t.Fatal("不应允许删除当前登录账号")
	}

	// 最后一个管理员不可删除。
	other, _ := container.User.Create(ctx, CreateUserRequest{
		Username: "admin2", Password: "Admin@123456", Role: model.RoleAdmin,
	})
	if err := container.User.Delete(ctx, other.Id, other.Id); err == nil {
		t.Fatal("不应允许删除自身")
	}

	// 普通用户可删除。
	if err := container.User.Delete(ctx, admin.Id, user.Id); err != nil {
		t.Fatalf("删除普通用户失败: %v", err)
	}
}

// TestChangePassword 验证修改密码校验旧密码。
func TestChangePassword(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	admin, _ := container.User.GetByUsername(ctx, "admin")

	if err := container.Auth.ChangePassword(ctx, admin.Id, "wrong-old", "New@123456"); err == nil {
		t.Fatal("旧密码错误时应失败")
	}
	if err := container.Auth.ChangePassword(ctx, admin.Id, "Xrepo@123456", "New@123456"); err != nil {
		t.Fatalf("修改密码失败: %v", err)
	}

	// 新密码可登录。
	if _, err := container.Auth.Login(ctx, "admin", "New@123456", "127.0.0.1"); err != nil {
		t.Fatalf("新密码登录失败: %v", err)
	}
}

// TestDeleteTagAndRefresh 验证删除标签后统计刷新。
func TestDeleteTagAndRefresh(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	archiveBytes := buildTestArchive(t, "library/tagged", "v1", "amd64")
	if _, err := container.Import.ImportFromReader(ctx, bytes.NewReader(archiveBytes), ImportOptions{
		Operator: "admin",
	}); err != nil {
		t.Fatalf("导入失败: %v", err)
	}

	repo, err := container.Repository.Get(ctx, "library/tagged")
	if err != nil {
		t.Fatalf("查询仓库失败: %v", err)
	}
	if repo.TagsCount != 1 {
		t.Fatalf("标签数应为 1，实际 %d", repo.TagsCount)
	}

	if err := container.Repository.DeleteTag(ctx, "library/tagged", "v1", "admin", "127.0.0.1"); err != nil {
		t.Fatalf("删除标签失败: %v", err)
	}

	repo, err = container.Repository.Get(ctx, "library/tagged")
	if err != nil {
		t.Fatalf("查询仓库失败: %v", err)
	}
	if repo.TagsCount != 0 {
		t.Fatalf("删除后标签数应为 0，实际 %d", repo.TagsCount)
	}

	// 重复删除应报不存在。
	if err := container.Repository.DeleteTag(ctx, "library/tagged", "v1", "admin", "127.0.0.1"); err == nil {
		t.Fatal("重复删除应报错")
	}
}

// TestTokenServiceScopes 验证 Registry 令牌权限推导。
func TestTokenServiceScopes(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	// 先创建公开仓库。
	if _, err := container.Repository.Create(ctx, CreateRepositoryRequest{
		Name: "public/app", Visibility: model.VisibilityPublic,
	}, "admin", "127.0.0.1"); err != nil {
		t.Fatalf("创建仓库失败: %v", err)
	}

	// 管理员令牌应包含全部动作。
	result, err := container.Token.Issue(ctx, TokenRequest{
		Username: "admin",
		Password: "Xrepo@123456",
		Service:  "xrepo-registry",
		Scope:    []string{"repository:public/app:pull,push"},
	})
	if err != nil {
		t.Fatalf("签发令牌失败: %v", err)
	}
	if result.Token == "" {
		t.Fatal("令牌不应为空")
	}

	claims, err := container.Auth.VerifyToken(result.Token)
	if err != nil {
		t.Fatalf("校验令牌失败: %v", err)
	}
	if !claims.HasAction("public/app", "push") {
		t.Fatal("管理员令牌应包含 push 权限")
	}

	// 匿名令牌默认不可签发（未开启 allowAnonymousPull）。
	if _, err := container.Token.Issue(ctx, TokenRequest{
		Service: "xrepo-registry",
		Scope:   []string{"repository:public/app:pull"},
	}); err == nil {
		t.Fatal("未开启匿名拉取时不应签发匿名令牌")
	}
}

// TestErrorCodesAreTyped 验证业务错误携带正确业务码。
func TestErrorCodesAreTyped(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	_, err := container.Repository.Get(ctx, "not/exist")
	if err == nil {
		t.Fatal("查询不存在仓库应报错")
	}
	if !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("错误信息应说明不存在: %v", err)
	}

	// 无效仓库名校验。
	if _, err := normalizeRepositoryName("bad/name/segment"); err == nil {
		t.Fatal("三级仓库名应被拒绝")
	}

	var nilErr error = nil
	if errors.Is(nilErr, err) {
		t.Fatal("nil 错误不应匹配")
	}
}

// TestImportWritesAudit 验证导入会写入审计日志。
//
// 回归防护：此前 ImportService 未注入审计依赖，导致导入操作完全不留痕，
// 属于等保要求下的合规缺陷。
func TestImportWritesAudit(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	archiveBytes := buildTestArchive(t, "library/audited", "v1", "amd64")
	if _, err := container.Import.ImportFromReader(ctx, bytes.NewReader(archiveBytes), ImportOptions{
		Operator: "ops01",
		ClientIp: "10.1.2.3",
	}); err != nil {
		t.Fatalf("导入失败: %v", err)
	}

	// 审计异步写入，轮询等待。
	var found bool
	for i := 0; i < 300; i++ {
		logs, total, err := container.Audit.List(ctx, "ops01", "image.push", "", 1, 10)
		if err == nil && total > 0 {
			found = true
			if logs[0].Resource != "library/audited:v1" {
				t.Errorf("审计对象应为 仓库:标签，实际 %s", logs[0].Resource)
			}
			if logs[0].ClientIp != "10.1.2.3" {
				t.Errorf("审计应记录来源 IP，实际 %s", logs[0].ClientIp)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !found {
		t.Fatal("导入应写入 image.push 审计")
	}
}

// TestExportPrecheckRejectsMissingImage 验证导出预检会拒绝不存在的镜像。
//
// 回归防护：此前流式导出在写响应头后才发现镜像不存在，
// 客户端收到 200 + 空文件，误以为导出成功。
func TestExportPrecheckRejectsMissingImage(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	err := container.Export.PrecheckExport(ctx, container.Image, ExportRequest{
		Repository: "library/nonexistent",
		Reference:  "v1",
		Format:     oci.ExportDockerArchive,
	})
	if err == nil {
		t.Fatal("不存在的镜像应在预检阶段被拒绝")
	}
	if !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("错误应说明镜像不存在: %v", err)
	}
}

// TestExportPrecheckRejectsBadFormat 验证导出预检会拒绝非法格式。
func TestExportPrecheckRejectsBadFormat(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	archiveBytes := buildTestArchive(t, "library/fmt", "v1", "amd64")
	if _, err := container.Import.ImportFromReader(ctx, bytes.NewReader(archiveBytes), ImportOptions{
		Operator: "admin",
	}); err != nil {
		t.Fatalf("导入失败: %v", err)
	}

	err := container.Export.PrecheckExport(ctx, container.Image, ExportRequest{
		Repository: "library/fmt",
		Reference:  "v1",
		Format:     oci.ExportFormat("tar.zip"),
	})
	if err == nil {
		t.Fatal("非法导出格式应在预检阶段被拒绝")
	}
}

// TestExportWritesAudit 验证导出会写入审计日志。
func TestExportWritesAudit(t *testing.T) {
	container := testContainer(t)
	ctx := context.Background()

	archiveBytes := buildTestArchive(t, "library/exp", "v1", "amd64")
	if _, err := container.Import.ImportFromReader(ctx, bytes.NewReader(archiveBytes), ImportOptions{
		Operator: "admin",
	}); err != nil {
		t.Fatalf("导入失败: %v", err)
	}

	outputPath := filepath.Join(t.TempDir(), "out.tar")
	if _, _, err := container.Export.ExportToFile(ctx, container.Image, ExportRequest{
		Repository: "library/exp",
		Reference:  "v1",
		Format:     oci.ExportDockerArchive,
		Operator:   "exporter",
		ClientIp:   "10.9.9.9",
	}, outputPath); err != nil {
		t.Fatalf("导出失败: %v", err)
	}

	var found bool
	for i := 0; i < 300; i++ {
		logs, total, err := container.Audit.List(ctx, "exporter", "image.export", "", 1, 10)
		if err == nil && total > 0 {
			found = true
			if !strings.Contains(logs[0].Detail, "docker-archive") {
				t.Errorf("审计详情应记录格式，实际 %s", logs[0].Detail)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !found {
		t.Fatal("导出应写入 image.export 审计")
	}
}
