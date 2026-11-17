package service

// image_layers.go 镜像层清单查询（对标 docker image history）。
//
// 输出每层摘要、体积与媒体类型：docker history 展示的是 Dockerfile
// 指令级历史（需要本地构建缓存），离线仓库只能给出层清单——对信创
// 场景的排障（确认某层是否真的存在、体积是否异常）更实用。

import (
	"context"
	"encoding/json"

	"github.com/xrepo/xrepo/internal/oci"
	"github.com/xrepo/xrepo/internal/pkg/codes"
	"github.com/xrepo/xrepo/internal/pkg/errs"
)

// ImageLayerInfo 单层信息。
type ImageLayerInfo struct {
	// Index 层序号（自底向上从 1 开始）。
	Index int `json:"index"`
	// Digest 层摘要。
	Digest string `json:"digest"`
	// SizeBytes 层体积（存储中的实际字节数）。
	SizeBytes int64 `json:"sizeBytes"`
	// MediaType 媒体类型。
	MediaType string `json:"mediaType"`
}

// DescribeLayers 返回镜像的全部层信息，自底向上排列。
//
// 多架构索引（manifest list）取第一个平台的具体 manifest 展开。
func (s *ImageService) DescribeLayers(ctx context.Context, repository, reference string) ([]ImageLayerInfo, error) {
	content, mediaType, err := s.GetManifest(ctx, repository, reference)
	if err != nil {
		return nil, err
	}

	// 索引：下钻到具体平台 manifest。
	if oci.IsIndexMediaType(mediaType) {
		indexObj, parseErr := oci.ParseIndex(content)
		if parseErr != nil {
			return nil, errs.Wrapf(codes.ManifestInvalid, parseErr, "解析镜像索引失败")
		}
		if len(indexObj.Manifests) == 0 {
			return nil, errs.Newf(codes.NotFound, "镜像索引中没有可用平台")
		}
		child := indexObj.Manifests[0]
		content, mediaType, err = s.GetManifest(ctx, repository, child.Digest)
		if err != nil {
			return nil, err
		}
	}
	if oci.IsIndexMediaType(mediaType) {
		return nil, errs.Newf(codes.UnsupportedFormat, "嵌套索引暂不支持展开")
	}

	manifestObj, parseErr := oci.ParseManifest(content)
	if parseErr != nil {
		return nil, errs.Wrapf(codes.ManifestInvalid, parseErr, "解析镜像清单失败")
	}

	layers := make([]ImageLayerInfo, 0, len(manifestObj.Layers))
	for i, layer := range manifestObj.Layers {
		size := layer.Size
		// 描述符 Size 可能与存储实际字节数不一致（历史数据/构建产物），
		// 以存储为准，取不到时回退描述符值。
		if actual, sizeErr := s.BlobSize(layer.Digest); sizeErr == nil {
			size = actual
		}
		layers = append(layers, ImageLayerInfo{
			Index:     i + 1,
			Digest:    layer.Digest,
			SizeBytes: size,
			MediaType: layer.MediaType,
		})
	}
	return layers, nil
}

// 保证 json 在无其他引用时仍可用（部分构建标签下未使用）。
var _ = json.Marshal
