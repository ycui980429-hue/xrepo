# xrepo 接口文档

本文档描述 xrepo 对外暴露的两套接口：

- **管理 REST**：路径前缀 `/api/v1`，统一返回格式，供 Web 控制台与 CLI 使用；
- **OCI Registry V2**：路径前缀 `/v2`，遵循 OCI Distribution Spec，供 docker / podman / skopeo / containerd 使用。

---

## 一、通用约定

### 1.1 基础信息

| 项 | 值 |
| --- | --- |
| 协议 | HTTP/1.1 |
| 默认端口 | 9090 |
| 字符集 | UTF-8 |
| 管理接口前缀 | `/api/v1` |
| 协议接口前缀 | `/v2` |
| 认证方式 | `Authorization: Bearer <token>` |

### 1.2 统一返回格式

**所有管理 REST 接口**（含错误分支）返回：

```json
{
  "code": 0,
  "message": "操作成功",
  "requestId": "cd064d3e91554c36b6fd9d3eba42c1fa",
  "timestamp": 1793956428474,
  "data": {}
}
```

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `code` | int | 业务码，`0` 表示成功 |
| `message` | string | 提示文案，成功时为「操作成功」 |
| `requestId` | string | 请求追踪号，与日志关联 |
| `timestamp` | int64 | 服务端时间戳（毫秒） |
| `data` | any | 业务数据，失败时缺省 |

分页接口的 `data` 结构固定为：

```json
{
  "items": [],
  "total": 0,
  "page": 1,
  "pageSize": 20
}
```

> **例外**：`/v2/*` 的 Registry 协议接口必须遵循上游规范，不使用上述包装。
> 该差异是刻意设计，任何改造都应保持 Registry 端点的原生响应。

### 1.3 业务错误码

| code | HTTP | 含义 | 典型场景 |
| --- | --- | --- | --- |
| 0 | 200 | 成功 | — |
| 10001 | 400 | 参数不合法 | 仓库名格式错误、分页参数非法 |
| 10002 | 401 | 未登录或凭证失效 | 缺少令牌、令牌过期 |
| 10003 | 403 | 无权限 | 非管理员访问用户管理、只读用户推送 |
| 10004 | 404 | 资源不存在 | 仓库/标签/任务不存在 |
| 10005 | 409 | 资源冲突 | 仓库重名、GC 并发执行 |
| 10006 | 429 | 触发限流 | 预留 |
| 10007 | 415 | 媒体类型不支持 | 上传 `.zip` 而非归档 |
| 20001 | 500 | 服务内部错误 | 未捕获异常 |
| 20002 | 500 | 存储读写失败 | 磁盘满、权限不足 |
| 20003 | 500 | 数据库异常 | 连接失败、约束冲突 |
| 30001 | 400 | 摘要校验失败 | 声明摘要与实际内容不符 |
| 30002 | 400 | 清单格式非法 | manifest JSON 结构错误 |
| 30003 | 400 | 归档非法 | 缺 manifest.json、归档损坏 |
| 30004 | 415 | 格式不支持 | 非分发层、多架构导出为 docker-archive |
| 30005 | 404 | 数据块缺失 | manifest 引用的层尚未上传 |

### 1.4 分页参数

| 参数 | 类型 | 默认 | 上限 | 说明 |
| --- | --- | --- | --- | --- |
| `page` | int | 1 | — | 页码，从 1 开始 |
| `pageSize` | int | 20 | 100 | 每页条数，超限自动截断 |

---

## 二、认证

### 2.1 登录

```
POST /api/v1/auth/login
Content-Type: application/json
```

请求体：

```json
{
  "username": "admin",
  "password": "Xrepo@123456"
}
```

响应：

```json
{
  "code": 0,
  "message": "操作成功",
  "requestId": "0a1b2c",
  "timestamp": 1793956428474,
  "data": {
    "token": "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9...",
    "expiresAt": 1793985228,
    "user": {
      "id": "5f3d...",
      "username": "admin",
      "displayName": "系统管理员",
      "role": "admin",
      "enabled": true,
      "lastLoginAt": "2026-11-06T09:13:48Z",
      "createdAt": "2026-11-06T09:13:40Z",
      "updatedAt": "2026-11-06T09:13:48Z"
    }
  }
}
```

