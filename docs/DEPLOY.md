# xrepo 部署文档

本文档覆盖四种交付形态，按信创现场的实际约束选择：

| 形态 | 适用场景 | 依赖 |
| --- | --- | --- |
| A. 离线安装包 + systemd | 单机物理机 / 虚拟机，最常见 | 只需 systemd |
| B. Docker Compose | 已有容器环境 | docker / podman |
| C. Helm Chart | 已有 K8s 集群 | K8s 1.20+ |
| D. deb / rpm 系统包 | 需要对接系统包管理与应用商店 | 包管理器 |

---

## 一、环境要求

### 1.1 支持平台

| 项 | 要求 |
| --- | --- |
| 操作系统 | 麒麟 V10、统信 UOS 20、openEuler 20.03+、CentOS 7+、龙蜥 Anolis |
| CPU 架构 | x86_64（海光、兆芯）、aarch64（飞腾、鲲鹏） |
| 内存 | 最低 1 GB，建议 4 GB+ |
| 磁盘 | 系统盘 2 GB + 数据盘按镜像总量 1.5 倍预留 |
| 内核 | 3.10+（用于文件系统能力，不需要 overlayfs） |
| 网络 | 内网互通；如需 HTTPS 建议前置 Nginx |

### 1.2 端口

| 端口 | 用途 | 是否可改 |
| --- | --- | --- |
| 9090 | 管理 API + Registry + Web 控制台 | 是（配置 `server.port`） |

### 1.3 依赖检查

```bash
# 确认架构
uname -m          # x86_64 或 aarch64

# 确认 systemd（形态 A / D 需要）
systemctl --version

# 确认端口未被占用
ss -lntp | grep 9090
```

> xrepo 使用纯 Go 实现的 SQLite 驱动，**不需要** libsqlite3、glibc 版本 >= 2.28，
> 也**不需要** Docker 或任何容器运行时。这是为信创老系统（如麒麟 V10 SP1）做的针对性取舍。

---

## 二、形态 A：离线安装包 + systemd

### 2.1 构建安装包（在有 Go 环境的机器上）

```bash
./scripts/build.sh all --package
```

产物：

```
dist/
├── xrepo-linux-amd64               # 单二进制
├── xrepo-linux-arm64
├── xrepo-offline-amd64.tar.gz      # 离线安装包
└── xrepo-offline-arm64.tar.gz
```

安装包内含：二进制、`config.example.yaml`、`xrepo.service`、`offline-install.sh`、文档、`SHA256SUMS`。

### 2.2 传输到目标机并校验

```bash
# 通过 U 盘 / 内网跳板机传输后校验完整性
shasum -a 256 -c SHA256SUMS

tar -xzf xrepo-offline-amd64.tar.gz
cd xrepo-offline-amd64
```

### 2.3 按需修改配置

```bash
cp config.example.yaml config.yaml
vi config.yaml
```

**必改项**：

| 配置项 | 说明 |
| --- | --- |
| `auth.jwtSecret` | 至少 32 位随机字符串。安装脚本会自动生成并写入，若手工填写请用 `openssl rand -hex 48` |
| `auth.adminPassword` | 首次登录密码，安装后请立即通过界面或 `xrepo user passwd` 修改 |
| `server.registryHost` | 改为实际访问地址，如 `10.0.0.10:9090`，影响控制台命令示例 |
| `storage.rootDir` | 建议指向独立数据盘，如 `/data/xrepo/storage` |

### 2.4 安装

```bash
sudo ./offline-install.sh
```

脚本执行的动作：

1. 创建系统用户 `xrepo`（`nologin`，无家目录登录权限）；
2. 安装二进制到 `/usr/local/bin/xrepo`；
3. 安装配置到 `/etc/xrepo/config.yaml`（已存在则不覆盖，权限 0640）；
4. 创建并授权数据目录 `/var/lib/xrepo`；
5. 安装 systemd 单元并 `enable`；
6. 启动服务并做健康检查（最多等待 30 秒）；
7. 输出访问地址与后续命令。

### 2.5 验证

