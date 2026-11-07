# xrepo 团队开发规范

本文档记录本项目的编码约定。所有新增代码必须遵守，评审时逐项对照。

---

## 一、命名规范

### 1.1 统一使用驼峰

| 位置 | 风格 | 示例 |
| --- | --- | --- |
| Go 结构体字段 | 大驼峰 | `RepositoryId`、`SizeBytes` |
| Go 局部变量 / 参数 | 小驼峰 | `repositoryName`、`pageSize` |
| Go 函数 / 方法 | 大驼峰（导出）/ 小驼峰（私有） | `PutManifest`、`normalizeRepositoryName` |
| JSON 字段 | 小驼峰 | `"requestId"`、`"sizeBytes"` |
| 数据库列名 | 小写下划线（SQLite 惯例） | `repository_name`、`created_at` |
| URL 路径 | 小写短横线或资源名 | `/api/v1/repositories`、`/v2/{name}/blobs/uploads/` |
| 环境变量 | 大写 + 双下划线分层 | `XREPO_SERVER__PORT` |
| 配置文件 | 小驼峰 | `readTimeoutSeconds`、`jwtSecret` |
| 前端变量 / 函数 | 小驼峰 | `state.registryHost`、`loadRepositories` |
| CSS 类名 | 小写短横线（BEM 简化） | `.stat-card`、`.btn-danger` |

**禁止事项**：

- 不使用拼音命名（`yonghu`、`cangku`）；
- 不使用无意义缩写（`usr`、`cfg` 在非本地作用域内应写全 `userName`、`config`）；
- 缩写词统一大小写：`Id` 而非 `ID`、`Url` 而非 `URL`、`Ip` 而非 `IP`（与 Go 官方风格指南一致）。

**例外**：`ctxkit`、`resp`、`errs`、`logx`、`jwtx`、`hashx` 等包名使用短名，因为它们在调用处大量出现，短名更易读。此类包名遵循 Go 社区惯例（`context` → `ctx`）。

### 1.2 业务术语对照

同一概念在全项目必须使用同一词，避免同义词混乱：

| 概念 | 统一用词 | 禁止使用 |
| --- | --- | --- |
| 镜像仓库（含命名空间） | `repository` | `repo`（仅可作为局部变量缩写）、`project` |
| 镜像标签 | `tag` | `label`、`version` |
| 数据块（内容寻址对象） | `blob` | `object`、`file`、`chunk` |
| 镜像清单 | `manifest` | `config`（config 特指镜像配置 JSON） |
| 多架构索引 | `index` | `manifestList`、`multiArch` |
| 可回收对象 | `unreachable` | `garbage`、`orphan`（可作为注释中的比喻） |

---

## 二、注释规范

### 2.1 强制要求

**所有导出标识符**（包、类型、函数、方法、常量、变量）必须有中文注释，且以标识符名开头。

```go
// Repository 仓库实体。仓库名支持两级命名空间，如 library/nginx、teamA/api。
type Repository struct { ... }

// GetByName 按仓库全名查询，不存在时返回 nil。
func (s *RepositoryStore) GetByName(ctx context.Context, name string) (*model.Repository, error) { ... }
```

### 2.2 结构体字段逐个注释

即使是自解释字段，也要一行中文注释说明业务含义，而非重复类型信息。

```go
// ✅ 正确：说明业务含义与约束
type AuthConfig struct {
    // JwtSecret 令牌签名密钥，长度不足 32 位时启动报错。
    JwtSecret string `json:"jwtSecret" yaml:"jwtSecret"`
    // TokenTtlMinutes 令牌有效期（分钟），默认 720（12 小时）。
    TokenTtlMinutes int `json:"tokenTtlMinutes" yaml:"tokenTtlMinutes"`
}

// ❌ 错误：只重复类型
type AuthConfig struct {
    // JwtSecret 字符串
    JwtSecret string
}
```

### 2.3 必须写注释的三种场景

1. **非显而易见的决策**：为什么这样选，而不是那样。

```go
// SQLite 写并发有限，连接数保持较小并配合 WAL。
maxOpen := cfg.Database.MaxOpenConns
```