失败场景：

| 场景 | code | HTTP |
| --- | --- | --- |
| 用户名或密码错误 | 10002 | 401 |
| 账号被禁用 | 10003 | 403 |
| 连续失败被锁定 | 10003 | 403 |

### 2.2 获取当前用户

```
GET /api/v1/auth/profile
Authorization: Bearer <token>
```

响应 `data` 为当前用户对象（不含 `passwordHash`）。

### 2.3 修改密码

```
PUT /api/v1/auth/password
Authorization: Bearer <token>
Content-Type: application/json

{
  "oldPassword": "Xrepo@123456",
  "newPassword": "NewStrong@2026"
}
```

### 2.4 登出

```
POST /api/v1/auth/logout
```

当前实现为无状态令牌，接口仅作语义占位；强化方案可扩展令牌黑名单。

---

## 三、仓库管理

### 3.1 创建仓库

```
POST /api/v1/repositories
Authorization: Bearer <token>
Content-Type: application/json

{
  "name": "nginx",
  "description": "基础 Web 服务镜像",
  "visibility": "private"
}
```

字段说明：

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `name` | 是 | 仓库名。单段名称自动补 `library/` 前缀；最多两级；仅允许小写字母、数字与 `. _ -`，且分隔符不能在首尾 |
| `description` | 否 | 描述 |
| `visibility` | 否 | `private`（默认）/ `public` |

响应 `data`：

```json
{
  "id": "8d1f...",
  "name": "library/nginx",
  "namespace": "library",
  "description": "基础 Web 服务镜像",
  "visibility": "private",
  "pullCount": 0,
  "tagsCount": 0,
  "sizeBytes": 0,
  "createdBy": "admin",
  "createdAt": "2026-11-06T09:14:00Z",
  "updatedAt": "2026-11-06T09:14:00Z"
}
```

### 3.2 查询仓库列表

```
GET /api/v1/repositories?page=1&pageSize=20&keyword=nginx&visibility=private
Authorization: Bearer <token>
```

| 参数 | 说明 |
| --- | --- |
| `keyword` | 按仓库名或描述模糊匹配 |
| `visibility` | 按可见性过滤，留空为全部 |

### 3.3 查询仓库详情

```
GET /api/v1/repositories/{namespace}/{name}
Authorization: Bearer <token>
```

> 路径中的仓库名允许包含一级斜杠，如 `/api/v1/repositories/library/nginx`。

### 3.4 更新仓库

```
PUT /api/v1/repositories/library/nginx
Authorization: Bearer <token>
Content-Type: application/json

{
  "description": "更新后的描述",
  "visibility": "public"
}
```

字段均可选；`description` 传空字符串表示清空。

### 3.5 删除仓库

```
DELETE /api/v1/repositories/library/nginx
Authorization: Bearer <token>
```

级联删除该仓库下全部标签。数据块由 GC 异步回收，不在此处立即删除（避免误删被其他仓库共享的层）。

### 3.6 查询标签列表

```
GET /api/v1/repositories/library/nginx/tags?page=1&pageSize=20
Authorization: Bearer <token>
```

响应 `items` 元素：

```json
{
  "id": "c2a1...",
  "repositoryId": "8d1f...",
  "repositoryName": "library/nginx",
  "name": "1.25",
  "digest": "sha256:c3e853440ad5543294e2ba27f581732bcf1becf2eac705d5045f2914d078db3b",
  "mediaType": "application/vnd.oci.image.manifest.v1+json",
  "sizeBytes": 2489,
  "platform": "linux/amd64",
  "architecture": "amd64",
  "os": "linux",
  "pushedBy": "admin",
  "createdAt": "2026-11-06T09:14:29Z",
  "updatedAt": "2026-11-06T09:14:29Z"
}
```

### 3.7 删除标签

```
DELETE /api/v1/repositories/library/nginx/tags/1.25
Authorization: Bearer <token>
```

---

## 四、镜像导入导出

### 4.1 同步导入

