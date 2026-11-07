// Package model 定义数据库实体与领域模型。
//
// 约定：
//   - 结构体字段使用大驼峰，JSON 与数据库列名统一使用小驼峰；
//   - 时间字段统一使用 UTC 存储，接口输出由序列化层转换为本地时区；
//   - 敏感字段（密码哈希）通过 `json:"-"` 禁止外泄。
package model

import "time"

// 用户角色常量。
const (
	// RoleAdmin 管理员：可管理用户、删除任意仓库、执行 GC。
	RoleAdmin = "admin"
	// RoleDeveloper 开发者：可推送与拉取有权限的仓库。
	RoleDeveloper = "developer"
	// RoleReader 只读用户：仅可拉取。
	RoleReader = "reader"
)

// 仓库可见性常量。
const (
	// VisibilityPrivate 私有仓库，需授权访问。
	VisibilityPrivate = "private"
	// VisibilityPublic 公开仓库，允许匿名拉取（需开启 allowAnonymousPull）。
	VisibilityPublic = "public"
)

// User 用户实体。
//
// 时间字段说明：未发生的时间点（如新用户从未登录）使用空值语义，
// 通过指针 + omitempty 输出，避免前端与 CLI 收到 "0001-01-01T00:00:00Z"。
type User struct {
	// Id 主键，UUID 字符串。
	Id string `json:"id" db:"id"`
	// Username 登录名，全局唯一。
	Username string `json:"username" db:"username"`
	// PasswordHash bcrypt 密码哈希，禁止序列化输出。
	PasswordHash string `json:"-" db:"password_hash"`
	// DisplayName 显示名，用于界面与审计展示。
	DisplayName string `json:"displayName" db:"display_name"`
	// Role 角色：admin / developer / reader。
	Role string `json:"role" db:"role"`
	// Enabled 是否启用，禁用后令牌立即失效。
	Enabled bool `json:"enabled" db:"enabled"`
	// FailCount 连续登录失败次数，用于账号锁定。
	FailCount int `json:"failCount" db:"fail_count"`
	// LockedUntil 锁定截止时间，为空表示未锁定。
	LockedUntil *time.Time `json:"lockedUntil,omitempty" db:"locked_until"`
	// LastLoginAt 最近登录时间，为空表示从未登录。
	LastLoginAt *time.Time `json:"lastLoginAt,omitempty" db:"last_login_at"`
	// CreatedAt 创建时间。
	CreatedAt time.Time `json:"createdAt" db:"created_at"`
	// UpdatedAt 更新时间。
	UpdatedAt time.Time `json:"updatedAt" db:"updated_at"`
}

// IsAdmin 判断是否管理员。
func (u *User) IsAdmin() bool {
	return u.Role == RoleAdmin
}

// CanPush 判断是否具备推送权限（管理员与开发者可推送）。
func (u *User) CanPush() bool {
	return u.Role == RoleAdmin || u.Role == RoleDeveloper
}

// IsLocked 判断账号在指定时刻是否处于锁定状态。
func (u *User) IsLocked(now time.Time) bool {
	return u.LockedUntil != nil && u.LockedUntil.After(now)
}

// LockedUntilText 返回锁定截止时间的可读文本，未锁定时为空字符串。
func (u *User) LockedUntilText() string {
	if u.LockedUntil == nil {
		return ""
	}
	return u.LockedUntil.Local().Format("2006-01-02 15:04:05")
}

