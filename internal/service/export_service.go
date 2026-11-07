package service

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/xrepo/xrepo/internal/blobstore"
	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/oci"
	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/store"
)

// ExportService 镜像导出服务。
type ExportService struct {
	// cfg 配置。
	cfg *config.Config
	// store 仓储聚合。
	store *store.Store
	// blobs 内容寻址存储。
	blobs *blobstore.Store
	// audit 审计服务。
	audit *AuditService
}

// NewExportService 创建导出服务。
func NewExportService(cfg *config.Config, st *store.Store, blobs *blobstore.Store,
	audit *AuditService) *ExportService {
	return &ExportService{cfg: cfg, store: st, blobs: blobs, audit: audit}
}

// ExportRequest 导出请求参数。
type ExportRequest struct {
	// Repository 仓库全名。
	Repository string
	// Reference 标签或摘要。
	Reference string
	// Format 导出格式：oci-layout / docker-archive / xrepo-archive。
	Format oci.ExportFormat
	// Images 多镜像导出时的镜像引用列表，为空表示单镜像。
	Images []ImageRefSpec
	// Operator 操作人，用于审计。
	Operator string
	// ClientIp 客户端 IP，用于审计。
	ClientIp string
}

// ImageRefSpec 导出镜像引用。
type ImageRefSpec struct {
	// Repository 仓库全名。
	Repository string `json:"repository"`
	// Tag 标签。
	Tag string `json:"tag"`
}

// ExportToWriter 把镜像导出到 writer，用于 HTTP 下载与管道输出。
func (s *ExportService) ExportToWriter(ctx context.Context, writer io.Writer,
	images *ImageService, req ExportRequest) error {

	source, repository, tag, err := s.buildSource(ctx, images, req)
	if err != nil {
		return err
	}

	options := oci.ExportOptions{
		Format:     req.Format,
		Repository: repository,
		Tag:        tag,
	}
	if options.Format == "" {
		options.Format = oci.ExportOCILayout
	}
	if err := oci.Export(writer, source, options); err != nil {
		return errs.Wrapf(codes.StorageError, err, "导出镜像失败")
	}
	return nil
}

// ExportToFile 导出到本地文件，返回归档路径与体积。
func (s *ExportService) ExportToFile(ctx context.Context, images *ImageService,
	req ExportRequest, outputPath string) (string, int64, error) {

	source, repository, tag, err := s.buildSource(ctx, images, req)
	if err != nil {
		return "", 0, err
	}

	format := req.Format
	if format == "" {
		format = oci.ExportOCILayout
	}

	if outputPath == "" {
		outputPath = filepath.Join(s.exportDir(), defaultArchiveName(repository, tag, format))
	}
	if err := os.MkdirAll(filepath.Dir(outputPath), 0o750); err != nil {
		return "", 0, errs.Wrapf(codes.StorageError, err, "创建导出目录失败")
	}

	file, err := os.OpenFile(outputPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return "", 0, errs.Wrapf(codes.StorageError, err, "创建导出文件失败")
	}
	defer func() { _ = file.Close() }()

	if err := oci.Export(file, source, oci.ExportOptions{
		Format:     format,
		Repository: repository,
		Tag:        tag,
	}); err != nil {
		_ = os.Remove(outputPath)
		return "", 0, errs.Wrapf(codes.StorageError, err, "导出镜像失败")
	}

	info, err := file.Stat()
	if err != nil {
		return outputPath, 0, nil
	}

	// 导出会把镜像内容写到磁盘，属于需要留痕的操作。
	if s.audit != nil {
		s.audit.Record(ctx, AuditEntry{
			Username: req.Operator,
			Action:   "image.export",
			Resource: repository + ":" + tag,
			Result:   model.AuditSuccess,
			Detail:   fmt.Sprintf("格式 %s，体积 %s", format, humanSize(info.Size())),
			ClientIp: req.ClientIp,
		})
	}
	return outputPath, info.Size(), nil
}