```
POST /api/v1/images/import
Authorization: Bearer <token>
Content-Type: multipart/form-data
```

| 表单字段 | 必填 | 说明 |
| --- | --- | --- |
| `file` | 是 | 归档文件，扩展名需为 `.tar` / `.tar.gz` / `.tgz` |
| `targetNamespace` | 否 | 目标命名空间，重写归档内的第一段 |
| `targetRepository` | 否 | 目标仓库名，覆盖归档内名称（单镜像场景） |
| `targetTag` | 否 | 目标标签，覆盖归档内标签（单镜像场景） |
| `overwrite` | 否 | `true` / `false`，同名标签是否覆盖 |

响应：

```json
{
  "code": 0,
  "message": "操作成功",
  "data": {
    "totalImages": 1,
    "importedCount": 1,
    "skippedCount": 0,
    "importedBlobs": 3,
    "totalBytes": 2888,
    "items": [
      {
        "repository": "library/demo",
        "tag": "v1",
        "digest": "sha256:c3e85...",
        "platform": "linux/amd64",
        "skipped": false,
        "message": "导入成功"
      }
    ]
  }
}
```

去重语义：若同名标签已存在且摘要一致，直接跳过（`skipped=true`）；摘要不同且未开启 `overwrite` 时也跳过。

### 4.2 异步导入

```
POST /api/v1/images/import/async
Authorization: Bearer <token>
Content-Type: multipart/form-data
```

表单字段同上。服务端保存文件后立即返回任务号，导入在后台执行：

```json
{
  "code": 0,
  "data": {
    "id": "task-uuid",
    "fileName": "nginx.tar",
    "status": "pending",
    "progress": 0,
    "operator": "admin",
    "createdAt": "2026-11-06T09:20:00Z"
  }
}
```

### 4.3 查询导入任务

```
GET /api/v1/images/import/tasks?status=running&page=1&pageSize=20
GET /api/v1/images/import/tasks/{id}
Authorization: Bearer <token>
```

任务状态：`pending` → `running` → `success` / `failure`。

### 4.4 导出并下载

```
GET /api/v1/images/export?repository=library/nginx&reference=1.25&format=docker-archive
Authorization: Bearer <token>
```

直接返回 `application/x-tar` 流，带 `Content-Disposition: attachment`。

| 参数 | 说明 |
| --- | --- |
| `repository` | 仓库全名，必填 |
| `reference` | 标签或摘要，默认 `latest` |
| `format` | `docker-archive`（默认）/ `oci-layout` / `xrepo-archive` |

> `docker-archive` 格式不支持多架构索引；多架构镜像请使用 `oci-layout`。

### 4.5 导出到服务端文件

```
POST /api/v1/images/export
Authorization: Bearer <token>
Content-Type: application/json

{
  "repository": "library/nginx",
  "reference": "1.25",
  "format": "xrepo-archive"
}
```

响应：

```json
{
  "code": 0,
  "data": {
    "filePath": "/var/lib/xrepo/storage/archive/library_nginx-1.25-xrepo-archive.tar",
    "fileName": "library_nginx-1.25-xrepo-archive.tar",
    "sizeBytes": 10752
  }
}
```

### 4.6 查询服务端归档

```
GET /api/v1/images/archives
Authorization: Bearer <token>
```

---