// Repository 仓库实体。仓库名支持两级命名空间，如 library/nginx、teamA/api。
type Repository struct {
	// Id 主键，UUID 字符串。
	Id string `json:"id" db:"id"`
	// Name 仓库全名，全局唯一，如 library/nginx。
	Name string `json:"name" db:"name"`
	// Namespace 命名空间（仓库名第一段），用于组织隔离。
	Namespace string `json:"namespace" db:"namespace"`
	// Description 仓库描述。
	Description string `json:"description" db:"description"`
	// Visibility 可见性：private / public。
	Visibility string `json:"visibility" db:"visibility"`
	// PullCount 累计拉取次数。
	PullCount int64 `json:"pullCount" db:"pull_count"`
	// TagsCount 标签数量，列表展示用的冗余统计字段。
	TagsCount int `json:"tagsCount" db:"tags_count"`
	// SizeBytes 仓库占用空间（去重后的 blob 总量），由统计任务刷新。
	SizeBytes int64 `json:"sizeBytes" db:"size_bytes"`
	// CreatedBy 创建人用户名。
	CreatedBy string `json:"createdBy" db:"created_by"`
	// CreatedAt 创建时间。
	CreatedAt time.Time `json:"createdAt" db:"created_at"`
	// UpdatedAt 更新时间（推送、改名时刷新）。
	UpdatedAt time.Time `json:"updatedAt" db:"updated_at"`
}

// IsPublic 判断是否公开仓库。
func (r *Repository) IsPublic() bool {
	return r.Visibility == VisibilityPublic
}

// Tag 镜像标签实体，一条记录代表“仓库 + 标签”到某个 manifest 的映射。
type Tag struct {
	// Id 主键，UUID 字符串。
	Id string `json:"id" db:"id"`
	// RepositoryId 所属仓库 ID。
	RepositoryId string `json:"repositoryId" db:"repository_id"`
	// RepositoryName 仓库全名，冗余字段便于查询与审计展示。
	RepositoryName string `json:"repositoryName" db:"repository_name"`
	// Name 标签名，同一仓库内唯一。
	Name string `json:"name" db:"name"`
	// Digest manifest 摘要，指向 Blob 表中的 manifest 记录。
	Digest string `json:"digest" db:"digest"`
	// MediaType manifest 媒体类型，如 application/vnd.oci.image.manifest.v1+json。
	MediaType string `json:"mediaType" db:"media_type"`
	// SizeBytes manifest 体积（字节）。
	SizeBytes int64 `json:"sizeBytes" db:"size_bytes"`
	// Platform 主平台描述，如 linux/amd64；多架构索引取首个可识别平台。
	Platform string `json:"platform" db:"platform"`
	// Architecture 架构，便于按架构筛选。
	Architecture string `json:"architecture" db:"architecture"`
	// Os 操作系统，便于按系统筛选。
	Os string `json:"os" db:"os"`
	// PushedBy 推送人用户名。
	PushedBy string `json:"pushedBy" db:"pushed_by"`
	// CreatedAt 首次推送时间。
	CreatedAt time.Time `json:"createdAt" db:"created_at"`
	// UpdatedAt 最近一次指向变更时间。
	UpdatedAt time.Time `json:"updatedAt" db:"updated_at"`
}

// Blob 内容寻址数据块实体，按摘要全局去重。
type Blob struct {
	// Id 主键，UUID 字符串。
	Id string `json:"id" db:"id"`
	// Digest 内容摘要，全局唯一。
	Digest string `json:"digest" db:"digest"`
	// MediaType 媒体类型，层为 tar+gzip 等，manifest 为 JSON。
	MediaType string `json:"mediaType" db:"media_type"`
	// SizeBytes 体积（字节）。
	SizeBytes int64 `json:"sizeBytes" db:"size_bytes"`
	// Kind 数据块类别：imageLayer / imageConfig / manifest / index。
	Kind string `json:"kind" db:"kind"`
	// RefCount 引用计数，为 0 时可被 GC 回收。
	RefCount int `json:"refCount" db:"ref_count"`
	// CreatedAt 创建时间。
	CreatedAt time.Time `json:"createdAt" db:"created_at"`
}

