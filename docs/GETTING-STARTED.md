# xrepo 安装与使用手册

xrepo 是一个**不依赖 Docker** 的容器镜像仓库与容器运行平台。单个二进制文件即可提供：

- 镜像仓库（导入 / 导出 / 分发 / 搜索）
- 容器运行（自研引擎，对标 Docker 的 namespaces + cgroups + overlayfs）
- 命令行工具（对标 Docker CLI 全部常用命令）
- 桌面软件（macOS，双击即用）

---

## 一、安装

### 1.1 获取安装包

| 平台 | 文件 | 说明 |
| --- | --- | --- |
| macOS Apple Silicon | `xrepo-desktop-*.dmg` | 含桌面软件 + CLI |
| macOS Intel | 同上（universal 二进制） | |
| Linux amd64 | `xrepo-offline-amd64.tar.gz` | 含二进制 + systemd + CLI |
| Linux arm64 | `xrepo-offline-arm64.tar.gz` | 含二进制 + systemd + CLI |

### 1.2 macOS 安装（3 步）

```bash
# 第 1 步：安装 CLI
mkdir -p ~/.local/bin
cp xrepo-cli ~/.local/bin/xrepo
chmod +x ~/.local/bin/xrepo
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.zshrc
source ~/.zshrc

# 第 2 步：安装桌面软件（可选，也可以只用 CLI）
#   双击 DMG → 拖拽 xrepo-desktop.app 到 Applications

# 第 3 步：验证
xrepo version
# 输出: xrepo 1.0.0 (...)
```

> macOS 首次打开桌面软件可能被系统拦截：右键 → 打开 → 再点「打开」。

### 1.3 Linux 安装（服务器）

```bash
# 离线安装包（推荐）
tar -xzf xrepo-offline-<arch>.tar.gz
cd xrepo-offline-<arch>
sudo ./offline-install.sh

# 或直接安装二进制
sudo cp xrepo-linux-<arch> /usr/local/bin/xrepo
sudo chmod +x /usr/local/bin/xrepo

# 验证
xrepo version
```

### 1.4 启动服务

```bash
# 方式一：前台启动（测试用）
xrepo serve --config config.yaml

# 方式二：systemd（Linux 生产环境）
sudo systemctl start xrepo
sudo systemctl enable xrepo

# 方式三：桌面软件（macOS，双击即用）
open /Applications/xrepo-desktop.app
```

服务启动后：
- 管理界面：http://127.0.0.1:9090（桌面软件自动打开窗口）
- Registry API：http://127.0.0.1:9090/v2/
- 默认管理员：admin / Xrepo@123456（**首次使用请立即修改**）

---

## 二、快速上手（5 分钟）

```bash
# 1. 登录
xrepo login --server http://127.0.0.1:9090 --username admin --password 'Xrepo@123456'

# 2. 导入镜像（从 docker save 产物）
xrepo import -f nginx.tar -r library/nginx -t 1.25

# 3. 查看镜像
xrepo images
xrepo ls library/nginx

# 4. 导出镜像（可在其他机器 docker load）
xrepo export library/nginx:1.25 -f nginx-out.tar --format docker-archive

# 5. 搜索
xrepo search nginx
```

---

## 三、命令参考

### 3.1 镜像操作

| 命令 | 说明 | 示例 |
| --- | --- | --- |
| `xrepo import` | 导入归档 | `xrepo import -f image.tar -r library/nginx -t 1.25` |
| `xrepo export` | 导出镜像 | `xrepo export library/nginx:1.25 -f out.tar --format docker-archive` |
| `xrepo images` | 列出全部镜像 | `xrepo images` |
| `xrepo ls` | 查看仓库/标签 | `xrepo ls` 或 `xrepo ls library/nginx` |
| `xrepo search` | 搜索镜像 | `xrepo search nginx` |
| `xrepo inspect` | 仓库详情 | `xrepo inspect library/nginx` |
| `xrepo tag` | 添加标签 | `xrepo tag library/nginx:1.25 library/nginx:latest` |
| `xrepo rmi` | 删除镜像标签 | `xrepo rmi library/nginx:1.25` |
| `xrepo push` | 推送归档到仓库 | `xrepo push -f image.tar -r library/nginx -t 1.25` |
| `xrepo pull` | 拉取镜像到本地 | `xrepo pull library/nginx:1.25 -f out.tar` |
| `xrepo rm` | 删除仓库或标签 | `xrepo rm library/nginx:1.25 --force` |

