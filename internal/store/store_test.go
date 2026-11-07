package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/model"
)

// newTestStore 构造使用临时目录的仓储实例。
func newTestStore(t *testing.T) *Store {
	t.Helper()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Database.Path = filepath.Join(dir, "test.db")
	cfg.Storage.RootDir = filepath.Join(dir, "storage")
	cfg.Auth.JwtSecret = "0123456789abcdef0123456789abcdef"

	st, err := Open(cfg)
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// TestUserCRUD 验证用户仓储基本操作。
func TestUserCRUD(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	user := &model.User{
		Id:           "user-1",
		Username:     "tester",
		PasswordHash: "hash",
		DisplayName:  "测试员",
		Role:         model.RoleDeveloper,
		Enabled:      true,
	}
	if err := st.User.Create(ctx, user); err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}

	loaded, err := st.User.GetByUsername(ctx, "tester")
	if err != nil {
		t.Fatalf("查询用户失败: %v", err)
	}
	if loaded == nil || loaded.DisplayName != "测试员" {
		t.Fatalf("用户数据错误: %+v", loaded)
	}

	if _, err := st.User.GetByUsername(ctx, "not-exist"); err != nil {
		t.Fatalf("查询不存在用户不应报错: %v", err)
	}
	if missing, _ := st.User.GetByUsername(ctx, "not-exist"); missing != nil {
		t.Fatal("不存在用户应返回 nil")
	}

	loaded.DisplayName = "已更新"
	if err := st.User.Update(ctx, loaded); err != nil {
		t.Fatalf("更新用户失败: %v", err)
	}

	if err := st.User.UpdatePassword(ctx, user.Id, "newhash"); err != nil {
		t.Fatalf("更新密码失败: %v", err)
	}

	total, err := st.User.CountAll(ctx)
	if err != nil || total != 1 {
		t.Fatalf("用户总数错误: %d err=%v", total, err)
	}

	if err := st.User.Delete(ctx, user.Id); err != nil {
		t.Fatalf("删除用户失败: %v", err)
	}
	if err := st.User.Delete(ctx, user.Id); err == nil {
		t.Fatal("重复删除应报错")
	}
}

// TestUserLockedUntilRoundTrip 验证锁定时间正确持久化与读出。
func TestUserLockedUntilRoundTrip(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	lockedUntil := time.Now().Add(15 * time.Minute).Truncate(time.Second)
	user := &model.User{
		Id: "user-locked", Username: "locked", PasswordHash: "hash",
		Role: model.RoleReader, Enabled: true, LockedUntil: &lockedUntil,
	}
	if err := st.User.Create(ctx, user); err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}

	loaded, _ := st.User.GetByUsername(ctx, "locked")
	if !loaded.IsLocked(time.Now()) {
		t.Fatalf("账号应处于锁定状态: %v", loaded.LockedUntil)
	}
	if loaded.LockedUntil == nil || loaded.LockedUntil.Unix() != lockedUntil.Unix() {
		t.Fatalf("锁定时间不一致: %v vs %v", loaded.LockedUntil, lockedUntil)
	}
	// 从未登录的用户不应带出零值时间。
	if loaded.LastLoginAt != nil {
		t.Fatalf("未登录用户不应有最近登录时间: %v", loaded.LastLoginAt)
	}
}