## 五、用户管理（管理员）

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/v1/users` | 分页查询，支持 `keyword` |
| POST | `/api/v1/users` | 创建用户 |
| GET | `/api/v1/users/{id}` | 查询详情 |
| PUT | `/api/v1/users/{id}` | 更新（显示名、角色、启用状态、重置密码） |
| DELETE | `/api/v1/users/{id}` | 删除用户 |

创建请求：

```json
{
  "username": "dev01",
  "password": "Dev@123456",
  "displayName": "开发一号",
  "role": "developer"
}
```

角色：`admin`（全部权限）、`developer`（推送+拉取）、`reader`（仅拉取）。

约束：

- 密码至少 8 位、至多 72 位；
- 不能删除当前登录账号；
- 系统至少保留一个启用状态的管理员。

更新请求字段均可选：

```json
{
  "displayName": "新显示名",
  "role": "admin",
  "enabled": false,
  "password": "重置后密码"
}
```

---

## 六、运维接口

### 6.1 首页统计

```
GET /api/v1/dashboard/summary
```

```json
{
  "code": 0,
  "data": {
    "repositoryCount": 2,
    "userCount": 1,
    "blobCount": 6,
    "layerCount": 2,
    "totalBytes": 5843,
    "registryHost": "127.0.0.1:19090"
  }
}
```

### 6.2 存储统计

```
GET /api/v1/storage/stats
Authorization: Bearer <token>（管理员）
```

```json
{
  "code": 0,
  "data": {
    "blobCount": 6,
    "layerCount": 2,
    "totalBytes": 5843,
    "diskTotal": 494384795648,
    "diskFree": 121812377600,
    "rootDir": "/var/lib/xrepo/storage"
  }
}
```

### 6.3 垃圾回收预演

```
GET /api/v1/gc/preview
Authorization: Bearer <token>（管理员）
```

### 6.4 执行垃圾回收

```
POST /api/v1/gc
Authorization: Bearer <token>（管理员）
Content-Type: application/json

{
  "dryRun": false,
  "retainHours": 24
}
```

`retainHours` 语义：

| 取值 | 含义 |
| --- | --- |
| 省略 / `0` | 使用服务端配置 `task.gcRetainHours`（默认 24） |
| 正数 | 只回收早于该小时数之前创建的不可达对象 |
| 负数 | 不设保留窗口，立即回收（仅用于测试或确认无并发上传时） |

响应：

```json
{
  "code": 0,
  "data": {
    "scannedBlobs": 1,
    "deletedBlobs": 1,
    "freedBytes": 24,
    "failedDigests": [],
    "dryRun": false,
    "durationMs": 1,
    "finishedAt": "2026-11-06T09:15:49Z"
  }
}
```

### 6.5 审计日志

```
GET /api/v1/audit/logs?username=admin&action=image.push&keyword=nginx&page=1&pageSize=20
Authorization: Bearer <token>
```

| 字段 | 说明 |
| --- | --- |
| `requestId` | 与访问日志关联的追踪号 |
| `username` | 操作人 |
| `action` | 动作，如 `user.login`、`repository.create`、`image.push`、`tag.delete`、`gc.run` |
| `resource` | 操作对象 |
| `result` | `success` / `failure` |
| `clientIp` | 客户端 IP |

### 6.6 健康检查与版本

```
GET /api/v1/healthz          # 无需认证，供探针使用
GET /api/v1/version          # 无需认证
```

---

## 七、OCI Registry V2 协议

xrepo 实现了 OCI Distribution Spec 的核心端点，标准客户端可直接使用。

### 7.1 端点总览

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET / HEAD | `/v2/` | 版本探测 |
| GET | `/v2/_catalog` | 仓库枚举 |
| GET | `/v2/auth/token` | 令牌签发（Basic 认证换取 Bearer） |
| GET | `/v2/{name}/tags/list` | 标签列表 |
| GET / HEAD | `/v2/{name}/manifests/{reference}` | 拉取或探测 manifest |
| PUT | `/v2/{name}/manifests/{reference}` | 推送 manifest |
| DELETE | `/v2/{name}/manifests/{reference}` | 删除 manifest 或标签 |
| GET / HEAD | `/v2/{name}/blobs/{digest}` | 拉取或探测 blob |
| POST | `/v2/{name}/blobs/uploads/` | 开启上传会话（支持 `mount` 跨仓库挂载） |
| PATCH | `/v2/{name}/blobs/uploads/{session}` | 追加分块 |
| PUT | `/v2/{name}/blobs/uploads/{session}?digest=` | 完成上传 |
| DELETE | `/v2/{name}/blobs/uploads/{session}` | 取消上传 |
| GET | `/v2/{name}/referrers/{digest}` | 参照物列表（当前返回空索引） |

### 7.2 认证流程

```
客户端                 xrepo
  |  GET /v2/            |
  |--------------------->
  |  401 + WWW-Authenticate: Bearer realm="/v2/auth/token",service="xrepo-registry",scope="repository:library/app:pull,push"
  |<---------------------
  |  GET /v2/auth/token?service=...&scope=...
  |  Authorization: Basic base64(user:pass)
  |--------------------->
  |  200 {"token":"...","access_token":"...","expires_in":300}
  |<---------------------
  |  GET /v2/library/app/manifests/v1
  |  Authorization: Bearer <token>
  |--------------------->
  |  200 + Docker-Content-Digest
  |<---------------------