```bash
systemctl status xrepo
journalctl -u xrepo -n 50
curl -s http://127.0.0.1:9090/api/v1/healthz

# 浏览器访问
http://<主机IP>:9090
```

### 2.6 升级

```bash
# 覆盖安装即可，配置与数据均保留
sudo ./offline-install.sh
systemctl restart xrepo
```

升级注意：

- 数据库表结构变更通过 `autoMigrate` 幂等执行，无需手工迁移；
- 不要在升级期间并发执行 GC（`task.gcDryRun` 建议先设 `true` 观察）。

### 2.7 卸载

```bash
sudo ./offline-install.sh --uninstall   # 保留数据与配置
sudo ./offline-install.sh --purge       # 删除全部数据
```

---

## 三、形态 B：Docker Compose

### 3.1 前置条件

目标机已有 docker 或 podman 环境。xrepo 自身镜像需通过离线途径导入：

```bash
# 方式一：在有网环境构建并导出
docker build -f deploy/Dockerfile -t xrepo/xrepo:1.0.0 .
docker save xrepo/xrepo:1.0.0 -o xrepo-image.tar

# 内网机器导入
docker load -i xrepo-image.tar
```

### 3.2 部署

```bash
cd deploy/compose
# 修改 docker-compose.yaml 中的 JWT_SECRET 与 ADMIN_PASSWORD
docker compose up -d
docker compose logs -f xrepo
```

### 3.3 数据持久化

数据卷 `xrepo-data` 挂载到容器内 `/var/lib/xrepo`。生产环境建议改用绑定挂载到独立磁盘：

```yaml
volumes:
  - /data/xrepo:/var/lib/xrepo
```

### 3.4 自举说明

xrepo 是镜像仓库，运行在容器里属于自举场景。建议：

1. 首次部署用 tar 导入自身镜像（如上）；
2. 之后 xrepo 可以把自身镜像推送给自己，作为内网分发源：

```bash
docker tag xrepo/xrepo:1.0.0 <xrepo-host>:9090/library/xrepo:1.0.0
docker push <xrepo-host>:9090/library/xrepo:1.0.0
```

---

## 四、形态 C：Helm Chart

### 4.1 导入镜像到集群节点

K8s 无法从外部 tar 直接拉取镜像，需在每个节点导入：

```bash
# containerd 场景（K8s 1.24+ 默认）
ctr -n k8s.io images import xrepo-image.tar

# docker 场景（旧版集群）
docker load -i xrepo-image.tar
```

### 4.2 安装

```bash
helm install xrepo deploy/helm/xrepo \
  -n xrepo --create-namespace \
  --set auth.jwtSecret=$(openssl rand -hex 48) \
  --set auth.adminPassword='YourStrongPassword' \
  --set registryHost=registry.example.com \
  --set persistence.storageClass=local-path \
  --set persistence.size=200Gi
```

### 4.3 国产 CPU 节点绑定

```bash
# 鲲鹏 / 飞腾（arm64）
helm install xrepo deploy/helm/xrepo -n xrepo --create-namespace \
  --set auth.jwtSecret=... --set auth.adminPassword=... \
  --set nodeSelector."kubernetes\.io/arch"=arm64

# 海光 / 兆芯（amd64）
--set nodeSelector."kubernetes\.io/arch"=amd64
```

### 4.4 存储要求

| 场景 | accessMode | 说明 |
| --- | --- | --- |
| 单副本（推荐） | ReadWriteOnce | 本地盘或块存储均可 |
| 多副本 | ReadWriteMany | 需 NFS / CephFS 等共享存储；当前 SQLite 元数据不支持多副本并发写，**不建议** |

`strategy.type` 已固定为 `Recreate`，避免滚动更新时两个 Pod 争抢 RWO 卷。

### 4.5 对外暴露

**内网 NodePort**：

```bash
--set service.type=NodePort --set service.nodePort=30090
```

**Ingress**：

```bash
--set ingress.enabled=true \
  --set ingress.className=nginx \
  --set ingress.hosts[0].host=registry.example.com \
  --set ingress.hosts[0].paths[0].path=/ \
  --set ingress.hosts[0].paths[0].pathType=Prefix
```

