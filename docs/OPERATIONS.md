# xrepo 操作手册

面向运维与使用者的日常操作手册：安装、启动、镜像、容器、维护、排障。

---

## 一、安装

### 1.1 macOS（桌面软件）

```bash
# 方式一：双击 DMG 安装
#   1. 打开 dist/desktop/xrepo-desktop-<版本>-universal.dmg
#   2. 把「xrepo-desktop」拖到 Applications
#   3. 首次打开：右键 → 打开 → 再点「打开」（系统会拦未签名应用，仅一次）

# 方式二：命令行
hdiutil attach xrepo-desktop-*.dmg
cp -R "/Volumes/xrepo 镜像仓库/xrepo-desktop.app" /Applications/
hdiutil detach "/Volumes/xrepo 镜像仓库"
open /Applications/xrepo-desktop.app
```

安装后**无登录页**，直接进入主界面（本机模式自动以管理员身份工作）。

### 1.2 Linux（服务器）

```bash
# 离线安装包
tar -xzf xrepo-offline-<arch>.tar.gz && cd xrepo-offline-<arch>
sudo ./offline-install.sh

# 或系统包
sudo dpkg -i xrepo_<版本>_<arch>.deb     # 麒麟/统信/Debian
sudo rpm -ivh xrepo-<版本>.<arch>.rpm    # openEuler/CentOS
```

安装后服务自动注册（不自动启动）：

```bash
sudo vi /etc/xrepo/config.yaml    # 改 adminPassword 与 registryHost
sudo systemctl start xrepo
sudo systemctl status xrepo
```

### 1.3 首次启动自检

```bash
xrepo doctor        # 检查服务、存储、运行时能力
xrepo status        # 概览
```

---

## 二、镜像操作

### 2.1 导入镜像（从 docker save 产物）

```bash
# 基本导入（自动识别 docker save 与 OCI Layout 两种格式）
xrepo import -f nginx.tar

# 指定仓库名与标签
xrepo import -f nginx.tar -r library/nginx -t 1.25

# 覆盖已有标签
xrepo import -f nginx.tar -r library/nginx -t 1.25 --overwrite
```

### 2.2 查看镜像

```bash
xrepo ls                      # 仓库列表
xrepo ls library/nginx        # 某仓库的标签列表
xrepo inspect library/nginx   # 详情 + 常用命令提示
```

### 2.3 导出镜像

```bash
# 导出为 docker load 兼容格式（给离线机器用 docker load 导入）
xrepo export library/nginx:1.25 -f nginx.tar --format docker-archive

# 导出为 OCI Layout（给 skopeo/containerd 用）
xrepo export library/nginx:1.25 -f nginx.oci.tar --format oci-layout
```

### 2.4 删除

```bash
xrepo rm library/nginx:1.25 --force   # 删标签
xrepo rm library/nginx --force        # 删整个仓库
```

---

## 三、容器操作

容器能力按 `runtime.driver` 分三种后端，**操作命令完全相同**：

| 驱动 | 平台 | 依赖 |
| --- | --- | --- |
| `docker` | 任意 | 宿主机装并启动 Docker/Podman |
| `native` | **Linux** | 无外部依赖（自研引擎：namespaces + cgroups + overlayfs） |
| `vm` | **macOS** | 无外部依赖（内嵌 Linux 虚拟机，Virtualization.framework） |

### 3.1 配置驱动

```yaml
# /etc/xrepo/config.yaml（Linux 推荐 native，无需装 Docker）
runtime:
  driver: native
```

```yaml
# macOS 桌面版（应用内自动配置）
runtime:
  driver: vm
```

### 3.2 部署与生命周期