```

令牌有效期 5 分钟，载荷包含 `access` 声明（`repository:name:pull,push`）。
角色与权限映射：

| 角色 | 可授予动作 |
| --- | --- |
| admin | `pull` / `push` / `delete` |
| developer | `pull` / `push` |
| reader | `pull` |
| 匿名 | 仅公开仓库的 `pull`（需开启 `allowAnonymousPull`） |

### 7.3 错误响应

Registry 端点使用 OCI 标准错误格式：

```json
{
  "errors": [
    {
      "code": "BLOB_UNKNOWN",
      "message": "数据块不存在: sha256:0000..."
    }
  ]
}
```

常用错误码：

| code | HTTP | 含义 |
| --- | --- | --- |
| `BLOB_UNKNOWN` | 404 | blob 不存在 |
| `BLOB_UPLOAD_UNKNOWN` | 404 | 上传会话不存在 |
| `BLOB_UPLOAD_INVALID` | 400 | 上传内容非法 |
| `DIGEST_INVALID` | 400 | 摘要格式或内容不匹配 |
| `MANIFEST_BLOB_UNKNOWN` | 400 | manifest 引用的层缺失 |
| `MANIFEST_INVALID` | 400 | manifest 格式非法 |
| `MANIFEST_UNKNOWN` | 404 | manifest 不存在 |
| `NAME_INVALID` | 400 | 仓库名非法 |
| `NAME_UNKNOWN` | 404 | 仓库不存在 |
| `DENIED` | 403 | 无权限 |
| `UNAUTHORIZED` | 401 | 未认证 |
| `UNSUPPORTED` | 404 | 不支持的端点 |

### 7.4 使用 docker 客户端

> 注意：本项目 CLI 为 `xrepo`，但 Registry 协议与 docker 完全兼容，
> 已有 docker 环境的团队可直接用 docker 拉取（推送需注意多架构索引支持）。

```bash
# 拉取（需先登录，或仓库为公开且开启匿名拉取）
docker login <host>:9090
docker pull <host>:9090/library/nginx:1.25

# 推送（先打 tag，命名空间需与仓库名一致）
docker tag nginx:1.25 <host>:9090/library/nginx:1.25
docker push <host>:9090/library/nginx:1.25
```

若使用自签 HTTPS 证书，需在客户端配置 `insecure-registries`（docker 场景）或跳过校验（skopeo 的 `--tls-verify=false`）。

---

## 八、请求示例汇总

完整可执行脚本见 `scripts/curl-smoke.sh`，覆盖上述全部关键接口。核心片段：

```bash
BASE=http://127.0.0.1:9090

# 登录并保存令牌
TOKEN=$(curl -s -X POST $BASE/api/v1/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"Xrepo@123456"}' \
  | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')

# 创建仓库
curl -s -X POST $BASE/api/v1/repositories \
  -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name":"nginx","description":"Web 服务","visibility":"private"}'

# 导入镜像
curl -s -X POST $BASE/api/v1/images/import \
  -H "Authorization: Bearer $TOKEN" \
  -F "file=@nginx.tar" -F "overwrite=true"

# 查询标签
curl -s -H "Authorization: Bearer $TOKEN" \
  "$BASE/api/v1/repositories/library/nginx/tags?page=1&pageSize=20"

# 导出为 docker load 兼容格式
curl -s -H "Authorization: Bearer $TOKEN" \
  "$BASE/api/v1/images/export?repository=library/nginx&reference=1.25&format=docker-archive" \
  -o nginx.tar

# Registry 协议：探测版本
curl -s -i $BASE/v2/ | head -5

# Registry 协议：换令牌
curl -s -u admin:'Xrepo@123456' \
  "$BASE/v2/auth/token?service=xrepo-registry&scope=repository:library/nginx:pull"