// 数据块类别常量，用于统计与 GC 策略区分。
const (
	// BlobKindLayer 镜像层。
	BlobKindLayer = "imageLayer"
	// BlobKindConfig 镜像配置 JSON。
	BlobKindConfig = "imageConfig"
	// BlobKindManifest 单架构 manifest。
	BlobKindManifest = "manifest"
	// BlobKindIndex 多架构索引 manifest list。
	BlobKindIndex = "index"
)

// AuditLog 操作审计日志实体。
type AuditLog struct {
	// Id 主键，自增序号。
	Id int64 `json:"id" db:"id"`
	// RequestId 请求追踪号，与访问日志关联。
	RequestId string `json:"requestId" db:"request_id"`
	// Username 操作人用户名。
	Username string `json:"username" db:"username"`
	// Action 操作动作，如 repository.create、image.import。
	Action string `json:"action" db:"action"`
	// Resource 操作对象，如仓库全名或镜像引用。
	Resource string `json:"resource" db:"resource"`
	// Result 操作结果：success / failure。
	Result string `json:"result" db:"result"`
	// Detail 补充说明，失败时记录原因摘要。
	Detail string `json:"detail" db:"detail"`
	// ClientIp 客户端 IP。
	ClientIp string `json:"clientIp" db:"client_ip"`
	// CreatedAt 操作时间。
	CreatedAt time.Time `json:"createdAt" db:"created_at"`
}

// 审计结果常量。
const (
	// AuditSuccess 操作成功。
	AuditSuccess = "success"
	// AuditFailure 操作失败。
	AuditFailure = "failure"
)

// ImportTask 镜像导入任务实体，支持大包异步导入与进度查询。
type ImportTask struct {
	// Id 主键，UUID 字符串（同时作为任务号返回给前端）。
	Id string `json:"id" db:"id"`
	// FileName 归档文件名。
	FileName string `json:"fileName" db:"file_name"`
	// FilePath 归档文件在服务端的存储路径。
	FilePath string `json:"filePath" db:"file_path"`
	// ArchiveType 归档格式：docker-archive / oci-layout / xrepo-archive。
	ArchiveType string `json:"archiveType" db:"archive_type"`
	// TargetNamespace 目标命名空间，为空时沿用归档内原始仓库名。
	TargetNamespace string `json:"targetNamespace" db:"target_namespace"`
	// TargetRepository 目标仓库名，为空时沿用归档内仓库名（仅单镜像场景生效）。
	TargetRepository string `json:"targetRepository" db:"target_repository"`
	// TargetTag 目标标签，为空时沿用归档内标签（仅单镜像场景生效）。
	TargetTag string `json:"targetTag" db:"target_tag"`
	// Overwrite 是否覆盖已存在的同名标签。
	Overwrite bool `json:"overwrite" db:"overwrite"`
	// Status 任务状态：pending / running / success / failure。
	Status string `json:"status" db:"status"`
	// Progress 进度百分比 0~100。
	Progress int `json:"progress" db:"progress"`
	// TotalImages 归档内镜像总数。
	TotalImages int `json:"totalImages" db:"total_images"`
	// DoneImages 已导入镜像数。
	DoneImages int `json:"doneImages" db:"done_images"`
	// Message 结果说明或失败原因。
	Message string `json:"message" db:"message"`
	// Operator 发起人用户名。
	Operator string `json:"operator" db:"operator"`
	// StartedAt 任务开始时间，未开始时为空（序列化省略）。
	StartedAt *time.Time `json:"startedAt,omitempty" db:"started_at"`
	// FinishedAt 任务结束时间，未结束时为空（序列化省略）。
	FinishedAt *time.Time `json:"finishedAt,omitempty" db:"finished_at"`
	// CreatedAt 任务创建时间。
	CreatedAt time.Time `json:"createdAt" db:"created_at"`
}

// 任务状态常量。
const (
	// TaskStatusPending 待执行。
	TaskStatusPending = "pending"
	// TaskStatusRunning 执行中。
	TaskStatusRunning = "running"
	// TaskStatusSuccess 成功。
	TaskStatusSuccess = "success"
	// TaskStatusFailure 失败。
	TaskStatusFailure = "failure"
)

