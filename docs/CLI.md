# xrepo 命令行手册与测试

## 一、命令清单

共 25 个命令入口，按用途分组。

### 服务端

| 命令 | 作用 |
| --- | --- |
| `xrepo serve` | 启动镜像仓库服务 |
| `xrepo token` | 签发 Registry 访问令牌（脚本/CI 用） |

### 镜像搬运

| 命令 | 作用 |
| --- | --- |
| `xrepo import` | 导入 docker save / OCI Layout 归档 |
| `xrepo export` | 导出镜像（`-f` 落本地，不带则落服务端） |
| `xrepo push` / `pull` | 推送 / 拉取语义别名 |
| `xrepo ls` | 查看仓库与标签 |
| `xrepo inspect` | 查看仓库详情与常用命令 |
| `xrepo rm` | 删除仓库或标签 |
| `xrepo task` | 导入任务管理（`list` / `get` / `watch`） |
| `xrepo archive` | 查看服务端归档目录 |

### 容器

| 命令 | 作用 |
| --- | --- |
| `xrepo container run` | 部署容器（CPU/内存/磁盘/端口限制） |
| `xrepo container ls` | 容器列表 |
| `xrepo container inspect` | 容器详情 |
| `xrepo container logs` | 日志（`-f` 跟踪） |
| `xrepo container stats` | 资源占用 |
| `xrepo container start/stop/restart/pause/unpause/rm` | 生命周期 |

### 仓库与用户

| 命令 | 作用 |
| --- | --- |
| `xrepo repo create/update/inspect` | 仓库管理 |
| `xrepo user create/list/passwd/enable/disable/delete` | 用户管理 |

### 运维与账号

| 命令 | 作用 |
| --- | --- |
| `xrepo status` | 服务端状态概览 |
| `xrepo doctor` | 环境自检 |
| `xrepo gc` | 垃圾回收（默认预演） |
| `xrepo audit` | 审计日志 |
| `xrepo login` / `logout` / `config` | 客户端凭证 |
| `xrepo whoami` | 当前身份 |
| `xrepo passwd` | 修改密码 |
| `xrepo version` / `help` | 版本与帮助 |

## 二、通用选项

所有命令支持：

| 选项 | 说明 |
| --- | --- |
| `--server` | 服务端地址，默认读取凭证文件中的当前服务端 |
| `--username` / `--password` | 显式登录凭证 |
| `--config` | 客户端配置文件路径，默认 `~/.xrepo/config.json` |
| `-o json` | 输出机器可读 JSON（查询类命令） |

**参数顺序无关**：`xrepo export library/nginx:v1 -f out.tar` 与
`xrepo export -f out.tar library/nginx:v1` 都可正常执行（脚本内部会重排参数）。

**退出码**：`0` 成功、`1` 执行失败、`2` 用法错误。

## 三、测试

### 3.1 自动化测试

```bash
# 启动服务端与运行时后执行
./scripts/test-cli.sh

# 指定地址
SERVER=http://10.0.0.10:9090 ./scripts/test-cli.sh
```

脚本覆盖 **116 个用例**，每个命令都测正常路径与错误路径：

| 分组 | 用例数 | 内容 |
| --- | --- | --- |
| 环境准备 | 3 | 二进制、服务端、运行时可达性 |
| 基础命令 | 4 | version / help / 无参数 / 未知命令 |
| 客户端配置 | 10 | login 成功/失败、config、whoami、status、doctor |
| 仓库管理 | 15 | create 各类非法名、update、inspect、ls 过滤 |
| 镜像导入 | 8 | docker/OCI 两种格式、幂等、非法文件 |
| 导出与查询 | 10 | 本地导出、服务端导出、归档列表、不存在镜像 |
| 异步任务 | 7 | 提交、列表、过滤、详情、跟踪 |
| 容器 | 24 | 部署、资源限制显示、日志、统计、启停、参数校验 |
| 用户管理 | 13 | 创建、重名、弱密码、非法角色、启停、改密、删除 |
| 审计与运维 | 12 | 各类审计过滤、GC 预演、令牌签发 |
| 删除与登出 | 6 | 标签/仓库删除、重复删除、登出 |

### 3.2 关键测试点

**错误分支同等重要**。以下都是真实拦截到的缺陷：

| 缺陷 | 表现 | 修复 |
| --- | --- | --- |
| 导出不存在的镜像 | 返回 `200` + 0 字节文件，误以为成功 | 改为写响应头前预检，返回 `404` |
| 导入不写审计 | 审计日志中查不到 `image.push` | 注入审计依赖并逐镜像记录 |
| 导出不写审计 | 无 `image.export` 记录 | 同上 |

### 3.3 手动验证要点

自动化覆盖不到的，建议人工确认：

```bash
# 1. 大文件导入（>1GB）观察进度与内存
xrepo import -f large-image.tar

# 2. 参数顺序两种写法
xrepo export library/nginx:v1 -f a.tar
xrepo export -f b.tar library/nginx:v1

# 3. 中文与特殊字符容器名（应被拒绝）
xrepo container run library/nginx:1.25 --name 测试容器

# 4. 磁盘配额不支持的宿主
xrepo container run library/nginx:1.25 --name q --disk 1024
# 应提示改用 xrepo --disk 0 或换 overlay2+xfs

# 5. 中断恢复：导入大文件时 Ctrl+C，再重新导入
```

## 四、常见错误

| 报错 | 原因 | 处理 |
| --- | --- | --- |
| `未登录，请先执行 xrepo login` | 无凭证且服务端未开免登录 | `xrepo login --server ...` |
| `自动登录失败（凭证可能已失效）` | 密码改过或账号被禁 | 重新 `login` |
| `容器功能未启用` | `runtime.driver=none` | 配置改为 `docker` 并重启 |
| `宿主机不支持限制容器磁盘` | 存储驱动无配额能力 | `--disk 0` 或改 overlay2+xfs |
| `本仓库中不存在镜像 X:Y` | 未导入就部署 | 先 `xrepo import` |
| `容器名 X 已被占用` | 同名容器存在 | 换名或先 `container rm` |