# Registry 协议：拉取 manifest
curl -s -H "Authorization: Bearer $REGISTRY_TOKEN" \
  -H "Accept: application/vnd.oci.image.manifest.v1+json" \
  "$BASE/v2/library/nginx/manifests/1.25"
```

---

## 九、容器部署接口

容器能力依赖宿主机运行时（Docker / Podman）。未启用时相关接口返回 `403` 并提示配置项，
镜像仓库功能不受影响。

### 9.1 运行时信息

```
GET /api/v1/runtime/info
Authorization: Bearer <token>
```

```json
{
  "code": 0,
  "data": {
    "enabled": true,
    "info": {
      "driver": "docker",
      "version": "24.0.7",
      "apiVersion": "1.43",
      "os": "Kylin Linux Advanced Server V10",
      "architecture": "aarch64",
      "cgroupVersion": "2",
      "cgroupDriver": "systemd",
      "storageDriver": "overlay2",
      "storageBackingFs": "xfs",
      "diskLimitSupported": true,
      "diskLimitHint": "",
      "totalMemoryBytes": 16777216000,
      "ncpu": 8,
      "containerCount": 3,
      "runningCount": 1
    }
  }
}
```

`diskLimitSupported=false` 时 `diskLimitHint` 给出具体原因与修复建议。

### 9.2 部署容器

```
POST /api/v1/containers
Authorization: Bearer <token>
Content-Type: application/json
```

请求体：

| 字段 | 类型 | 默认 | 说明 |
| --- | --- | --- | --- |
| `name` | string | 自动生成 | 容器名，2~63 字符，字母数字开头 |
| `image` | string | 必填 | 镜像引用。不带 registry 前缀时自动补本仓库地址 |
| `command` | string[] | — | 覆盖镜像 CMD |
| `entrypoint` | string[] | — | 覆盖镜像 ENTRYPOINT |
| `env` | string[] | — | 环境变量，`KEY=VALUE` |
| `ports` | object[] | — | 端口映射，见下表 |
| `mounts` | object[] | — | 目录挂载 `{source,target,readOnly}` |
| `cpuLimit` | float | 配置默认 | CPU 上限（核数），`1.5` 表示 1.5 核 |
| `memoryLimitMb` | int | 配置默认 | 内存上限（MB），下限 6 |
| `diskLimitMb` | int | 不限制 | 可写层上限（MB），下限 10，需存储驱动支持 |
| `pidsLimit` | int | 不限制 | 最大进程数 |
| `restartPolicy` | string | 配置默认 | `no` / `on-failure` / `always` / `unless-stopped` |
| `networkMode` | string | `bridge` | `bridge` / `host` / `none` |
| `workingDir` | string | — | 工作目录 |
| `user` | string | — | 运行用户，如 `1000:1000` |
| `autoRemove` | bool | `false` | 退出后自动删除 |
| `pull` | bool | `false` | 部署前从本仓库拉取镜像 |
| `start` | bool | `true` | 创建后是否启动 |

`ports` 元素：

| 字段 | 说明 |
| --- | --- |
| `containerPort` | 容器端口（1-65535） |
| `hostPort` | 宿主机端口，`0` 或不传表示随机分配 |
| `protocol` | `tcp`（默认）/ `udp` |
| `hostIp` | 绑定地址，默认全部网卡 |

响应：

```json
{
  "code": 0,
  "data": {
    "id": "0f3d...",
    "name": "web-01",
    "runtimeId": "cid0001",
    "image": "127.0.0.1:9090/library/nginx:1.25",
    "state": "running",
    "limits": {
      "cpuLimit": 1.5,
      "memoryLimitMb": 1024,
      "diskLimitMb": 2048,
      "pidsLimit": 0
    },
    "ports": [{"containerPort": 80, "hostPort": 8080, "protocol": "tcp"}],
    "pulledImage": true
  }
}
```

**资源限制如何生效**（与 Docker 参数的对应关系）：

| 请求字段 | 运行时参数 | 说明 |
| --- | --- | --- |
| `cpuLimit: 1.5` | `NanoCpus: 1500000000` | 1 核 = 1e9 |
| `memoryLimitMb: 1024` | `Memory: 1GiB` + `MemorySwap: 1GiB` | swap 与内存相等以**禁用 swap**，否则容器可借 swap 突破限制 |
| `diskLimitMb: 2048` | `StorageOpt: {size: "2G"}` | 仅 overlay2+xfs(pquota) / devicemapper 支持，不支持时报错 |
| `pidsLimit: 200` | `PidsLimit: 200` | 防 fork 炸弹 |

同时每个容器自动配置日志上限（`max-size=50m`、`max-file=3`），避免刷日志打满数据盘。

**错误码**：

| 场景 | code | HTTP |
| --- | --- | --- |
| 参数越界（内存 <6MB、端口越界、非法名字） | 10001 | 400 |
| 容器名冲突 | 10005 | 409 |
| 镜像不存在 | 10004 | 404 |
| 运行时未启用 | 10003 | 403 |
| 存储驱动不支持磁盘限制 | 30004 | 415 |
| 运行时连接失败 | 20002 | 500 |

### 9.3 容器列表

```
GET /api/v1/containers?page=1&pageSize=20&state=running&keyword=nginx
Authorization: Bearer <token>
```

`state` 取值：`running` / `exited` / `paused` / `created` / `missing`。
`missing` 表示运行时中已不存在（被外部删除），记录保留供清理。

列表项在部署记录基础上合并运行时实时状态，`stateLabel` 为中文标签。

### 9.4 容器详情

```
GET /api/v1/containers/{name}
Authorization: Bearer <token>
```

### 9.5 生命周期操作

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | `/api/v1/containers/{name}/start` | 启动 |
| POST | `/api/v1/containers/{name}/stop` | 停止（优雅等待 10 秒） |
| POST | `/api/v1/containers/{name}/restart` | 重启 |
| POST | `/api/v1/containers/{name}/pause` | 暂停 |
| POST | `/api/v1/containers/{name}/unpause` | 恢复 |
| DELETE | `/api/v1/containers/{name}` | 删除（同时清理记录与匿名卷） |

安全约束：只允许操作由 xrepo 部署的容器（记录表中存在的），
避免误删宿主机上其他业务容器。

### 9.6 容器日志

```
GET /api/v1/containers/{name}/logs?tail=200&timestamps=false
Authorization: Bearer <token>
```

响应为 `text/plain`（非统一 JSON 包装），便于直接 `grep` 或重定向。
服务端会剥离 Docker 多路复用流的 8 字节帧头，输出可逐行阅读的纯文本。

### 9.7 容器资源占用

```
GET /api/v1/containers/{name}/stats
Authorization: Bearer <token>
```

```json
{
  "code": 0,
  "data": {
    "cpuPercent": 40.0,
    "memoryUsageBytes": 94371840,
    "memoryLimitBytes": 536870912,
    "memoryPercent": 17.6,
    "networkRxBytes": 1000,
    "networkTxBytes": 2000,
    "blockReadBytes": 4096,
    "blockWriteBytes": 8192,
    "pids": 7
  }
}
```

内存用量已扣除 page cache（`inactive_file`），与实际业务占用一致。

### 9.8 运行时镜像

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/v1/runtime/images` | 列出运行时中已被容器使用的镜像 |
| DELETE | `/api/v1/runtime/images?image=<引用>&force=true` | 删除运行时镜像 |

