# xrepo

信创环境下的开源容器镜像仓库。单二进制交付，支持完全离线安装，兼容 Docker 与 OCI 生态。

---

## 一、这是什么

`xrepo` 是一个面向**信创内网**的容器镜像仓库，解决三类实际问题：

1. **离线镜像搬运**：把外网做好的镜像（`docker save` 产物、OCI Layout）导入内网仓库，或反向导出后在离线机器 `docker load`。
2. **内网镜像分发**：提供标准 OCI Distribution V2 协议，`docker`、`podman`、`skopeo`、`containerd`、K8s 均可直接推拉。
3. **存储与审计可控**：内容寻址去重、引用计数垃圾回收、全量操作审计，满足等保与信创验收要求。

**不做什么**：不提供容器运行时（不执行容器）、不做镜像构建、不重启 `docker`。它只负责「存镜像、发镜像」。

## 二、核心特性

| 特性 | 说明 |
| --- | --- |
| 单二进制 | 静态编译，无 CGO、无外部运行时依赖，13 MB |
| 离线安装 | 一条命令完成，含 systemd、配置、随机密钥生成 |
| 自有 CLI | 命令为 `xrepo`，不复用 `docker` 命令名，避免语义混淆 |
| 多格式 | `docker-archive`、`oci-layout`、`xrepo-archive` 三向互转 |
| 标准协议 | OCI Distribution V2，含分块上传与跨仓库挂载 |
| 内容去重 | 相同层只存一份，跨仓库共享 |
| 安全回收 | 基于引用可达性的 GC，支持保留窗口与预演 |
| 审计留痕 | 登录、推送、删除、回收全部记录，含客户端 IP 与追踪号 |
| 多架构 | x86_64（海光/兆芯）、aarch64（飞腾/鲲鹏） |
| 桌面版 | 打包为桌面软件：内置服务端、原生菜单、免登录，双击即用 |

## 三、与 GitHub 参考项目的关系

本项目在协议与数据模型上对齐业界实现，但针对信创场景做了取舍：