// Container 容器部署记录。
//
// 说明：运行时是容器状态的唯一权威来源，本表只保存「部署意图」与
// 运行时不返回的元数据（部署人、来源镜像引用、原始请求参数），
// 用于列表展示、审计追溯与重建容器。容器被外部删除时本表记录保留，
// 状态标记为 missing，由同步任务刷新。
type Container struct {
	// Id 主键，UUID 字符串。
	Id string `json:"id" db:"id"`
	// Name 容器名，全局唯一。
	Name string `json:"name" db:"name"`
	// RuntimeId 运行时返回的容器 ID。
	RuntimeId string `json:"runtimeId" db:"runtime_id"`
	// Image 镜像引用，如 127.0.0.1:9090/library/nginx:1.25。
	Image string `json:"image" db:"image"`
	// Repository 来源仓库名，便于按仓库统计容器。
	Repository string `json:"repository" db:"repository"`
	// Tag 来源标签。
	Tag string `json:"tag" db:"tag"`
	// State 最近一次同步的运行时状态。
	State string `json:"state" db:"state"`
	// Status 人类可读状态。
	Status string `json:"status" db:"status"`

	// CpuLimit CPU 上限（核数），0 表示不限制。
	CpuLimit float64 `json:"cpuLimit" db:"cpu_limit"`
	// MemoryLimitMb 内存上限（MB），0 表示不限制。
	MemoryLimitMb int64 `json:"memoryLimitMb" db:"memory_limit_mb"`
	// DiskLimitMb 可写层上限（MB），0 表示不限制。
	DiskLimitMb int64 `json:"diskLimitMb" db:"disk_limit_mb"`
	// PidsLimit 进程数上限，0 表示不限制。
	PidsLimit int64 `json:"pidsLimit" db:"pids_limit"`

	// PortsJson 端口映射的 JSON 序列化，便于原样还原。
	PortsJson string `json:"-" db:"ports_json"`
	// MountsJson 目录挂载的 JSON 序列化。
	MountsJson string `json:"-" db:"mounts_json"`
	// EnvJson 环境变量的 JSON 序列化（可能含敏感值，不对外输出）。
	EnvJson string `json:"-" db:"env_json"`
	// CommandJson 启动命令的 JSON 序列化。
	CommandJson string `json:"-" db:"command_json"`
	// RestartPolicy 重启策略。
	RestartPolicy string `json:"restartPolicy" db:"restart_policy"`
	// NetworkMode 网络模式。
	NetworkMode string `json:"networkMode" db:"network_mode"`
	// AutoRemove 退出后自动删除。
	AutoRemove bool `json:"autoRemove" db:"auto_remove"`

	// Operator 部署人用户名。
	Operator string `json:"operator" db:"operator"`
	// CreatedAt 部署时间。
	CreatedAt time.Time `json:"createdAt" db:"created_at"`
	// UpdatedAt 最近同步时间。
	UpdatedAt time.Time `json:"updatedAt" db:"updated_at"`
}

// ImageRef 镜像引用，解析后的结构化表示。
type ImageRef struct {
	// Registry 仓库地址，如 127.0.0.1:9090。
	Registry string `json:"registry"`
	// Repository 仓库全名，如 library/nginx。
	Repository string `json:"repository"`
	// Tag 标签，与 Digest 至少一个非空。
	Tag string `json:"tag"`
	// Digest 摘要，为空表示按标签解析。
	Digest string `json:"digest"`
}

// String 还原为可读镜像引用字符串。
func (r ImageRef) String() string {
	ref := r.Repository
	if r.Tag != "" {
		ref += ":" + r.Tag
	} else if r.Digest != "" {
		ref += "@" + r.Digest
	}
	if r.Registry != "" {
		ref = r.Registry + "/" + ref
	}
	return ref
}
