// Package codes 定义全局业务返回码。
//
// 约定：
//   - 0 表示成功；
//   - 1xxxx 客户端错误（参数、鉴权、权限、资源不存在等）；
//   - 2xxxx 服务端错误（内部异常、存储异常等）；
//   - 3xxxx 镜像领域错误（摘要校验、格式不支持等）。
//
// 返回码与 HTTP 状态码解耦：同一返回码在不同接口可能对应不同 HTTP 状态，
// 由 httpStatusMap 统一维护，便于前端按 code 做分支处理。
package codes

// Code 业务返回码类型，使用 int 便于 JSON 序列化与日志检索。
type Code int

const (
	// Success 成功。
	Success Code = 0

	// ParamInvalid 请求参数校验失败。
	ParamInvalid Code = 10001
	// Unauthorized 未登录或凭证无效。
	Unauthorized Code = 10002
	// Forbidden 已登录但无操作权限。
	Forbidden Code = 10003
	// NotFound 资源不存在。
	NotFound Code = 10004
	// Conflict 资源冲突（重名、已存在等）。
	Conflict Code = 10005
	// TooManyRequests 触发限流。
	TooManyRequests Code = 10006
	// UnsupportedMediaType 不支持的媒体类型。
	UnsupportedMediaType Code = 10007

	// InternalError 服务内部错误。
	InternalError Code = 20001
	// StorageError 存储读写异常。
	StorageError Code = 20002
	// DatabaseError 数据库异常。
	DatabaseError Code = 20003

	// DigestMismatch 内容摘要校验失败。
	DigestMismatch Code = 30001
	// ManifestInvalid 镜像清单格式非法。
	ManifestInvalid Code = 30002
	// ArchiveInvalid 导入压缩包（docker save / OCI layout）非法。
	ArchiveInvalid Code = 30003
	// UnsupportedFormat 不支持的镜像格式。
	UnsupportedFormat Code = 30004
	// BlobMissing 引用的数据块不存在。
	BlobMissing Code = 30005
	// UpstreamUnavailable 外部镜像仓库不可达或鉴权失败（远程拉取场景）。
	UpstreamUnavailable Code = 30006
)

// messageMap 维护返回码对应的默认中文提示，避免各层重复书写。
var messageMap = map[Code]string{
	Success:              "操作成功",
	ParamInvalid:         "请求参数不合法",
	Unauthorized:         "未登录或登录已失效",
	Forbidden:            "无权限执行该操作",
	NotFound:             "资源不存在",
	Conflict:             "资源已存在或状态冲突",
	TooManyRequests:      "请求过于频繁，请稍后重试",
	UnsupportedMediaType: "不支持的媒体类型",
	InternalError:        "服务内部错误",
	StorageError:         "存储读写失败",
	DatabaseError:        "数据库操作失败",
	DigestMismatch:       "内容摘要校验失败",
	ManifestInvalid:      "镜像清单格式不合法",
	ArchiveInvalid:       "镜像包格式不合法",
	UnsupportedFormat:    "不支持的镜像格式",
	BlobMissing:          "引用的镜像数据块缺失",
	UpstreamUnavailable:  "外部镜像仓库不可达或凭证被拒绝",
}

// Message 返回业务码的默认提示文案。
func (c Code) Message() string {
	if msg, ok := messageMap[c]; ok {
		return msg
	}
	return "未知错误"
}

// httpStatusMap 维护业务码到 HTTP 状态码的默认映射。
var httpStatusMap = map[Code]int{
	Success:              200,
	ParamInvalid:         400,
	Unauthorized:         401,
	Forbidden:            403,
	NotFound:             404,
	Conflict:             409,
	TooManyRequests:      429,
	UnsupportedMediaType: 415,
	InternalError:        500,
	StorageError:         500,
	DatabaseError:        500,
	DigestMismatch:       400,
	ManifestInvalid:      400,
	ArchiveInvalid:       400,
	UnsupportedFormat:    415,
	BlobMissing:          404,
	UpstreamUnavailable:  502,
}

// HTTPStatus 返回业务码对应的默认 HTTP 状态码，未登记时回退 500。
func (c Code) HTTPStatus() int {
	if status, ok := httpStatusMap[c]; ok {
		return status
	}
	return 500
}

// IsSuccess 判断是否为成功码。
func (c Code) IsSuccess() bool {
	return c == Success
}