---

## 十、CLI 与接口对照

每个管理端接口都有对应的 `xrepo` 子命令，便于运维脚本化。下表给出映射关系。

### 10.1 服务端与运维

| 接口 | CLI 命令 |
| --- | --- |
| `GET /healthz` | `xrepo status`（含健康检查） |
| `GET /version` | `xrepo status` / `xrepo version` |
| `GET /dashboard/summary` | `xrepo status` |
| `GET /storage/stats` | `xrepo status` |
| `POST /gc` | `xrepo gc --dry-run=false` |
| `GET /gc/preview` | `xrepo gc`（默认预演） |
| `GET /audit/logs` | `xrepo audit [--operator X] [--action Y] [--keyword Z]` |

### 10.2 镜像搬运

| 接口 | CLI 命令 |
| --- | --- |
| `POST /images/import` | `xrepo import -f <文件> [-r 仓库] [-t 标签] [--overwrite]` |
| `POST /images/import/async` | `xrepo import --async -f <文件>` |
| `GET /images/import/tasks` | `xrepo task list [--status running] [--watch]` |
| `GET /images/import/tasks/{id}` | `xrepo task get <任务号>` / `xrepo task watch <任务号>` |
| `GET /images/export`（流式） | `xrepo export <镜像> -f <文件> --format <格式>` |
| `POST /images/export`（落服务端） | `xrepo export <镜像> --format <格式>`（不带 `-f`） |
| `GET /images/archives` | `xrepo archive list` |