**Ingress 必须放宽的限制**：

| 注解 | 建议值 | 原因 |
| --- | --- | --- |
| `proxy-body-size` | `0`（不限） | 大镜像层上传 |
| `proxy-read-timeout` | `1800` | 大层下载耗时 |
| `proxy-send-timeout` | `1800` | 大层上传耗时 |

模板已预置上述注解，自定义 Ingress 时务必同步。

### 4.6 客户端接入

K8s 节点 / 开发机需要信任仓库：

```bash
# containerd 配置（/etc/containerd/config.toml）
[plugins."io.containerd.grpc.v1.cri".registry.configs."registry.example.com".tls]
  insecure_skip_verify = true

# 或在每个节点配置 hosts
# /etc/hosts
10.0.0.10 registry.example.com
```

---

## 五、形态 D：deb / rpm 系统包

### 5.1 构建

```bash
# 安装 nfpm
go install github.com/goreleaser/nfpm/v2/cmd/nfpm@latest

# 先编译二进制
./scripts/build.sh linux

# 打 deb（麒麟 / 统信 / Ubuntu）
ARCH=amd64 VERSION=1.0.0 nfpm package -f deploy/nfpm/nfpm.yaml -p deb -t dist/

# 打 rpm（openEuler / CentOS / 龙蜥）
ARCH=amd64 VERSION=1.0.0 nfpm package -f deploy/nfpm/nfpm.yaml -p rpm -t dist/
```

### 5.2 安装

```bash
# Debian 系
sudo dpkg -i xrepo_1.0.0_amd64.deb

# RPM 系
sudo rpm -ivh xrepo-1.0.0.x86_64.rpm
# 或
sudo dnf install ./xrepo-1.0.0.x86_64.rpm
```

包管理器会自动：

1. 创建 `xrepo` 系统用户与组；
2. 安装二进制、systemd 单元、Web 控制台、文档；
3. 生成配置文件并写入随机密钥；
4. `enable` 服务但**不自动启动**（避免未改密码就暴露）。

### 5.3 启动与配置

```bash
sudo vi /etc/xrepo/config.yaml        # 修改 adminPassword 与 registryHost
sudo systemctl start xrepo
sudo systemctl status xrepo
```

### 5.4 卸载

```bash
sudo dpkg -r xrepo      # 或 sudo rpm -e xrepo
```

卸载**保留** `/var/lib/xrepo`（镜像数据）与 `/etc/xrepo`（含密钥的配置）。
彻底清理需手工执行：

```bash
sudo rm -rf /var/lib/xrepo /etc/xrepo
sudo userdel xrepo
```

---

## 六、通用运维

### 6.1 首次上线检查清单

- [ ] `auth.jwtSecret` 已替换为随机值（非示例值）
- [ ] `auth.adminPassword` 已改为强密码
- [ ] `server.registryHost` 为实际内网地址
- [ ] `storage.rootDir` 指向独立数据盘
- [ ] 数据目录有足够空间（按镜像总量 1.5 倍预估）
- [ ] `allowAnonymousPull` 按安全要求设置（内网建议 `false`）
- [ ] `task.gcDryRun` 首周设为 `true`，观察预演结果
- [ ] 已配置日志采集（journald 或 JSON 文件）
- [ ] 已配置数据备份

### 6.2 备份

需要备份的内容：

| 路径 | 内容 | 备份方式 |
| --- | --- | --- |
| `/var/lib/xrepo/xrepo.db` | 元数据（用户、仓库、标签） | 停机复制，或用 `sqlite3 .backup` |
| `/var/lib/xrepo/storage/blobs` | 镜像层本体 | rsync / 快照 |
| `/etc/xrepo/config.yaml` | 配置与密钥 | 加密保管 |

推荐做法：**先备份 DB，再备份 blobs**。恢复时先恢复 blobs 再恢复 DB，可避免标签指向缺失的数据块。

```bash
# 热备份数据库（SQLite 在线备份，不阻塞读）
sqlite3 /var/lib/xrepo/xrepo.db ".backup '/backup/xrepo-$(date +%F).db'"

# 增量同步镜像数据
rsync -a --delete /var/lib/xrepo/storage/blobs/ /backup/blobs/
```