// TestRepositoryAndTagCRUD 验证仓库与标签仓储操作。
func TestRepositoryAndTagCRUD(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	repo := &model.Repository{
		Id: "repo-1", Name: "library/nginx", Namespace: "library",
		Visibility: model.VisibilityPrivate, CreatedBy: "admin",
	}
	if err := st.Repository.Create(ctx, repo); err != nil {
		t.Fatalf("创建仓库失败: %v", err)
	}

	// 唯一约束：重复创建应失败。
	dup := &model.Repository{
		Id: "repo-2", Name: "library/nginx", Namespace: "library",
		Visibility: model.VisibilityPrivate,
	}
	if err := st.Repository.Create(ctx, dup); err == nil {
		t.Fatal("重复仓库名应报错")
	}

	// Ensure 幂等。
	ensured, err := st.Repository.Ensure(ctx, "library/nginx", "admin")
	if err != nil {
		t.Fatalf("Ensure 失败: %v", err)
	}
	if ensured.Id != "repo-1" {
		t.Fatalf("Ensure 应返回已存在仓库: %s", ensured.Id)
	}

	// 标签写入与更新。
	tag := &model.Tag{
		Id: "tag-1", RepositoryId: repo.Id, RepositoryName: repo.Name,
		Name: "v1", Digest: "sha256:" + "a", MediaType: "application/vnd.oci.image.manifest.v1+json",
		Platform: "linux/amd64", Architecture: "amd64", Os: "linux", PushedBy: "admin",
	}
	if err := st.Repository.UpsertTag(ctx, tag); err != nil {
		t.Fatalf("写入标签失败: %v", err)
	}

	loaded, err := st.Repository.GetTag(ctx, "library/nginx", "v1")
	if err != nil {
		t.Fatalf("查询标签失败: %v", err)
	}
	if loaded == nil || loaded.Digest != tag.Digest {
		t.Fatalf("标签数据错误: %+v", loaded)
	}

	// 更新指向新摘要。
	updated := &model.Tag{
		RepositoryId: repo.Id, RepositoryName: repo.Name, Name: "v1",
		Digest: "sha256:b", Platform: "linux/arm64", Architecture: "arm64", Os: "linux",
	}
	if err := st.Repository.UpsertTag(ctx, updated); err != nil {
		t.Fatalf("更新标签失败: %v", err)
	}
	loaded, _ = st.Repository.GetTag(ctx, "library/nginx", "v1")
	if loaded.Digest != "sha256:b" {
		t.Fatalf("标签摘要未更新: %s", loaded.Digest)
	}
	if loaded.Id != "tag-1" {
		t.Fatalf("更新应复用原主键: %s", loaded.Id)
	}

	// 统计刷新。
	if err := st.Repository.RefreshStats(ctx, repo.Id); err != nil {
		t.Fatalf("刷新统计失败: %v", err)
	}
	refreshed, _ := st.Repository.GetById(ctx, repo.Id)
	if refreshed.TagsCount != 1 {
		t.Fatalf("标签数应为 1，实际 %d", refreshed.TagsCount)
	}

	// 删除仓库应级联删除标签。
	if err := st.Repository.Delete(ctx, repo.Id); err != nil {
		t.Fatalf("删除仓库失败: %v", err)
	}
	tags, total, _ := st.Repository.ListTags(ctx, "library/nginx", 1, 10)
	if total != 0 || len(tags) != 0 {
		t.Fatalf("删除仓库后标签应清空: total=%d", total)
	}
}

// TestBlobRefsAndUnreachable 验证引用关系与不可达计算。
func TestBlobRefsAndUnreachable(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	manifestDigest := "sha256:manifest1"
	configDigest := "sha256:config1"
	layerDigest := "sha256:layer1"
	orphanDigest := "sha256:orphan1"

	for _, blob := range []*model.Blob{
		{Digest: manifestDigest, Kind: model.BlobKindManifest, SizeBytes: 100},
		{Digest: configDigest, Kind: model.BlobKindConfig, SizeBytes: 50},
		{Digest: layerDigest, Kind: model.BlobKindLayer, SizeBytes: 1000},
		{Digest: orphanDigest, Kind: model.BlobKindLayer, SizeBytes: 2000},
	} {
		if err := st.Blob.Create(ctx, blob); err != nil {
			t.Fatalf("写入数据块失败: %v", err)
		}
	}

	refs := []BlobRef{
		{OwnerDigest: manifestDigest, RefDigest: configDigest, SizeBytes: 50},
		{OwnerDigest: manifestDigest, RefDigest: layerDigest, SizeBytes: 1000},
	}
	if err := st.Blob.AddRefs(ctx, refs); err != nil {
		t.Fatalf("写入引用失败: %v", err)
	}

	listed, err := st.Blob.ListRefsByOwner(ctx, manifestDigest)
	if err != nil || len(listed) != 2 {
		t.Fatalf("引用数量错误: %d err=%v", len(listed), err)
	}

	// 建立标签使 manifest 可达。
	repo := &model.Repository{
		Id: "repo-gc", Name: "library/gc", Namespace: "library",
		Visibility: model.VisibilityPrivate,
	}
	if err := st.Repository.Create(ctx, repo); err != nil {
		t.Fatalf("创建仓库失败: %v", err)
	}
	if err := st.Repository.UpsertTag(ctx, &model.Tag{
		Id: "tag-gc", RepositoryId: repo.Id, RepositoryName: repo.Name,
		Name: "v1", Digest: manifestDigest,
	}); err != nil {
		t.Fatalf("写入标签失败: %v", err)
	}

	unreachable, err := st.Blob.Unreachable(ctx, time.Time{})
	if err != nil {
		t.Fatalf("计算不可达失败: %v", err)
	}
	if len(unreachable) != 1 {
		t.Fatalf("应只有 1 个不可达数据块，实际 %d", len(unreachable))
	}
	if unreachable[0].Digest != orphanDigest {
		t.Fatalf("不可达数据块错误: %s", unreachable[0].Digest)
	}

	// 统计。
	stats, err := st.Blob.Stats(ctx)
	if err != nil {
		t.Fatalf("统计失败: %v", err)
	}
	if stats.BlobCount != 4 {
		t.Fatalf("数据块数量错误: %d", stats.BlobCount)
	}
	if stats.TotalBytes != 3150 {
		t.Fatalf("总字节数错误: %d", stats.TotalBytes)
	}
}