// PrecheckExport 导出前预检。
//
// 必要性：流式导出一旦开始写响应头就无法回退状态码，
// 必须在写头前确认镜像存在且格式受支持，否则客户端会拿到 200 + 空文件。
func (s *ExportService) PrecheckExport(ctx context.Context, images *ImageService, req ExportRequest) error {
	source, repository, tag, err := s.buildSource(ctx, images, req)
	if err != nil {
		return err
	}

	format := req.Format
	if format == "" {
		format = oci.ExportOCILayout
	}
	switch format {
	case oci.ExportOCILayout, oci.ExportXrepoArchive, oci.ExportDockerArchive:
	default:
		return errs.Newf(codes.UnsupportedFormat, "不支持的导出格式: %s", format)
	}

	// docker-archive 不支持多架构索引，预检时提前拦截。
	if format == oci.ExportDockerArchive {
		_, mediaType, err := source.RootManifest()
		if err != nil {
			return errs.Wrap(codes.StorageError, err)
		}
		if oci.IsIndexMediaType(mediaType) {
			return errs.Newf(codes.UnsupportedFormat,
				"镜像 %s:%s 是多架构索引，docker-archive 格式不支持，请改用 --format oci-layout",
				repository, tag)
		}
	}
	return nil
}

// buildSource 校验引用并构造导出数据源。
func (s *ExportService) buildSource(ctx context.Context, images *ImageService,
	req ExportRequest) (*oci.FileExportSource, string, string, error) {

	repository := req.Repository
	reference := req.Reference
	if len(req.Images) > 0 {
		repository = req.Images[0].Repository
		reference = req.Images[0].Tag
	}
	if repository == "" {
		return nil, "", "", errs.Newf(codes.ParamInvalid, "仓库名不能为空")
	}
	if reference == "" {
		reference = "latest"
	}

	if len(req.Images) > 1 {
		return nil, "", "", errs.Newf(codes.ParamInvalid, "当前版本一次仅支持导出一个镜像，多镜像请分别导出后打包")
	}

	source, err := images.OpenBlobAsSource(ctx, repository, reference)
	if err != nil {
		return nil, "", "", err
	}

	normalized, err := normalizeRepositoryName(repository)
	if err != nil {
		return nil, "", "", err
	}
	return source, normalized, reference, nil
}

// exportDir 返回服务端导出目录。
//
// 布局说明：archive/ 下按用途分子目录，
// upload/ 存放异步导入的原始上传文件，export/ 存放导出产物，
// 两者分离便于运维按目录做清理与备份策略。
func (s *ExportService) exportDir() string {
	return filepath.Join(s.blobs.ArchiveDir(), "export")
}

// defaultArchiveName 生成默认归档文件名。
func defaultArchiveName(repository, tag string, format oci.ExportFormat) string {
	name := fmt.Sprintf("%s-%s-%s.tar",
		replaceSlash(repository), tag, string(format))
	return name
}

// replaceSlash 将仓库名中的斜杠替换为下划线，用于生成文件名。
func replaceSlash(repository string) string {
	out := make([]rune, 0, len(repository))
	for _, ch := range repository {
		if ch == '/' {
			out = append(out, '_')
			continue
		}
		out = append(out, ch)
	}
	return string(out)
}

// ArchiveInfo 归档目录中的历史导出文件信息。
type ArchiveInfo struct {
	// FileName 文件名。
	FileName string `json:"fileName"`
	// SizeBytes 体积。
	SizeBytes int64 `json:"sizeBytes"`
	// ModifiedAt 修改时间。
	ModifiedAt time.Time `json:"modifiedAt"`
}

// ListArchives 列出归档目录中的导出文件，用于离线分发管理。
func (s *ExportService) ListArchives() ([]*ArchiveInfo, error) {
	dir := s.exportDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []*ArchiveInfo{}, nil
		}
		return nil, errs.Wrapf(codes.StorageError, err, "读取归档目录失败")
	}

	items := make([]*ArchiveInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		items = append(items, &ArchiveInfo{
			FileName:   entry.Name(),
			SizeBytes:  info.Size(),
			ModifiedAt: info.ModTime().UTC(),
		})
	}
	return items, nil
}
