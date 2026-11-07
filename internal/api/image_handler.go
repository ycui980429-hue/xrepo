package api

import (
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/ctxkit"
	"github.com/xrepo/xrepo/internal/pkg/errs"
	"github.com/xrepo/xrepo/internal/pkg/resp"
	"github.com/xrepo/xrepo/internal/service"
)

// imageEntry 跨仓库的镜像条目，对标 docker images 的输出粒度。
type imageEntry struct {
	// Repository 仓库名。
	Repository string `json:"repository"`
	// Tag 标签名。
	Tag string `json:"tag"`
	// Digest 镜像摘要。
	Digest string `json:"digest"`
	// Platform 平台。
	Platform string `json:"platform"`
	// SizeBytes 镜像大小。
	SizeBytes int64 `json:"sizeBytes"`
	// Architecture 架构。
	Architecture string `json:"architecture"`
	// Os 操作系统。
	Os string `json:"os"`
	// PushedBy 推送人。
	PushedBy string `json:"pushedBy"`
	// CreatedAt 推送时间。
	CreatedAt string `json:"createdAt"`
}

// ListAllImages 跨仓库列出全部镜像（对标 docker images）。
//
// 实现：遍历全部仓库的标签，聚合为扁平的镜像列表。
// 支持按仓库名关键词过滤。
func (h *Handler) ListAllImages(c *gin.Context) {
	page, pageSize := parsePaging(c)
	keyword := c.Query("keyword")

	repos, total, err := h.services.Repository.List(c.Request.Context(), keyword, "", 1, 500)
	if err != nil {
		respondError(c, err)
		return
	}

	images := make([]imageEntry, 0, len(repos))
	for _, repo := range repos {
		tags, _, err := h.services.Repository.ListTags(c.Request.Context(), repo.Name, 1, 100)
		if err != nil {
			continue
		}
		for _, tag := range tags {
			images = append(images, imageEntry{
				Repository:   repo.Name,
				Tag:          tag.Name,
				Digest:       tag.Digest,
				Platform:     tag.Platform,
				SizeBytes:    tag.SizeBytes,
				Architecture: tag.Architecture,
				Os:           tag.Os,
				PushedBy:     tag.PushedBy,
				CreatedAt:    tag.CreatedAt.UTC().Format(timeFormat),
			})
		}
	}

	_ = total
	resp.OkPage(c, images, int64(len(images)), page, pageSize)
}

// SearchImages 在仓库内搜索镜像（对标 docker search）。
func (h *Handler) SearchImages(c *gin.Context) {
	keyword := strings.TrimSpace(c.Query("q"))
	if keyword == "" {
		respondError(c, errs.Newf(codes.ParamInvalid, "缺少搜索关键词 q"))
		return
	}

	repos, _, err := h.services.Repository.List(c.Request.Context(), keyword, "", 1, 100)
	if err != nil {
		respondError(c, err)
		return
	}

	type searchResult struct {
		// Name 仓库名。
		Name string `json:"name"`
		// Description 描述。
		Description string `json:"description"`
		// Visibility 可见性。
		Visibility string `json:"visibility"`
		// TagsCount 标签数。
		TagsCount int `json:"tagsCount"`
		// PullCount 拉取次数。
		PullCount int64 `json:"pullCount"`
	}
	results := make([]searchResult, 0, len(repos))
	for _, repo := range repos {
		results = append(results, searchResult{
			Name:        repo.Name,
			Description: repo.Description,
			Visibility:  repo.Visibility,
			TagsCount:   repo.TagsCount,
			PullCount:   repo.PullCount,
		})
	}
	resp.Ok(c, results)
}

// CreateTag 为已有镜像添加新标签（对标 docker tag）。
func (h *Handler) CreateTag(c *gin.Context) {
	var req struct {
		// Repository 源仓库名。
		Repository string `json:"repository"`
		// Tag 源标签。
		Tag string `json:"tag"`
		// NewRepository 目标仓库名（为空时沿用源仓库）。
		NewRepository string `json:"newRepository"`
		// NewTag 目标标签。
		NewTag string `json:"newTag"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errs.Newf(codes.ParamInvalid, "请求参数不合法：%v", err))
		return
	}

	if req.Repository == "" || req.Tag == "" || req.NewTag == "" {
		respondError(c, errs.Newf(codes.ParamInvalid, "repository、tag 与 newTag 均不能为空"))
		return
	}

	newRepo := req.NewRepository
	if newRepo == "" {
		newRepo = req.Repository
	}

	// 读取源 manifest。
	content, mediaType, err := h.services.Image.GetManifest(
		c.Request.Context(), req.Repository, req.Tag)
	if err != nil {
		respondError(c, err)
		return
	}
	_ = mediaType

	// 在目标仓库中写入相同的 manifest（即打标签）。
	result, err := h.services.Image.PutManifest(c.Request.Context(), service.PutManifestRequest{
		Repository: newRepo,
		Reference:  req.NewTag,
		MediaType:  mediaType,
		Content:    content,
		Operator:   ctxkit.Username(c),
		ClientIp:   clientIp(c),
	})
	if err != nil {
		respondError(c, err)
		return
	}
	resp.Ok(c, gin.H{
		"repository": newRepo,
		"tag":        req.NewTag,
		"digest":     result.Digest,
	})
}

// timeFormat 时间展示格式。
const timeFormat = "2006-01-02T15:04:05Z"

// 确保使用。