2. **安全相关的边界**：为什么必须校验、不校验会怎样。

```go
// 使用恒定时间比较，避免签名被侧信道猜测。
if !hmac.Equal([]byte(expected), []byte(segments[2])) {
```

3. **协议兼容性**：为什么这里要偏离内部约定。

```go
// Registry 接口不使用统一返回格式，以保持与生态客户端兼容。
```

### 2.4 包注释

每个包必须有 `package xxx` 上方的包注释，说明包的职责与关键约束。

```go
// Package blobstore 实现内容寻址的二进制存储（Content-Addressable Storage）。
//
// 目录布局：
//
//	<root>/blobs/sha256/ab/abcdef.../data   内容本体
//	<root>/tmp/<sessionId>/                 分块上传临时区
//
// 采用两级十六进制目录拆分，避免单目录文件数过多导致的 ext4 / xfs 性能衰退。
package blobstore
```

### 2.5 注释格式

- 使用 `//` 而非 `/* */`（除包文档中的代码块示例）；
- 中英文之间加空格：`查询仓库失败: %w`（冒号后统一半角空格 + 中文）；
- 不在行尾写注释（除极短的类型标记）；
- 注释中的标点使用中文全角句号。

---

## 三、统一返回格式

### 3.1 管理 REST 接口

**所有** `/api/v1/*` 接口必须使用 `internal/pkg/resp` 输出，禁止 `c.JSON` 直接输出裸结构。

```go
// ✅ 正确
func (h *Handler) GetRepository(c *gin.Context) {
    repo, err := h.services.Repository.Get(c.Request.Context(), repositoryName)
    if err != nil {
        respondError(c, err)   // 内部已转换为统一格式
        return
    }
    resp.Ok(c, repo)
}

// ❌ 错误：绕过了统一格式
c.JSON(http.StatusOK, repo)
```

可用方法：

| 方法 | 用途 |
| --- | --- |
| `resp.Ok(c, data)` | 成功并返回数据 |
| `resp.OkPage(c, items, total, page, pageSize)` | 成功并返回分页数据 |
| `resp.OkMsg(c, message)` | 成功且无数据（删除、登出等） |
| `resp.Fail(c, err)` | 失败，自动从 `errs.BizError` 提取业务码 |
| `resp.FailCode(c, code)` | 失败，使用业务码默认文案 |
| `resp.FailMsg(c, code, message)` | 失败，自定义文案 |
| `resp.AbortWithError(c, err)` | 失败并中断中间件链 |

### 3.2 Registry 协议接口例外

`/v2/*` 必须返回 OCI 规范格式，**不得**套用 `resp`：

```go
// Registry V2 是行业标准协议，客户端依赖原生响应体与状态码。
h.writeError(c, http.StatusNotFound, ErrorCodeBlobUnknown, "数据块不存在")
```

这是唯一的例外，新增 `/v2` 端点时必须沿用 `registry` 包内的 `writeError`。

### 3.3 分页结构

分页字段名固定为 `items` / `total` / `page` / `pageSize`，不得使用 `list` / `count` / `current` 等变体。

---

## 四、错误处理

### 4.1 三层结构

| 层 | 错误类型 | 处理方式 |
| --- | --- | --- |
| store / blobstore / oci | 原生 `error`（`fmt.Errorf` 包装） | 只补充上下文，不判断业务语义 |
| service | `*errs.BizError` | 转换为业务错误，决定业务码 |
| api / registry | — | 统一转换为响应格式 |

### 4.2 service 层写法

```go
// ✅ 正确：明确业务码并补充上下文
repo, err := s.repos.GetByName(ctx, normalized)
if err != nil {
    return nil, errs.Wrap(codes.DatabaseError, err)
}
if repo == nil {
    return nil, errs.Newf(codes.NotFound, "仓库 %s 不存在", normalized)
}

// ❌ 错误：直接透传底层错误，导致前端收到 500
return nil, err
```

### 4.3 错误信息措辞

- 面向用户的错误信息必须说明**发生了什么**和**怎么处理**；
- 不暴露内部路径、SQL、堆栈；
- 统一使用 `errs.Newf` 的中文模板，参数用 `%s` / `%d` 而非字符串拼接。

