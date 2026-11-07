package service

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xrepo/xrepo/internal/blobstore"
	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/oci"
	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/logx"
	"github.com/xrepo/xrepo/internal/store"
)

// ImportService 镜像导入服务，支持同步导入与异步任务导入。
type ImportService struct {
	// cfg 配置。
	cfg *config.Config
	// store 仓储聚合。
	store *store.Store
	// blobs 内容寻址存储。
	blobs *blobstore.Store
	// images 镜像服务。
	images *ImageService
	// audit 审计服务。
	audit *AuditService
	// running 记录正在执行的任务，防止重复触发。
	running sync.Map
}

// NewImportService 创建导入服务。
func NewImportService(cfg *config.Config, st *store.Store, blobs *blobstore.Store,
	images *ImageService, audit *AuditService) *ImportService {
	return &ImportService{cfg: cfg, store: st, blobs: blobs, images: images, audit: audit}
}

// ImportOptions 导入参数。
type ImportOptions struct {
	// TargetNamespace 目标命名空间，为空时沿用归档内仓库名。
	TargetNamespace string
	// TargetTag 目标标签，非空时覆盖归档内标签，用于单镜像场景。
	TargetTag string
	// TargetRepository 目标仓库名，非空时覆盖归档内仓库名，用于单镜像场景。
	TargetRepository string
	// Overwrite 同名标签已存在时是否覆盖。
	Overwrite bool
	// Operator 操作人。
	Operator string
	// ClientIp 客户端 IP。
	ClientIp string
}

// ImportResult 导入结果。
type ImportResult struct {
	// TotalImages 归档内镜像总数。
	TotalImages int `json:"totalImages"`
	// ImportedCount 成功导入数量。
	ImportedCount int `json:"importedCount"`
	// SkippedCount 因已存在而跳过数量。
	SkippedCount int `json:"skippedCount"`
	// ImportedBlobs 实际新增的 blob 数量。
	ImportedBlobs int `json:"importedBlobs"`
	// TotalBytes 导入的数据总量。
	TotalBytes int64 `json:"totalBytes"`
	// Items 逐镜像结果。
	Items []ImportItemResult `json:"items"`
}

// ImportItemResult 单镜像导入结果。
type ImportItemResult struct {
	// Repository 仓库全名。
	Repository string `json:"repository"`
	// Tag 标签。
	Tag string `json:"tag"`
	// Digest 顶层摘要。
	Digest string `json:"digest"`
	// Platform 平台。
	Platform string `json:"platform"`
	// Skipped 是否跳过。
	Skipped bool `json:"skipped"`
	// Message 补充说明。
	Message string `json:"message"`
}

// ImportFromReader 从归档流同步导入，供 API 上传与 CLI 直接调用。
func (s *ImportService) ImportFromReader(ctx context.Context, reader io.Reader, options ImportOptions) (*ImportResult, error) {
	workDir, err := os.MkdirTemp(s.blobs.TempDir(), "import-*")
	if err != nil {
		return nil, errs.Wrapf(codes.StorageError, err, "创建导入工作目录失败")
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	archive, err := oci.ExtractArchive(reader, workDir)
	if err != nil {
		return nil, errs.Wrapf(codes.ArchiveInvalid, err, "解析镜像归档失败")
	}
	return s.importArchive(ctx, archive, options)
}

// ImportFromFile 从本地归档文件导入，CLI 与异步任务使用。
func (s *ImportService) ImportFromFile(ctx context.Context, filePath string, options ImportOptions) (*ImportResult, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, errs.Wrapf(codes.StorageError, err, "打开归档文件失败")
	}
	defer func() { _ = file.Close() }()

	return s.ImportFromReader(ctx, file, options)
}

