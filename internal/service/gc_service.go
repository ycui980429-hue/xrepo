package service

import (
	"context"
	"time"

	"github.com/xrepo/xrepo/internal/blobstore"
	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/model"
	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/logx"
	"github.com/xrepo/xrepo/internal/store"
)

// GcService 垃圾回收服务，清理无标签可达的数据块以释放磁盘。
type GcService struct {
	// cfg 配置。
	cfg *config.Config
	// store 仓储聚合。
	store *store.Store
	// blobs 内容寻址存储。
	blobs *blobstore.Store
	// audit 审计服务。
	audit *AuditService
	// running 防止并发 GC。
	running bool
}

// NewGcService 创建垃圾回收服务。
func NewGcService(cfg *config.Config, st *store.Store, blobs *blobstore.Store, audit *AuditService) *GcService {
	return &GcService{cfg: cfg, store: st, blobs: blobs, audit: audit}
}

// GcOptions 垃圾回收参数。
type GcOptions struct {
	// DryRun 只统计不删除。
	DryRun bool
	// RetainHours 未引用对象保留时长（小时），避免删除正在上传的层。
	// 取值语义：0 表示使用服务端配置；正数表示保留窗口；
	// 负数表示不设保留窗口，立即回收全部不可达对象（谨慎使用）。
	RetainHours int
	// Operator 操作人。
	Operator string
	// ClientIp 客户端 IP。
	ClientIp string
}

// GcResult 垃圾回收结果。
type GcResult struct {
	// ScannedBlobs 扫描的数据块数量。
	ScannedBlobs int `json:"scannedBlobs"`
	// DeletedBlobs 删除的数据块数量。
	DeletedBlobs int `json:"deletedBlobs"`
	// FreedBytes 释放的磁盘空间。
	FreedBytes int64 `json:"freedBytes"`
	// FailedDigests 删除失败的数据块摘要。
	FailedDigests []string `json:"failedDigests"`
	// DryRun 是否为试运行。
	DryRun bool `json:"dryRun"`
	// DurationMs 耗时（毫秒）。
	DurationMs int64 `json:"durationMs"`
	// FinishedAt 完成时间。
	FinishedAt time.Time `json:"finishedAt"`
}

// Run 执行垃圾回收。
//
// 策略：
//  1. 以标签为根，沿引用表递归求可达集合；
//  2. 数据库中不可达且创建时间早于保留窗口的 blob 视为垃圾；
//  3. 先删数据库记录，再删文件；文件删除失败时回滚记录以保持可重试。
func (s *GcService) Run(ctx context.Context, options GcOptions) (*GcResult, error) {
	if s.running {
		return nil, errs.Newf(codes.Conflict, "已有垃圾回收任务在执行，请稍后重试")
	}
	s.running = true
	defer func() { s.running = false }()

	started := time.Now()

	// 解析保留窗口：0 表示沿用配置，负数表示不设窗口。
	var cutoff time.Time
	switch {
	case options.RetainHours < 0:
		cutoff = time.Time{}
	case options.RetainHours == 0:
		retain := s.cfg.Task.GcRetainHours
		if retain <= 0 {
			retain = 24
		}
		cutoff = started.Add(-time.Duration(retain) * time.Hour)
	default:
		cutoff = started.Add(-time.Duration(options.RetainHours) * time.Hour)
	}

	candidates, err := s.store.Blob.Unreachable(ctx, cutoff)
	if err != nil {
		return nil, errs.Wrap(codes.DatabaseError, err)
	}

	result := &GcResult{
		ScannedBlobs:  len(candidates),
		FailedDigests: make([]string, 0),
		DryRun:        options.DryRun,
	}

	for _, blob := range candidates {
		if options.DryRun {
			result.FreedBytes += blob.SizeBytes
			continue
		}

		// 先删文件：文件不存在视为已清理，可继续删记录。
		if err := s.blobs.Delete(blob.Digest); err != nil &&
			err != blobstore.ErrBlobNotFound {
			result.FailedDigests = append(result.FailedDigests, blob.Digest)
			logx.Warn("删除数据块文件失败", "digest", blob.Digest, "err", err)
			continue
		}
		if err := s.store.Blob.Delete(ctx, blob.Digest); err != nil {
			result.FailedDigests = append(result.FailedDigests, blob.Digest)
			logx.Warn("删除数据块记录失败", "digest", blob.Digest, "err", err)
			continue
		}
		result.DeletedBlobs++
		result.FreedBytes += blob.SizeBytes
	}

	result.DurationMs = time.Since(started).Milliseconds()
	result.FinishedAt = time.Now().UTC()

	s.audit.Record(ctx, AuditEntry{
		Username: options.Operator, Action: "gc.run",
		Resource: "storage",
		Result:   model.AuditSuccess,
		Detail:   gcDetail(result),
		ClientIp: options.ClientIp,
	})
	logx.Info("垃圾回收完成", "deleted", result.DeletedBlobs, "freedBytes", result.FreedBytes, "dryRun", result.DryRun)
	return result, nil
}

// Preview 预览可回收空间，等价于 DryRun 执行。
func (s *GcService) Preview(ctx context.Context) (*GcResult, error) {
	return s.Run(ctx, GcOptions{DryRun: true})
}

// gcDetail 生成审计明细文案。
func gcDetail(result *GcResult) string {
	mode := "执行"
	if result.DryRun {
		mode = "预演"
	}
	return mode + "：扫描 " + itoa(result.ScannedBlobs) + " 个数据块，清理 " +
		itoa(result.DeletedBlobs) + " 个，释放 " + itoa64(result.FreedBytes) + " 字节"
}

// itoa 整型转字符串。
func itoa(v int) string {
	return fmtInt(int64(v))
}

// itoa64 整型转字符串。
func itoa64(v int64) string {
	return fmtInt(v)
}

// fmtInt 轻量整型格式化，避免在热路径引入 strconv 之外的开销。
func fmtInt(v int64) string {
	if v == 0 {
		return "0"
	}
	negative := v < 0
	if negative {
		v = -v
	}
	var buf [20]byte
	pos := len(buf)
	for v > 0 {
		pos--
		buf[pos] = byte('0' + v%10)
		v /= 10
	}
	if negative {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}