| 参考项目 | 借鉴内容 | 本项目差异 |
| --- | --- | --- |
| [distribution/distribution](https://github.com/distribution/distribution) | Registry V2 协议端点、错误码规范、分块上传流程 | 单进程内嵌元数据库，无需 Redis 与外部存储驱动 |
| [project-zot/zot](https://github.com/project-zot/zot) | 单二进制 + OCI 原生存储布局 | 增加归档导入导出与图形控制台 |
| [goharbor/harbor](https://github.com/goharbor/harbor) | 角色模型、审计日志、GC 思路 | 去掉 PostgreSQL/Redis/Trivy 等重型依赖，单机可跑 |
| [google/go-containerregistry](https://github.com/google/go-containerregistry) | OCI Layout / docker-archive 解析思路 | 自行实现，零第三方容器依赖，便于审计与信创合规 |

## 四、三种使用形态

| 形态 | 启动方式 | 适用场景 |
| --- | --- | --- |
| **桌面版** | 双击应用图标 | 单机运维、演示、离线笔记本 |
| **CLI + Web** | `xrepo serve` + 浏览器 | 服务器长期部署（systemd） |
| **容器版** | `docker compose up` | 已有容器环境 |

三者共用同一套后端与同一份前端，功能完全一致。

桌面版是**原生形态**：左侧导航 + 标题栏 + 状态栏、系统菜单栏、免登录直接进入。
服务端部署版仍保留完整登录鉴权。详见 [docs/DESKTOP.md](docs/DESKTOP.md)。

## 五、快速开始

```bash
# 1. 编译（本机）
./scripts/build.sh linux

# 2. 离线安装（目标机，root）
tar -xzf dist/xrepo-offline-amd64.tar.gz
cd xrepo-offline-amd64
sudo ./offline-install.sh
```

安装完成后：

```bash
# 登录
xrepo login --server http://<主机IP>:9090 --username admin --password 'Xrepo@123456'

# 导入 docker save 产物
xrepo import -f nginx.tar

# 指定仓库名与标签
xrepo import -f nginx.tar -r library/nginx -t 1.25 --overwrite

# 查看
xrepo ls
xrepo ls library/nginx
xrepo inspect library/nginx

# 服务端状态与任务跟踪
xrepo status
xrepo task list --watch

# 环境自检（容器能力依赖宿主机运行时）
xrepo doctor

# 部署容器并限制资源
xrepo container run library/nginx:1.25 --name web-01 \
  --port 8080:80 --cpu 2 --memory 1024 --disk 2048

# 跟踪日志与资源占用
xrepo container logs web-01 -f
xrepo container stats web-01

# 导出为 docker load 兼容格式（在离线机器上 docker load 即可）
xrepo pull library/nginx:1.25 -f nginx.tar

# 从仓库导出为 OCI Layout
xrepo export library/nginx:1.25 -f nginx.oci.tar --format oci-layout
```

浏览器访问 `http://<主机IP>:9090` 即为图形控制台。

也可以直接构建桌面软件（无需安装服务端）：

```bash
./scripts/build-desktop.sh                 # 构建桌面应用
./scripts/build-dmg.sh                     # macOS：额外打包成 DMG 安装包
open dist/desktop/xrepo-desktop.app        # macOS 直接运行
./dist/desktop/xrepo-desktop-linux-amd64   # Linux 直接运行
```

## 六、命令行总览

| 命令 | 作用 |
| --- | --- |
| `xrepo serve` | 启动服务端 |
| `xrepo login` / `logout` / `config` | 客户端凭证管理 |
| `xrepo import` | 导入归档到仓库（对应「推送」） |
| `xrepo export` | 从仓库导出归档（落服务端或本地） |
| `xrepo push` / `pull` | 推送 / 拉取语义别名 |
| `xrepo ls` | 查看仓库与标签 |
| `xrepo rm` | 删除仓库或标签（带二次确认） |
| `xrepo gc` | 垃圾回收（默认预演） |
| `xrepo user` | 用户管理（create / list / passwd / enable / disable / delete） |
| `xrepo token` | 签发 Registry 访问令牌 |

所有命令支持 `--server`、`--username`、`--password`、`--config`（客户端配置文件路径）。

## 七、架构

```
┌─────────────────────────────────────────────────────────┐
│  接入层                                                  │
│  ├─ /api/v1/*   管理 REST（统一返回格式 + 统一错误码）      │
│  ├─ /v2/*       OCI Distribution V2（标准协议，不包装）    │
│  └─ /           内置 Web 控制台（单文件，零依赖）           │
├─────────────────────────────────────────────────────────┤
│  服务层  auth / repository / image / import / export /   │
│          gc / audit / token                              │
├─────────────────────────────────────────────────────────┤
│  存储层                                                  │
│  ├─ blobstore  内容寻址文件存储（blobs/<algo>/<ab>/…）     │
│  └─ store      SQLite 元数据（用户/仓库/标签/blob/引用/审计）│
└─────────────────────────────────────────────────────────┘
```

### 数据流：导入一个 docker save 归档

```
tar 归档
  → oci.ExtractArchive   安全解包（拒绝路径穿越与符号链接）
  → 格式归一化            docker-archive → OCI 结构（重算摘要）
  → 写入 blobstore        按内容摘要落盘，天然去重
  → 登记元数据             t_blob / t_blob_ref / t_tag
  → 刷新统计              t_repository.tags_count / size_bytes
```

### 垃圾回收原理

可达集合 = 所有标签指向的摘要 + 沿 `t_blob_ref` 递归展开的子摘要。
数据库中使用递归 CTE 一次算出不可达集合，再按保留窗口过滤后删除：

```sql
WITH RECURSIVE reachable(digest) AS (
    SELECT digest FROM t_tag
    UNION
    SELECT r.ref_digest FROM t_blob_ref r JOIN reachable ON r.owner_digest = reachable.digest
)
SELECT * FROM t_blob b
WHERE b.digest NOT IN (SELECT digest FROM reachable)
  AND b.created_at < ?
```

## 八、目录结构

```
.
├── cmd/xrepo/              程序入口
├── internal/
│   ├── cli/                命令行（serve / import / export / gc / user …）
│   ├── api/                管理 REST 处理器与中间件
│   ├── registry/           OCI Registry V2 协议端点
│   ├── service/            业务服务层
│   ├── store/              SQLite 数据访问层
│   ├── blobstore/          内容寻址存储
│   ├── oci/                镜像格式解析与导出
│   ├── config/             配置加载与校验
│   ├── server/             HTTP 服务装配与优雅关闭
│   ├── model/              数据实体
│   └── pkg/                通用工具（codes/errs/resp/jwtx/hashx/logx/cryptox/ctxkit）
├── web/index.html          内置控制台
├── deploy/                 部署产物（systemd / compose / helm / nfpm / Dockerfile）
├── scripts/                构建、离线安装、冒烟测试脚本
├── test/tools/mkarchive/   测试镜像归档生成工具
└── docs/                   接口与部署文档
```

## 九、开发

```bash
# 运行全部测试
go test ./...

# 生成测试镜像归档（无需 Docker）
go run ./test/tools/mkarchive -repo library/demo -tag v1 -format docker -out /tmp/demo.tar

# 本地启动
go run ./cmd/xrepo serve --config deploy/config.example.yaml --jwt-secret $(openssl rand -hex 48)

# 接口冒烟测试（服务启动后）
./scripts/curl-smoke.sh

# CLI 全命令测试（116 项，含错误分支）
./scripts/test-cli.sh

# 多架构构建与打离线包
./scripts/build.sh all --package
```

## 十、文档

- [接口文档](docs/API.md)：全部 REST 与 Registry 端点、请求响应示例、错误码
- [桌面版说明](docs/DESKTOP.md)：构建、安装、与 CLI 的关系、故障排查
- [命令行手册](docs/CLI.md)：25 个命令、通用选项、116 项测试用例
- [自研容器引擎](docs/ENGINE.md)：实现原理、与 Docker 的对应关系、平台要求
- **[快速上手](docs/GETTING-STARTED.md)**：5 分钟安装与使用指南
- **[操作手册](docs/OPERATIONS.md)**：安装、镜像、容器、macOS 虚拟机、维护、排障
- [部署文档](docs/DEPLOY.md)：systemd / Compose / K8s / 系统包四种形态
- [团队规范](docs/CONVENTIONS.md)：命名、注释、返回格式、提交与测试约定

## 十一、许可证

Apache-2.0