// importArchive 执行实际导入：先落 blob，再写 manifest，最后建标签。
func (s *ImportService) importArchive(ctx context.Context, archive *oci.Archive, options ImportOptions) (*ImportResult, error) {
	result := &ImportResult{
		TotalImages: len(archive.Images),
		Items:       make([]ImportItemResult, 0, len(archive.Images)),
	}

	// 第一步：把所有 blob 纳入内容寻址存储（天然去重）。
	blobPaths := archive.BlobPaths()
	if len(blobPaths) == 0 {
		return nil, errs.Newf(codes.ArchiveInvalid, "归档内无可用数据块")
	}

	importedBlobs := 0
	for digest, path := range blobPaths {
		exists, err := s.blobs.Exists(digest)
		if err != nil {
			return nil, errs.Wrapf(codes.StorageError, err, "检查数据块失败")
		}
		if exists {
			continue
		}
		if _, size, err := s.blobs.PutFile(path, digest); err != nil {
			return nil, errs.Wrapf(codes.StorageError, err, "写入数据块 %s 失败", digest)
		} else {
			result.TotalBytes += size
			importedBlobs++
		}
	}
	result.ImportedBlobs = importedBlobs

	// 第二步：登记 blob 元数据与引用关系，并逐个镜像建标签。
	for _, image := range archive.Images {
		targetRepo := image.Repository
		if options.TargetRepository != "" {
			targetRepo = options.TargetRepository
		}
		if options.TargetNamespace != "" {
			targetRepo = rewriteNamespace(targetRepo, options.TargetNamespace)
		}
		targetTag := image.Tag
		if options.TargetTag != "" {
			targetTag = options.TargetTag
		}

		item := ImportItemResult{
			Repository: targetRepo,
			Tag:        targetTag,
			Digest:     image.RootDigest,
			Platform:   image.Platform.String(),
		}

		normalized, err := normalizeRepositoryName(targetRepo)
		if err != nil {
			item.Message = "仓库名不合法"
			result.Items = append(result.Items, item)
			continue
		}
		item.Repository = normalized

		repo, err := s.images.repos.Ensure(ctx, normalized, options.Operator)
		if err != nil {
			return nil, err
		}

		existing, err := s.store.Repository.GetTag(ctx, normalized, targetTag)
		if err != nil {
			return nil, errs.Wrap(codes.DatabaseError, err)
		}
		if existing != nil && existing.Digest == image.RootDigest {
			item.Skipped = true
			item.Message = "标签已存在且摘要一致，跳过"
			result.SkippedCount++
			result.Items = append(result.Items, item)
			continue
		}
		if existing != nil && !options.Overwrite {
			item.Skipped = true
			item.Message = "标签已存在，未开启覆盖"
			result.SkippedCount++
			result.Items = append(result.Items, item)
			continue
		}

		// 登记新 blob 元数据。
		if err := s.registerArchiveBlobs(ctx, archive, image); err != nil {
			return nil, err
		}

		// 写标签。
		tag := &model.Tag{
			Id:             newEntityId(),
			RepositoryId:   repo.Id,
			RepositoryName: repo.Name,
			Name:           targetTag,
			Digest:         image.RootDigest,
			MediaType:      image.RootMediaType,
			SizeBytes:      image.SizeBytes,
			Platform:       image.Platform.String(),
			Architecture:   platformArch(image.Platform),
			Os:             platformOs(image.Platform),
			PushedBy:       options.Operator,
		}
		if err := s.store.Repository.UpsertTag(ctx, tag); err != nil {
			return nil, errs.Wrap(codes.DatabaseError, err)
		}

		item.Message = "导入成功"
		result.ImportedCount++
		result.Items = append(result.Items, item)
	}

	// 第三步：统一刷新受影响仓库的统计。
	affected := make(map[string]bool)
	for _, item := range result.Items {
		if item.Skipped {
			continue
		}
		affected[item.Repository] = true
	}
	for name := range affected {
		if repo, err := s.images.repos.GetOrNil(ctx, name); err == nil && repo != nil {
			_ = s.store.Repository.RefreshStats(ctx, repo.Id)
		}
	}

	if result.ImportedCount == 0 && result.SkippedCount == 0 {
		return result, errs.Newf(codes.ArchiveInvalid, "归档内无可用镜像")
	}

	// 写审计：导入属于高风险操作（写入镜像内容），必须留痕。
	// 记录逐项摘要，便于事后追溯「谁在何时导入了哪个镜像」。
	s.recordImportAudit(ctx, result, options)
	return result, nil
}

// recordImportAudit 记录导入审计。
func (s *ImportService) recordImportAudit(ctx context.Context, result *ImportResult, options ImportOptions) {
	if s.audit == nil {
		return
	}

	detail := fmt.Sprintf("导入 %d 个镜像，跳过 %d 个，新增数据块 %d 个，共 %s",
		result.ImportedCount, result.SkippedCount, result.ImportedBlobs, humanSize(result.TotalBytes))

	// 每个成功导入的镜像单独记一条，方便按镜像检索审计。
	recorded := 0
	for _, item := range result.Items {
		if item.Skipped {
			continue
		}
		s.audit.Record(ctx, AuditEntry{
			Username: options.Operator,
			Action:   "image.push",
			Resource: item.Repository + ":" + item.Tag,
			Result:   model.AuditSuccess,
			Detail:   detail,
			ClientIp: options.ClientIp,
		})
		recorded++
	}

	// 全部跳过时也记一条，说明「导入了但内容已存在」，避免审计出现空白。
	if recorded == 0 {
		s.audit.Record(ctx, AuditEntry{
			Username: options.Operator,
			Action:   "image.push",
			Resource: "archive",
			Result:   model.AuditSuccess,
			Detail:   "全部镜像已存在，跳过导入。 " + detail,
			ClientIp: options.ClientIp,
		})
	}
}