```bash
# 部署：端口映射 + 资源限制
xrepo container run library/nginx:1.25 \
  --name web-01 \
  --port 8080:80 \
  --cpu 2 --memory 1024 --disk 2048 --pids 200

# 生命周期
xrepo container ls
xrepo container inspect web-01
xrepo container logs web-01 -f
xrepo container stats web-01
xrepo container stop web-01
xrepo container start web-01
xrepo container restart web-01
xrepo container pause web-01 / unpause web-01
xrepo container rm web-01 --force
```

### 3.3 资源限制说明

| 选项 | 语义 | 底层实现 |
| --- | --- | --- |
| `--cpu 1.5` | 1.5 核 | cgroup v2 `cpu.max`（quota/period） |
| `--memory 1024` | 512MB 上限 | `memory.max`（同时 `memory.swap.max=0` 禁 swap） |
| `--pids 200` | 最多 200 进程 | `pids.max`（防 fork 炸弹） |
| `--disk 2048` | 可写层 2GB | 需文件系统配额支持（见下方） |

**磁盘限制的适用范围**：

- `docker` 驱动：需 overlay2 + xfs(pquota) 或 devicemapper；
- `native`/`vm` 驱动：暂未实现，设置会明确报错（不留静默失效）。

### 3.4 native / vm 驱动的行为差异（与 Docker 的一致与差异）

| 能力 | Docker | native | vm |
| --- | --- | --- | --- |
| 运行 Linux 镜像 | 是 | 是 | 是（在 VM 内） |
| CPU/内存/PID 限制 | 是 | 是（cgroups v2/v1 自动适配） | 是（VM 内 cgroups） |
| 日志/统计 | 是 | 是（/proc + 日志文件） | 是（VM 内采集） |
| 端口映射 | 是 | host 模式：容器直接绑定宿主端口 | 容器绑定 VM 端口，宿主机经 VM IP 访问 |
| 数据卷挂载 | 是 | 未实现 | 未实现 |
| 容器持久化 | 是 | 是（重启服务不丢） | 暂无（VM 为临时态，重启丢失；镜像在宿主仓库保留） |
| 需要 root | 是 | 是（pivot_root/mount 需要） | 否（VM 内自持 root） |

---

## 四、macOS 容器能力（内嵌虚拟机）

### 4.1 原理

macOS 内核不是 Linux，无法原生跑 Linux 容器。Docker Desktop 的做法是
**在 Mac 上启动一个 Linux 虚拟机，虚拟机里跑容器引擎**。xrepo 按同样方式实现：

```
macOS 宿主机                        Linux 虚拟机（Alpine 内核）
┌─────────────────────┐            ┌──────────────────────────┐
│ xrepo（仓库 + API）  │◄──HTTP───►│ xrepo 引擎（同一套代码）   │
│ Virtualization.     │ virtio-   │ namespaces/cgroups/      │
│ framework 启动 VM   │ vsock 直连 │ overlayfs 运行容器        │
└─────────────────────┘            └──────────────────────────┘
```

要点：

- VM 用 **Apple Virtualization.framework** 启动（与 Docker Desktop 同框架）；
- VM 内运行的是**与宿主机同一套代码**编译的 Linux 版 xrepo；
- 宿主机与 VM 的主通道是 **virtio-vsock**（虚拟机监控器直连，不经 IP/DHCP，
  任何 macOS 版本可用；macOS 26 起 vmnet NAT 已不再提供宿主侧组网）；
- 镜像从宿主机仓库通过该通道导入 VM，无需 Docker。

### 4.2 首次使用

```bash
# 1. 配置驱动（桌面版默认已配好；CLI 版需手动）
xrepo serve --config config.yaml   # runtime.driver: vm

# 2. 首次部署容器时自动准备资产（约 60MB，下载一次缓存）
xrepo container run library/nginx:1.25 --name web --port 8080:80
# 输出会显示下载进度：下载 Linux 内核 → 下载 busybox → 打包 initramfs
# 冷启动约 10~30 秒（VM 启动 + 引擎就绪），之后复用

# 3. 访问容器
# 容器端口绑定在 VM 内，宿主机经 VM 的 IP 访问（VM 有 IP 时）
xrepo container inspect web   # 查看端口映射
```