```go
// ✅ 正确
errs.Newf(codes.ParamInvalid, "仓库名 %s 含非法字符，仅允许小写字母、数字及 . _ -", segment)

// ❌ 错误
errors.New("invalid char in " + segment)   // 英文、无上下文、无业务码
```

### 4.4 常见错误码映射

| 场景 | 业务码 |
| --- | --- |
| 必填参数缺失、格式错误 | `codes.ParamInvalid` |
| 查询对象不存在 | `codes.NotFound` |
| 唯一性冲突 | `codes.Conflict` |
| 无操作权限 | `codes.Forbidden` |
| 摘要不匹配 | `codes.DigestMismatch` |
| 存储 IO 失败 | `codes.StorageError` |
| 数据库失败 | `codes.DatabaseError` |

---

## 五、分层与依赖

### 5.1 依赖方向（单向，禁止反向引用）

```
cmd  →  cli  →  server  →  api / registry  →  service  →  store / blobstore / oci  →  pkg
```

约束：

- `service` **不得** import `gin`；
- `store` / `blobstore` / `oci` **不得** import `service`；
- `pkg` 是最底层，**不得** import 任何 `internal` 下的其他业务包（除 `pkg` 内部）。

### 5.2 依赖查询命令

```bash
# 检查 service 是否误引 gin
go list -deps ./internal/service | grep gin && echo "违规"

# 检查 store 是否误引 service
go list -deps ./internal/store | grep internal/service && echo "违规"
```

建议把上述检查加入 CI。

### 5.3 事务边界

跨表写入必须在 `store` 层用事务完成，`service` 层只负责编排与错误转换。

```go
// ✅ 正确：store 层保证原子性
func (s *RepositoryStore) Delete(ctx context.Context, id string) error {
    tx, err := s.db.BeginTx(ctx, nil)
    // ...删除标签、删除仓库、提交
}
```

---

## 六、测试规范

### 6.1 覆盖要求

| 层 | 要求 | 现状 |
| --- | --- | --- |
| `pkg` 工具包 | 必测，含边界与错误分支 | `hashx`、`jwtx` 已覆盖 |
| `store` | 必测，含唯一约束与级联 | 已覆盖 |
| `oci` | 必测，含往返一致性 | 已覆盖 |
| `service` | 必测，走真实 SQLite（临时目录） | 已覆盖 |
| `api` / `registry` | 必测，用 `httptest` 走真实路由 | 已覆盖 |
| `cli` | 建议测参数解析；网络部分用集成脚本 | 部分 |

### 6.2 测试写法约定

```go
// ✅ 正确：表驱动 + t.Run 子测试，中文用例名
cases := []struct {
    name    string
    digest  string
    wantErr bool
}{
    {name: "合法 sha256", digest: "sha256:e3b0...", wantErr: false},
    {name: "长度不足", digest: "sha256:abcd", wantErr: true},
}
for _, tc := range cases {
    t.Run(tc.name, func(t *testing.T) { ... })
}
```

规则：

1. **不使用 mock 数据库**：直接用真实 SQLite + `t.TempDir()`，避免 mock 与真实行为漂移；
2. **不使用 `assert` 库**：只用标准库 `t.Fatalf` / `t.Errorf`，减少依赖；
3. **错误信息必须说明期望与实际**：

```go
t.Fatalf("摘要不一致：期望 %s，实际 %s", expected, actual)
```

4. **测试函数注释**：每个 `TestXxx` 上方一行中文说明测什么。

```go
// TestGcRemovesUnreferencedBlobs 验证 GC 清理无引用数据块且不影响可达对象。
func TestGcRemovesUnreferencedBlobs(t *testing.T) { ... }
```

### 6.3 必须覆盖的边界

- 空输入、超长输入、非法字符；
- 路径穿越（`../`、绝对路径、符号链接）；
- 摘要不匹配、被篡改的令牌；
- 并发（用 `-race` 跑）；
- 幂等性（重复导入、重复删除、重复创建）。

### 6.4 运行