### 3.2 容器操作

| 命令 | 说明 | 示例 |
| --- | --- | --- |
| `xrepo container run` | 部署并启动容器 | 见下方完整示例 |
| `xrepo container ls` | 查看容器列表 | `xrepo container ls --state running` |
| `xrepo container inspect` | 查看容器详情 | `xrepo container inspect web-01` |
| `xrepo container logs` | 查看日志 | `xrepo container logs web-01 -f` |
| `xrepo container stats` | 资源占用 | `xrepo container stats web-01` |
| `xrepo container start` | 启动 | `xrepo container start web-01` |
| `xrepo container stop` | 停止 | `xrepo container stop web-01` |
| `xcontainer restart` | 重启 | `xrepo container restart web-01` |
| `xrepo container pause` | 暂停 | `xrepo container pause web-01` |
| `xrepo container unpause` | 恢复 | `xrepo container unpause web-01` |
| `xrepo container rm` | 删除 | `xrepo container rm web-01 --force` |

**部署容器完整示例**：

```bash
xrepo container run library/nginx:1.25 \
  --name web-01 \
  --port 8080:80 \
  --port 8443:443 \
  --cpu 2 \
  --memory 1024 \
  --disk 2048 \
  --pids 200 \
  --env TZ=Asia/Shanghai \
  --env NGINX_PORT=80 \
  --volume /data/html:/usr/share/nginx/html \
  --restart unless-stopped
```

### 3.3 系统运维

| 命令 | 说明 | 示例 |
| --- | --- | --- |
| `xrepo status` | 服务概览 | `xrepo status` |
| `xrepo doctor` | 环境自检 | `xrepo doctor` |
| `xrepo system df` | 磁盘占用 | `xrepo system df` |
| `xrepo gc` | 垃圾回收 | `xrepo gc`（预演）/ `xrepo gc --dry-run=false`（执行） |
| `xrepo audit` | 审计日志 | `xrepo audit --action image.push` |
| `xrepo user` | 用户管理 | `xrepo user create --username dev --password xxx --role developer` |

### 3.4 客户端配置

| 命令 | 说明 |
| --- | --- |
| `xrepo login` | 登录并保存凭证 |
| `xrepo logout` | 清除凭证 |
| `xrepo config` | 查看当前配置 |
| `xrepo whoami` | 当前身份 |
| `xrepo passwd` | 修改密码 |

---

## 四、官方镜像仓库

xrepo 内置 **library** 命名空间作为官方镜像仓库（对标 Docker Hub 的 library）。
首次启动自动创建，公开可见。

### 4.1 导入官方镜像

```bash
# 从 docker save 产物导入
docker pull alpine:3.19
docker save alpine:3.19 -o alpine.tar
xrepo import -f alpine.tar -r library/alpine -t 3.19

# 从 OCI Layout 导入
skopeo copy docker://alpine:3.19 oci:/tmp/alpine-oci
tar -cf alpine-oci.tar -C /tmp/alpine-oci .
xrepo import -f alpine-oci.tar -r library/alpine -t 3.19
```

### 4.2 常用基础镜像导入参考

```bash
# 以下命令在有网的机器上执行，导出后拷贝到内网
for image in alpine:3.19 nginx:1.25 redis:7.2 mysql:8.0 node:20 python:3.12; do
  docker pull "$image"
  docker save "$image" -o "$(echo $image | tr ':/' '__').tar"
done
# 拷贝到内网后批量导入
for f in *.tar; do
  xrepo import -f "$f" --overwrite
done
```