// TestBlobCreateIsIdempotent 验证相同摘要重复写入不报错。
func TestBlobCreateIsIdempotent(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	blob := &model.Blob{Digest: "sha256:dup", Kind: model.BlobKindLayer, SizeBytes: 10}
	if err := st.Blob.Create(ctx, blob); err != nil {
		t.Fatalf("首次写入失败: %v", err)
	}
	if err := st.Blob.Create(ctx, blob); err != nil {
		t.Fatalf("重复写入应幂等: %v", err)
	}

	exists, err := st.Blob.Exists(ctx, "sha256:dup")
	if err != nil || !exists {
		t.Fatalf("数据块应存在: exists=%v err=%v", exists, err)
	}
}

// TestAuditLog 验证审计日志写入与查询。
func TestAuditLog(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	entry := &model.AuditLog{
		RequestId: "req-1", Username: "admin", Action: "repository.create",
		Resource: "library/nginx", Result: model.AuditSuccess, ClientIp: "127.0.0.1",
	}
	if err := st.Audit.Create(ctx, entry); err != nil {
		t.Fatalf("写入审计失败: %v", err)
	}
	if entry.Id == 0 {
		t.Fatal("应回填自增主键")
	}

	logs, total, err := st.Audit.List(ctx, "admin", "", "", 1, 10)
	if err != nil || total != 1 {
		t.Fatalf("查询审计失败: total=%d err=%v", total, err)
	}
	if logs[0].Action != "repository.create" {
		t.Fatalf("审计动作错误: %s", logs[0].Action)
	}

	// 按动作过滤。
	_, filtered, _ := st.Audit.List(ctx, "", "repository.create", "", 1, 10)
	if filtered != 1 {
		t.Fatalf("按动作过滤结果错误: %d", filtered)
	}
	_, none, _ := st.Audit.List(ctx, "", "image.push", "", 1, 10)
	if none != 0 {
		t.Fatalf("不匹配的动作应为 0，实际 %d", none)
	}
}

// TestImportTaskLifecycle 验证导入任务状态流转。
func TestImportTaskLifecycle(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	task := &model.ImportTask{
		Id: "task-1", FileName: "nginx.tar", FilePath: "/tmp/nginx.tar",
		ArchiveType: "docker-archive", Status: model.TaskStatusPending, Operator: "admin",
		TargetRepository: "library/nginx", TargetTag: "v1", Overwrite: true,
	}
	if err := st.Task.Create(ctx, task); err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	loaded, err := st.Task.Get(ctx, "task-1")
	if err != nil || loaded == nil {
		t.Fatalf("查询任务失败: %v", err)
	}
	if loaded.Status != model.TaskStatusPending {
		t.Fatalf("初始状态错误: %s", loaded.Status)
	}
	// 目标仓库、标签与覆盖选项必须持久化，供异步任务重启后恢复。
	if loaded.TargetRepository != "library/nginx" || loaded.TargetTag != "v1" || !loaded.Overwrite {
		t.Fatalf("任务目标参数未持久化: %+v", loaded)
	}
	if loaded.StartedAt != nil {
		t.Fatalf("未开始任务不应有开始时间: %v", loaded.StartedAt)
	}

	if err := st.Task.MarkStarted(ctx, "task-1", 3); err != nil {
		t.Fatalf("标记开始失败: %v", err)
	}
	loaded, _ = st.Task.Get(ctx, "task-1")
	if loaded.Status != model.TaskStatusRunning || loaded.TotalImages != 3 {
		t.Fatalf("开始状态错误: %s total=%d", loaded.Status, loaded.TotalImages)
	}

	if err := st.Task.UpdateProgress(ctx, "task-1", model.TaskStatusRunning, 50, 1, "进行中"); err != nil {
		t.Fatalf("更新进度失败: %v", err)
	}

	if err := st.Task.MarkFinished(ctx, "task-1", model.TaskStatusSuccess, 100, 3, "完成"); err != nil {
		t.Fatalf("标记完成失败: %v", err)
	}
	loaded, _ = st.Task.Get(ctx, "task-1")
	if loaded.Status != model.TaskStatusSuccess || loaded.Progress != 100 {
		t.Fatalf("完成状态错误: %s progress=%d", loaded.Status, loaded.Progress)
	}
	if loaded.FinishedAt == nil || loaded.FinishedAt.IsZero() {
		t.Fatal("完成时间应被记录")
	}

	// 未完成任务查询应为空（已成功）。
	pending, err := st.Task.PendingTasks(ctx)
	if err != nil {
		t.Fatalf("查询未完成任务失败: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("已完成任务不应出现在待处理列表: %d", len(pending))
	}
}

// TestNamespaceOf 验证命名空间推导。
func TestNamespaceOf(t *testing.T) {
	cases := map[string]string{
		"nginx":         "library",
		"library/nginx": "library",
		"teamA/api":     "teamA",
		"":              "library",
	}
	for name, want := range cases {
		if got := namespaceOf(name); got != want {
			t.Fatalf("namespaceOf(%q) 期望 %s，实际 %s", name, want, got)
		}
	}
}