### 6.3 容量管理

```bash
# 查看当前占用
curl -s -H "Authorization: Bearer $TOKEN" http://127.0.0.1:9090/api/v1/storage/stats

# 预演可回收空间
xrepo gc --dry-run

# 执行回收
xrepo gc --dry-run=false
```

**GC 注意事项**：

- GC 会删除「不被任何标签引用」的数据块。删除标签后请保留一段窗口（默认 24 小时）再回收，避免误删正在推送的层；
- GC 与推送可并发，但不要在 GC 期间删除大仓库后立即重推（可能出现短暂 404），建议错峰；
- 首次上线建议 `task.gcDryRun: true` 观察一周。

### 6.4 日志

```bash
# systemd 部署
journalctl -u xrepo -f
journalctl -u xrepo --since "1 hour ago" | grep -i error

# 按请求追踪号定位（前端报错时用户可提供 requestId）
journalctl -u xrepo | grep cd064d3e91554c36b6fd9d3eba42c1fa
```

日志为 JSON 格式（`log.format: json`），字段包括 `method`、`path`、`status`、`durationMs`、`clientIp`、`requestId`、`username`。

### 6.5 常见问题

| 现象 | 原因 | 处理 |
| --- | --- | --- |
| 启动报 `jwtSecret 不能为空` | 未配置签名密钥 | 设置 `auth.jwtSecret` 或让安装脚本生成 |
| 启动报 `unable to open database file` | 数据目录不存在或无权限 | 确认 `/var/lib/xrepo` 存在且属主为 `xrepo` |
| `docker push` 报 401 | 未登录或令牌无 push 权限 | `docker login`；确认账号角色为 developer 及以上 |
| `docker push` 报 `MANIFEST_BLOB_UNKNOWN` | 层未上传完整 | 检查网络中断；重试推送 |
| 导入报「归档包含不安全路径」 | 归档含 `..` 或符号链接 | 归档来源不可信，需重新制作 |
| 导入报「非分发层」 | 镜像含 Windows 基础层或外国层 | 离线环境无法导入，需在有网环境重新打包 |
| 导出 `docker-archive` 报错 | 镜像为多架构索引 | 改用 `--format oci-layout` |
| 磁盘增长快 | 旧标签未清理 | 删除无用标签后执行 GC |
| GC 后镜像拉取 404 | 标签被删且数据块已回收 | 重新导入镜像 |

### 6.6 安全加固建议

1. **前置 HTTPS**：xrepo 本身监听 HTTP，生产环境应由 Nginx 终结 TLS；
2. **关闭匿名拉取**：`allowAnonymousPull: false`；
3. **最小权限账号**：CI 使用 `developer`，只读消费方使用 `reader`；
4. **配置文件权限**：`/etc/xrepo/config.yaml` 保持 `0640`，属主 `root:xrepo`；
5. **定期轮换密钥**：修改 `jwtSecret` 会使全部令牌失效，建议配合维护窗口；
6. **审计留存**：审计日志默认不自动清理，按等保要求留存 6 个月以上，可定期导出归档。

### 6.7 Nginx 反向代理示例

```nginx
server {
    listen 443 ssl;
    server_name registry.example.com;

    ssl_certificate     /etc/nginx/ssl/registry.crt;
    ssl_certificate_key /etc/nginx/ssl/registry.key;

    # 大镜像上传必须放宽，否则会 413
    client_max_body_size 0;
    proxy_read_timeout   1800s;
    proxy_send_timeout   1800s;

    location / {
        proxy_pass http://127.0.0.1:9090;
        proxy_set_header Host              $host;
        proxy_set_header X-Real-IP         $remote_addr;
        proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        # 流式传输，避免大层缓冲到磁盘
        proxy_request_buffering off;
        proxy_buffering         off;
    }
}
```

配置后需同步修改：

- `config.yaml` 的 `server.trustedProxies` 加入代理地址（用于正确记录客户端 IP）；
- `server.registryHost` 改为 `registry.example.com`（不要带端口）。