```bash
go test ./...                    # 全量
go test -race ./internal/...     # 竞态检测
go test -run TestGc -v ./internal/service/   # 单测
./scripts/curl-smoke.sh          # 接口冒烟（需启动服务）
```

---

## 七、提交规范

### 7.1 提交信息格式

```
<类型>: <简短说明（中文，不超过 50 字）>

<可选：原因与影响说明>
```

类型：

| 类型 | 用途 |
| --- | --- |
| `feat` | 新功能 |
| `fix` | 缺陷修复 |
| `refactor` | 重构（不改变行为） |
| `perf` | 性能优化 |
| `docs` | 文档 |
| `test` | 测试 |
| `build` | 构建 / 依赖 |
| `chore` | 杂项 |

示例：

```
feat: 支持导入 OCI Image Layout 归档

原实现仅支持 docker save 产物，无法处理 skopeo / buildah
导出的 OCI Layout。新增格式探测与归一化，导入后统一转为
OCI 媒体类型，使后续推送拉取逻辑无需区分来源。
```

### 7.2 提交前检查

```bash
gofmt -l .              # 必须无输出
go vet ./...            # 必须无输出
go build ./...          # 必须通过
go test ./...           # 必须全绿
```

建议配置 pre-commit 钩子执行上述命令。

---

## 八、安全约定

### 8.1 输入校验

所有外部输入在使用前必须校验：

| 输入来源 | 校验内容 |
| --- | --- |
| 归档路径 | 拒绝 `..`、绝对路径、符号链接、硬链接 |
| 摘要字符串 | 正则校验算法与十六进制，防止路径注入 |
| 仓库名 | 字符集白名单 + 长度 + 段数限制 |
| 上传体积 | `io.LimitReader` 限制，防止磁盘耗尽 |
| Token | 恒定时间比较签名，校验有效期 |

### 8.2 敏感信息

- 密码只存 bcrypt 哈希，字段标记 `json:"-"`；
- 密码哈希、签名密钥不得进入日志；
- 配置中的密钥不得写入错误响应；
- 客户端凭证文件权限固定 `0600`。

### 8.3 SQL

全部使用参数化查询，禁止字符串拼接 SQL：

```go
// ✅ 正确
s.db.QueryContext(ctx, `SELECT ... WHERE name = ?`, name)

// ❌ 错误：SQL 注入
s.db.QueryContext(ctx, "SELECT ... WHERE name = '"+name+"'")
```

表名与列名来自常量，不得来自用户输入。

---

## 九、文档要求

| 变更类型 | 必须更新 |
| --- | --- |
| 新增 / 修改 API | `docs/API.md` |
| 新增配置项 | `deploy/config.example.yaml` 与 `docs/DEPLOY.md` |
| 新增 CLI 命令 | `README.md` 命令表与 `xrepo help` |
| 新增部署形态 | `docs/DEPLOY.md` |

配置项新增时必须同步三处：结构体字段（含注释）、`Default()` 默认值、`applyEnv` 环境变量映射。

---

## 十、性能与容量

### 10.1 流式处理

禁止把镜像层读入内存，必须使用流式 IO：

```go
// ✅ 正确：流式复制，内存占用恒定
io.Copy(writer, reader)

// ❌ 错误：整层载入内存
data, _ := io.ReadAll(reader)
```

例外：manifest 与镜像配置 JSON（通常 < 4 MB）可以整体读入，但需用 `io.LimitReader` 兜底。

### 10.2 并发

- HTTP 处理器由 gin 并发调度，共享状态必须加锁（参考 `blobstore.sessions` 的 `sync.RWMutex`）；
- 后台任务（审计写入、导入任务）使用独立 goroutine + 缓冲通道，避免阻塞请求；
- GC 与导入任务通过 `sync.Map` / 布尔标志防重入。

### 10.3 容量估算

| 镜像规模 | 元数据行数估算 | SQLite 体积 |
| --- | --- | --- |
| 1000 个标签 | ~5000 行 | < 20 MB |
| 10000 个标签 | ~50000 行 | < 200 MB |

镜像层本体不受此影响（落在文件系统）。超过 5 万标签时建议评估迁移到外部数据库（需扩展 `store` 层的驱动实现，`service` 与 `api` 无需改动）。