### 10.3 仓库与用户

| 接口 | CLI 命令 |
| --- | --- |
| `GET /repositories` | `xrepo ls` |
| `POST /repositories` | `xrepo repo create --name <名> [--desc X] [--visibility Y]` |
| `GET /repositories/{name}` | `xrepo inspect <仓库名>` / `xrepo repo inspect <仓库名>` |
| `PUT /repositories/{name}` | `xrepo repo update <仓库名> [--desc X] [--visibility Y]` |
| `DELETE /repositories/{name}` | `xrepo rm <仓库名>` |
| `GET /repositories/{name}/tags` | `xrepo ls <仓库名>` |
| `DELETE /repositories/{name}/tags/{tag}` | `xrepo rm <仓库名>:<标签>` |
| `GET /users` | `xrepo user list` |
| `POST /users` | `xrepo user create --username X --password Y --role Z` |
| `PUT /users/{id}` | `xrepo user passwd / enable / disable` |
| `DELETE /users/{id}` | `xrepo user delete --username X` |

### 10.4 容器部署

| 接口 | CLI 命令 |
| --- | --- |
| `GET /runtime/info` | `xrepo doctor` |
| `POST /containers` | `xrepo container run <镜像> --name X --cpu 2 --memory 1024 --disk 2048 --port 8080:80` |
| `GET /containers` | `xrepo container ls [--state running]` |
| `GET /containers/{name}` | `xrepo container inspect <名称>` |
| `POST /containers/{name}/start` 等 | `xrepo container start|stop|restart|pause|unpause <名称>` |
| `DELETE /containers/{name}` | `xrepo container rm <名称>` |
| `GET /containers/{name}/logs` | `xrepo container logs <名称> --tail 200 [-f]` |
| `GET /containers/{name}/stats` | `xrepo container stats <名称>` |

### 10.5 账号

| 接口 | CLI 命令 |
| --- | --- |
| `POST /auth/login` | `xrepo login --server <地址> --username X --password Y` |
| `GET /auth/profile` | `xrepo whoami` |
| `PUT /auth/password` | `xrepo passwd --old X --new Y` |
| `POST /auth/logout` | `xrepo logout`（清除本地凭证） |

### 10.6 脚本化示例

```bash
# 巡检：服务不可用时返回非 0，可直接接入监控
xrepo status || echo "xrepo 服务异常"

# 批量导入：失败即退出（set -e）
set -e
for archive in /data/images/*.tar; do
  xrepo import -f "$archive" --overwrite
done

# 等待异步导入完成，超时由外层 timeout 控制
TASK_ID=$(xrepo import --async -f big-image.tar -o json | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
timeout 3600 xrepo task watch "$TASK_ID"

# 导出全部仓库的标签清单为 JSON，供 CMDB 采集
xrepo ls -o json > repos.json

# 审计排查：某用户最近对该镜像的所有操作
xrepo audit --operator dev01 --keyword nginx --page-size 50
```

### 10.7 输出格式约定

- 默认 `table`：按终端宽度自适应列宽，中文列头，空值显示 `—`；
- `-o json`：输出服务端返回的 `data` 原样结构（已缩进），字段名与接口文档一致；
- 错误输出到 `stderr`，正常输出到 `stdout`，便于管道处理；
- 退出码：`0` 成功、`1` 执行失败、`2` 用法错误。