### 4.3 从 xrepo 拉取（标准 Registry 协议）

xrepo 实现了 OCI Distribution Spec，任何标准容器工具都能直接拉取：

```bash
# Docker / Podman / containerd
docker login <xrepo-host>:9090
docker pull <xrepo-host>:9090/library/nginx:1.25

# skopeo（无需 Docker）
skopeo copy --tls-verify=false \
  docker://<xrepo-host>:9090/library/nginx:1.25 \
  dir:/tmp/nginx
```

---

## 五、容器运行时

### 5.1 自研引擎（native 驱动，Linux）

```yaml
# /etc/xrepo/config.yaml
runtime:
  driver: native
```

自研引擎使用 Linux 内核的 namespaces + cgroups + overlayfs 运行容器，
**无需安装 Docker**。前置条件：

- root 权限（或 CAP_SYS_ADMIN）
- 内核 3.18+（overlayfs）、4.x+（cgroup v2）
- 镜像中的可执行文件需能独立运行（静态编译或镜像含完整依赖）

### 5.2 Docker 驱动

```yaml
runtime:
  driver: docker
```

如已安装 Docker Desktop 或 Docker Engine，可通过 Engine API 运行容器。

### 5.3 环境自检

```bash
xrepo doctor
```

输出示例：

```
服务端：
  [通过] 服务连通性            健康检查通过
  [通过] 磁盘空间             112 GB 可用

容器运行时：
  [通过] 运行时连接            Docker/Podman 24.0.7
  [通过] 宿主环境             Kylin V10 aarch64，CPU 8 核
  [通过] cgroup              v2（systemd）
  [通过] 存储驱动             overlay2（后端 xfs），支持容器磁盘限制
```

---

## 六、macOS 使用

macOS 桌面软件内置了完整的镜像仓库功能。容器运行需要以下方式之一：

### 6.1 连接 Linux 服务器（推荐）

```bash
# 在 Linux 服务器上启动 xrepo（native 驱动）
# 然后在 Mac 上远程操作
xrepo login --server http://<Linux-IP>:9090
xrepo container run library/nginx:1.25 --name web --port 8080:80
```

### 6.2 使用 Docker（如果已安装）

```bash
# Mac 上安装 Docker Desktop 后
xrepo import -f nginx.tar -r library/nginx -t 1.25
xrepo container run library/nginx:1.25 --name web --port 8080:80
# 容器通过 Docker Desktop 的 Linux 虚拟机运行
```

---

## 七、故障排查

| 现象 | 原因 | 解决 |
| --- | --- | --- |
| `command not found: xrepo` | CLI 未在 PATH 中 | 安装 CLI 或检查 PATH |
| `连接服务端失败` | 服务未启动或地址不对 | `xrepo status` 或检查端口 |
| `未登录` | 凭证缺失 | `xrepo login --server ...` |
| `镜像不存在` | 未导入 | 先 `xrepo import` |
| `容器运行时未启用` | driver=none | 改为 native（Linux）或 docker |
| `宿主机不支持限制容器磁盘` | 存储驱动无配额 | `--disk 0` 或换 overlay2+xfs |
| `容器名已被占用` | 重名 | 换名或先删除同名容器 |
| `权限不足` | 需要 root | `sudo xrepo serve` 或加 CAP_SYS_ADMIN |

---

## 八、安全基线

1. 修改默认管理员密码：`xrepo passwd --old 旧密码 --new 新密码`
2. 服务器版监听 `0.0.0.0` 时务必配置防火墙
3. 签名密钥（`jwtSecret`）不少于 32 位，定期轮换
4. 审计日志定期导出归档
5. 数据目录定期备份（`xrepo.db` + `storage/blobs/`）