// humanSize 把字节数格式化为易读文本。
func humanSize(size int64) string {
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	value := float64(size)
	for _, name := range units {
		value /= unit
		if value < unit {
			return fmt.Sprintf("%.2f %s", value, name)
		}
	}
	return fmt.Sprintf("%.2f PB", value/unit)
}

// registerArchiveBlobs 登记归档镜像涉及的全部 blob 元数据与引用边。
func (s *ImportService) registerArchiveBlobs(ctx context.Context, archive *oci.Archive, image *oci.ArchiveImage) error {
	blobPaths := archive.BlobPaths()

	// 顶层对象（manifest 或 index）。
	if err := s.store.Blob.Create(ctx, &model.Blob{
		Digest:    image.RootDigest,
		MediaType: image.RootMediaType,
		SizeBytes: int64(len(image.RootRaw)),
		Kind:      oci.KindOf(image.RootMediaType),
	}); err != nil {
		return errs.Wrap(codes.DatabaseError, err)
	}

	var refs []store.BlobRef
	for _, manifest := range image.Manifests {
		if err := s.store.Blob.Create(ctx, &model.Blob{
			Digest:    manifest.Digest,
			MediaType: manifest.MediaType,
			SizeBytes: int64(len(manifest.Raw)),
			Kind:      oci.KindOf(manifest.MediaType),
		}); err != nil {
			return errs.Wrap(codes.DatabaseError, err)
		}
		if err := s.store.Blob.Create(ctx, &model.Blob{
			Digest:    manifest.ConfigDigest,
			MediaType: oci.MediaTypeOCIConfig,
			SizeBytes: int64(len(manifest.ConfigRaw)),
			Kind:      model.BlobKindConfig,
		}); err != nil {
			return errs.Wrap(codes.DatabaseError, err)
		}

		refs = append(refs, store.BlobRef{
			OwnerDigest: manifest.Digest,
			RefDigest:   manifest.ConfigDigest,
			MediaType:   oci.MediaTypeOCIConfig,
			SizeBytes:   int64(len(manifest.ConfigRaw)),
		})
		for _, layer := range manifest.Layers {
			size := sizeOfPath(blobPaths[layer.Digest], layer.Size)
			if err := s.store.Blob.Create(ctx, &model.Blob{
				Digest:    layer.Digest,
				MediaType: layer.MediaType,
				SizeBytes: size,
				Kind:      model.BlobKindLayer,
			}); err != nil {
				return errs.Wrap(codes.DatabaseError, err)
			}
			refs = append(refs, store.BlobRef{
				OwnerDigest: manifest.Digest,
				RefDigest:   layer.Digest,
				MediaType:   layer.MediaType,
				SizeBytes:   size,
			})
		}
	}

	// 多架构场景：顶层 index 指向子 manifest。
	if oci.IsIndexMediaType(image.RootMediaType) {
		for _, manifest := range image.Manifests {
			refs = append(refs, store.BlobRef{
				OwnerDigest: image.RootDigest,
				RefDigest:   manifest.Digest,
				MediaType:   manifest.MediaType,
				SizeBytes:   int64(len(manifest.Raw)),
			})
		}
	}

	return s.store.Blob.AddRefs(ctx, refs)
}

// CreateTask 创建异步导入任务，返回任务号。调用方随后触发 RunTask。
func (s *ImportService) CreateTask(ctx context.Context, fileName, filePath string,
	archiveType string, options ImportOptions) (*model.ImportTask, error) {

	task := &model.ImportTask{
		Id:               newEntityId(),
		FileName:         fileName,
		FilePath:         filePath,
		ArchiveType:      archiveType,
		TargetNamespace:  options.TargetNamespace,
		TargetRepository: options.TargetRepository,
		TargetTag:        options.TargetTag,
		Overwrite:        options.Overwrite,
		Status:           model.TaskStatusPending,
		Operator:         options.Operator,
	}
	if err := s.store.Task.Create(ctx, task); err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	return task, nil
}