### 4.3 资产管理

| 资产 | 大小 | 位置 |
| --- | --- | --- |
| Linux 内核 | ~10MB | `~/Library/Application Support/xrepo-desktop/vm/vmlinuz-virt` |
| busybox | ~1MB | 同目录 `busybox.static` |
| 引擎二进制 | ~13MB | 同目录 `xrepo-agent` |
| initramfs | ~15MB | 同目录 `initramfs.cpio.gz` |

内网无法下载时，可预先下载放到资产目录：

```bash
curl -O https://dl-cdn.alpinelinux.org/alpine/v3.19/releases/aarch64/netboot/vmlinuz-virt
curl -O https://dl-cdn.alpinelinux.org/alpine/v3.19/main/aarch64/busybox-static-1.36.1-r21.apk
# busybox.static 需从 apk 解包：tar -xzf busybox-static-*.apk --strip=2 sbin/busybox.static 2>/dev/null 或解压 data.tar
```

---

## 五、日常维护

### 5.1 状态巡检

```bash
xrepo status    # 服务健康 + 版本 + 容量
xrepo doctor    # 深度自检（运行时、cgroup、存储驱动）
xrepo audit --action image.push --page-size 10   # 近期导入
```

### 5.2 磁盘维护

```bash
xrepo gc --dry-run        # 预演：看能回收多少
xrepo gc --dry-run=false  # 执行回收
xrepo audit --keyword gc  # 查回收历史
```

### 5.3 备份

需要备份的内容：

| 路径 | 内容 |
| --- | --- |
| Linux：`/var/lib/xrepo/xrepo.db` / macOS：`~/Library/Application Support/xrepo-desktop/data/xrepo.db` | 元数据 |
| 同级 `storage/blobs/` | 镜像层 |
| Linux：`/etc/xrepo/config.yaml` | 配置与密钥 |

```bash
# 热备份数据库
sqlite3 /var/lib/xrepo/xrepo.db ".backup '/backup/xrepo-$(date +%F).db'"
# 同步镜像层
rsync -a /var/lib/xrepo/storage/blobs/ /backup/blobs/
```

### 5.4 日志

```bash
journalctl -u xrepo -f                      # Linux 服务
tail -f ~/Library/Application\ Support/xrepo-desktop/vm/console.log   # macOS VM 串口
```

---

## 六、故障排查

| 现象 | 原因 | 处理 |
| --- | --- | --- |
| `未登录` | 服务端未开免登录 | CLI 版执行 `xrepo login`；桌面版检查 `localNoAuth` |
| `容器功能未启用` | driver=none | 配置改为 docker/native/vm 并重启 |
| `宿主机不支持限制容器磁盘` | 存储驱动无配额 | `--disk 0` 或换 overlay2+xfs |
| `镜像不存在` | 未导入 | 先 `xrepo import` |
| macOS 容器页显示「未启用」 | 桌面版不含容器引擎 | 正常行为；通过 CLI 连接 Linux 上的 xrepo 使用容器 |
| macOS 首次下载资产慢 | 外网受限 | 预下载资产（见 4.3） |
| `overlayfs 挂载失败，降级为逐层复制` | 容器内嵌套/老内核 | 正常降级，功能不受影响，仅磁盘占用增加 |
| `找不到 Linux 版 xrepo 二进制` | 桌面包未带 agent | `./scripts/build.sh linux` 后重打包，或设 `XREPO_LINUX_BIN` |

---

## 七、安全基线

1. 桌面版只监听 `127.0.0.1`，不暴露局域网；
2. 服务器版 `allowAnonymousPull` 保持 false；
3. 配置文件（含签名密钥）权限 0640；
4. 审计日志默认永久保留，按等保要求定期导出；
5. 签名密钥轮换会使所有令牌失效，安排维护窗口。