// RunTask 执行指定任务，方法本身异步返回，进度写入数据库。
func (s *ImportService) RunTask(taskId string, options ImportOptions) {
	if _, loaded := s.running.LoadOrStore(taskId, true); loaded {
		return
	}

	go func() {
		defer s.running.Delete(taskId)
		// 任务上下文与请求解耦，避免客户端断开导致导入中断。
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
		defer cancel()

		task, err := s.store.Task.Get(ctx, taskId)
		if err != nil || task == nil {
			logx.Error("导入任务不存在", err, "taskId", taskId)
			return
		}

		file, err := os.Open(task.FilePath)
		if err != nil {
			_ = s.store.Task.MarkFinished(ctx, taskId, model.TaskStatusFailure, 0, 0,
				"打开归档文件失败: "+err.Error())
			return
		}
		defer func() { _ = file.Close() }()

		_ = s.store.Task.UpdateProgress(ctx, taskId, model.TaskStatusRunning, 5, 0, "正在解析归档")
		_ = s.store.Task.MarkStarted(ctx, taskId, 0)

		// 以任务记录为准重建选项，避免重启后调用方未传参导致目标信息丢失。
		taskOptions := ImportOptions{
			TargetNamespace:  task.TargetNamespace,
			TargetRepository: task.TargetRepository,
			TargetTag:        task.TargetTag,
			Overwrite:        task.Overwrite,
			Operator:         task.Operator,
			ClientIp:         options.ClientIp,
		}

		result, err := s.ImportFromReader(ctx, file, taskOptions)
		if err != nil {
			_ = s.store.Task.MarkFinished(ctx, taskId, model.TaskStatusFailure, 0, 0, err.Error())
			logx.Error("镜像导入失败", err, "taskId", taskId)
			return
		}

		// 解析完成后回填 totalImages：任务创建时归档尚未解析，总数未知。
		_ = s.store.Task.MarkStarted(ctx, taskId, result.TotalImages)

		message := fmt.Sprintf("导入完成：成功 %d，跳过 %d，新增数据块 %d 个",
			result.ImportedCount, result.SkippedCount, result.ImportedBlobs)
		_ = s.store.Task.MarkFinished(ctx, taskId, model.TaskStatusSuccess, 100, result.ImportedCount, message)
		logx.Info("镜像导入完成", "taskId", taskId, "imported", result.ImportedCount, "skipped", result.SkippedCount)
	}()
}

// GetTask 查询任务。
func (s *ImportService) GetTask(ctx context.Context, taskId string) (*model.ImportTask, error) {
	task, err := s.store.Task.Get(ctx, taskId)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}
	if task == nil {
		return nil, errs.Newf(codes.NotFound, "导入任务 %s 不存在", taskId)
	}
	return task, nil
}

// ListTasks 分页查询任务。
func (s *ImportService) ListTasks(ctx context.Context, status string, page, pageSize int) ([]*model.ImportTask, int64, error) {
	page, pageSize = normalizePaging(page, pageSize)
	return s.store.Task.List(ctx, status, page, pageSize)
}

// SaveUpload 把上传内容保存到归档目录，返回保存路径，供异步任务使用。
func (s *ImportService) SaveUpload(reader io.Reader, fileName string) (string, error) {
	safeName := sanitizeFileName(fileName)
	targetDir := filepath.Join(s.blobs.ArchiveDir(), "upload")
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		return "", errs.Wrapf(codes.StorageError, err, "创建归档目录失败")
	}

	targetPath := filepath.Join(targetDir, fmt.Sprintf("%d-%s", time.Now().UnixNano(), safeName))
	file, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return "", errs.Wrapf(codes.StorageError, err, "创建归档文件失败")
	}
	defer func() { _ = file.Close() }()

	limited := io.LimitReader(reader, s.cfg.MaxUploadBytes()+1)
	written, err := io.Copy(file, limited)
	if err != nil {
		_ = os.Remove(targetPath)
		return "", errs.Wrapf(codes.StorageError, err, "保存归档文件失败")
	}
	if written > s.cfg.MaxUploadBytes() {
		_ = os.Remove(targetPath)
		return "", errs.Newf(codes.ParamInvalid, "归档文件超过 %d MB 上限", s.cfg.Server.MaxUploadSizeMb)
	}
	return targetPath, nil
}

// rewriteNamespace 替换仓库名的命名空间部分。
func rewriteNamespace(repository, namespace string) string {
	namespace = strings.Trim(strings.TrimSpace(namespace), "/")
	if namespace == "" {
		return repository
	}
	parts := strings.SplitN(repository, "/", 2)
	if len(parts) < 2 {
		return namespace + "/" + parts[0]
	}
	return namespace + "/" + parts[1]
}

// sanitizeFileName 过滤文件名中的路径分隔符与控制字符。
func sanitizeFileName(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "" || name == "." || name == ".." {
		return "archive.tar"
	}
	var builder strings.Builder
	for _, ch := range name {
		if ch < 32 || ch == '/' || ch == '\\' {
			continue
		}
		builder.WriteRune(ch)
	}
	out := builder.String()
	if out == "" {
		return "archive.tar"
	}
	return out
}

// sizeOfPath 返回文件体积，文件不可读时回退到描述符声明的体积。
func sizeOfPath(path string, fallback int64) int64 {
	if path == "" {
		return fallback
	}
	info, err := os.Stat(path)
	if err != nil {
		return fallback
	}
	return info.Size()
}
