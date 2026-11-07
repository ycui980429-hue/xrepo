# xrepo 桌面版

把控制台做成**双击即用的桌面软件**：内置完整镜像仓库服务与图形界面，无需另装服务端、无需浏览器。

---

## 一、它是什么

| 形态 | 启动方式 | 适用场景 |
| --- | --- | --- |
| **桌面版**（本文） | 双击应用图标 | 单机运维、演示、离线笔记本、临时仓库 |
| CLI + Web | `xrepo serve` + 浏览器 | 服务器长期部署（systemd） |
| 容器版 | `docker compose up` | 已有容器环境 |

桌面版是**一体化应用**：一个进程同时承担服务端与界面。

```
┌─────────────────────────────────────────┐
│  xrepo-desktop（单个可执行文件）          │
│  ├─ 原生窗口（系统 WebView 渲染）         │
│  ├─ 内置 HTTP 服务（127.0.0.1:19090）     │
│  │   ├─ /api/v1/*  管理接口              │
│  │   ├─ /v2/*      OCI Registry 协议     │
│  │   └─ /           控制台页面（内嵌）     │
│  └─ SQLite + 内容寻址存储（用户目录）      │
└─────────────────────────────────────────┘
```

## 二、技术选型

| 项 | 选择 | 理由 |
| --- | --- | --- |
| 框架 | Wails v2 | 与后端同为 Go，产物单可执行文件，直接复用现有前端 |
| 渲染 | 系统 WebView | 不打包 Chromium，安装包约 20MB（Electron 需 100MB+） |
| 前端 | 复用 `web/index.html` | 只有一份界面代码，Web 版与桌面版不会分叉 |
| 服务 | 内嵌现有服务端 | 复用全部 `internal` 包，无重复实现 |
| 数据 | 用户配置目录 | 与 CLI 版隔离，互不干扰 |

**Linux 依赖**：`webkit2gtk-4.0` + `gtk3`。麒麟 V10 / 统信 UOS 通常已预装。

## 三、目录结构

```
desktop/                     独立 Go 模块（避免与主工程依赖互相污染）
├── go.mod                   replace github.com/xrepo/xrepo => ../
├── wails.json               Wails 工程配置
├── main.go                  桌面入口（窗口 + 反向代理）
└── frontend/dist/           构建时从 web/ 同步，勿手工编辑

internal/desktop/            桌面运行逻辑（可单元测试，不依赖 GUI）
├── desktop.go               设置、配置转换、端口探测
├── app.go                   内置服务生命周期
└── lock.go                  单实例锁、首启动信息

scripts/build-desktop.sh     构建脚本（含依赖检查）
deploy/nfpm/desktop.yaml     deb/rpm 打包配置
```

## 四、构建

### 4.1 一次性准备

```bash
# 安装 Wails CLI（注意用独立目录避免与项目依赖冲突）
mkdir -p /tmp/wails-install && cd /tmp/wails-install
go mod init wailsinstall
GOPROXY=https://goproxy.cn,direct go install github.com/wailsapp/wails/v2/cmd/wails@v2.10.1

# Linux 额外依赖
sudo dnf install gtk3-devel webkit2gtk3-devel   # 麒麟 / openEuler
sudo apt install libgtk-3-dev libwebkit2gtk-4.0-dev  # 统信 / Debian
```

### 4.2 构建

```bash
./scripts/build-desktop.sh --check     # 先检查依赖
./scripts/build-desktop.sh             # 构建当前平台
./scripts/build-desktop.sh --package   # 构建并打 deb/rpm（仅 Linux）
```

产物：

| 平台 | 路径 | 说明 |
| --- | --- | --- |
| macOS | `dist/desktop/xrepo-desktop.app` | 双击运行；universal 二进制 |
| Linux | `dist/desktop/xrepo-desktop-linux-<arch>` | 可执行文件 + `.desktop` 菜单项 |
| Linux 包 | `dist/desktop/xrepo-desktop_*.deb` / `.rpm` | 含菜单项与依赖声明 |

> **交叉构建说明**：Linux 桌面版与目标机的 WebKit 版本强绑定，
> 建议在目标架构机器上构建（或在对应架构的容器/虚拟机里执行）。

## 五、macOS DMG 安装包

### 5.1 构建

```bash
./scripts/build-dmg.sh                    # 构建并打包
./scripts/build-dmg.sh --no-build          # 复用已有 .app，只重新打包
./scripts/build-dmg.sh --version 1.1.0     # 指定版本号
./scripts/build-dmg.sh --sign "Developer ID Application: 你的名字 (TEAMID)"
```

产物：`dist/desktop/xrepo-desktop-<版本>-universal.dmg`

脚本自动完成：

| 步骤 | 说明 |
| --- | --- |
| 构建 .app | 调用 `build-desktop.sh`，产出 universal 二进制 |
| 校验图标 | 缺失时从 `appicon.png` 生成 `.icns` |
| 修正元数据 | Bundle ID 改为 `cn.xrepo.desktop`（Wails 默认是 `com.wails.*`） |
| 代码签名 | 可选，传 `--sign` 时执行 |
| 创建 DMG | `hdiutil` 压缩镜像，含应用 + Applications 快捷方式 + 安装说明 |
| 校验 | 验证镜像结构、挂载后内容完整性 |

### 5.2 安装

1. 双击 DMG；
2. 把 `xrepo-desktop` 拖到右侧 Applications 文件夹；
3. 从启动台或应用程序文件夹打开。

### 5.3 Gatekeeper 处理

未签名应用首次打开会被系统拦截（提示「无法验证开发者」）。二选一：

- 在应用程序文件夹中**右键点击 → 打开** → 再点「打开」；
- 打开「系统设置 → 隐私与安全性」，在底部点击「**仍要打开**」。

只需操作一次。DMG 内的「安装说明.txt」已写明这一点，可直接转发给使用者。

**内部大量分发**建议使用企业证书签名：

```bash
./scripts/build-dmg.sh --sign "Developer ID Application: 公司名 (TEAMID)"
```

### 5.4 卸载

应用拖到废纸篓，数据需手动删除：

```bash
rm -rf ~/Library/Application\ Support/xrepo-desktop
```

## 六、界面与交互设计

### 6.1 桌面软件形态

界面按原生桌面应用组织，**刻意避开网页视觉语言**：

```
┌──────────┬────────────────────────────────────┐
│ XR xrepo │ 镜像仓库  管理仓库、标签与镜像内容   │ ← 标题栏 38px
│ 镜像仓库  ├────────────────────────────────────┤
│          │ [搜索] │ 新建仓库  刷新              │ ← 工具栏 34px
│ 资源      ├────────────────────────────────────┤
│ ▤ 镜像仓库│ 仓库 2  镜像层 2  数据块 6  5.71 KB │ ← 统计条 51px
│ ▣ 容器  2 ├────────────────────────────────────┤
│ 数据      │ 仓库名      可见性 标签 占用 拉取 … │ ← 表头 26px
│ ⇅ 导入导出│ library/nginx 私有   1  2.8KB  0 …│ ← 行 24px
│ ⚙ 存储运维│ library/redis 私有   1  2.9KB  0 …│
│ 管理      │                                    │
│ ◉ 用户    │                                    │
│ ☰ 审计日志│                                    │
│ ● 运行时  ├────────────────────────────────────┤
└──────────┴────────────────────────────────────┘ ← 状态栏 22px
```

**与网页设计的关键差异**（这些是「看起来像软件」的实质）：

| 维度 | 网页做法 | 本设计（桌面） |
| --- | --- | --- |
| 密度 | 行高 40px+、留白宽松 | **行高 24px**、表头 26px、控件 26px |
| 层次表达 | 卡片 + 圆角 + 阴影 | **1px 分隔线** + 背景色差，**零阴影** |
| 圆角 | 6~10px | 统一 **3px** |
| 操作入口 | 页面中大按钮 | **顶部工具栏**，随视图整体替换 |
| 统计 | 四张大卡片占半屏 | **单行统计条** 51px |
| 表格操作 | 每行常驻「删除」按钮 | **悬停才显示**行内小按钮 + 右键菜单 |
| 数据呈现 | 普通字体 | 路径/摘要/端口/数值用**等宽字体**，右对齐数字 |
| 交互 | 只有点击 | 行选中、右键菜单、悬停高亮、快捷键 |
| 文本选择 | 全页可选中 | **全局禁用**（输入框除外），模拟原生应用 |

**量化验收指标**（实测值）：

| 指标 | 实测 | 说明 |
| --- | --- | --- |
| 行高 | 24px | 接近 Finder / VS Code 密度 |
| 正文 / 表格字号 | 12px / 11px | 桌面级紧凑 |
| `app-shell` 内阴影数 | **0** | 纯分隔线层次 |
| 圆角 | 3px | 统一 |
| 布局高度合计 | 38+34+51+706+22 = 851 → 内容区自适应 | 无纵向滚动条溢出 |
| 横向溢出 | 无 | 1280 宽下 196+1084 精确分配 |
| 对比度 | 11.25 / 8.08 / 5.14 / 16.54 | 全部远超 WCAG AA(4.5) |

### 6.2 桌面交互特性

| 交互 | 说明 |
| --- | --- |
| 左侧导航分组 | 「资源 / 数据 / 管理」三组，带实时计数徽标 |
| 工具栏 | 每页操作集中于此，切换视图时整体替换（含该页搜索框） |
| 右键菜单 | 仓库行：查看标签 / 复制仓库名 / 删除；容器行：日志 / 复制 / 启停 / 删除 |
| 行内操作 | 悬停行时右侧浮出紧凑按钮，不占用常驻空间 |
| 单击行 | 仓库行→打开标签列表；容器行→打开日志 |
| 窗口标题 | 随页面切换（`容器 · xrepo 镜像仓库`） |
| `ESC` | 关闭右键菜单与当前对话框 |
| `Ctrl + 1..6` | 切换六个视图（Ctrl 而非 Cmd，避免与系统菜单冲突） |
| `Ctrl + R` | 刷新当前视图数据（拦截网页刷新） |

> **实现说明**：Wails 内嵌页会拦截部分按键组合（尤其 macOS 的 Cmd），
> 因此快捷键固定使用 Ctrl，并且在窗口内可能被宿主吞掉。
> 所有功能都有等价的鼠标入口（侧边栏 + 工具栏 + 右键菜单），快捷键仅为便利。

### 6.3 免登录设计

桌面版**没有登录页**，原因：

- 服务只监听 `127.0.0.1`，外部无法访问；
- 数据目录权限属于当前系统用户；
- 因此「能访问到服务」本身就等同于「已认证」。

实现方式：配置 `auth.localNoAuth: true` 时，鉴权中间件自动注入管理员身份。

**安全约束（已强制校验）**：开启该选项时，若监听地址不是回环地址
（`127.0.0.1` / `localhost` / `::1`），服务启动直接报错。这条规则防止把
桌面配置误用于服务器部署，导致内网任何人获得管理员权限。

```yaml
# 桌面版自动生成的配置
server:
  host: 127.0.0.1      # 必须
auth:
  localNoAuth: true    # 无登录页
```

**CLI 仍可访问**：桌面运行时，CLI 会自动探测到免登录模式并直接放行，
无需 `xrepo login`：

```bash
xrepo ls --server http://127.0.0.1:19090
xrepo import -f image.tar --server http://127.0.0.1:19090
```

### 6.4 服务端部署仍保留登录

CLI 版（`xrepo serve`）默认 `localNoAuth: false`，登录页与令牌鉴权完全保留，
行为与之前一致。

### 6.5 窗口尺寸

默认窗口 **1100×720**，在 13 寸笔记本（1440×900）上四周留出明显边距，
不占满屏幕。最小尺寸 **820×540**，保证侧边栏与七列表格仍可用。

**尺寸会被记住**：关闭时自动保存当前宽高到 `settings.yaml`，
下次启动按上次尺寸恢复并居中。

```yaml
# settings.yaml
windowWidth: 1000
windowHeight: 650
```

如需强制恢复默认尺寸，删除这两行或改为：

```yaml
windowWidth: 1100
windowHeight: 720
```

尺寸校验规则：小于 640×400 或大于 4096×2160 的值会被忽略，
避免误改配置导致窗口不可见。

## 七、首次启动

1. 自动在用户目录创建配置：`~/.config/xrepo-desktop/settings.yaml`（Linux）或
   `~/Library/Application Support/xrepo-desktop/`（macOS）。
2. 自动生成 48 字节随机签名密钥，配置权限 `0600`。
3. 默认端口 `19090`；若被占用自动向后寻找可用端口。
4. 桌面版免登录，直接以本机管理员身份进入（账号名见 `adminUsername`）。

配置示例：

```yaml
port: 19090
dataDir: /home/user/.config/xrepo-desktop/data
adminUsername: admin
adminPassword: Xrepo@123456
jwtSecret: <自动生成的 96 位十六进制>
runtimeDriver: docker
allowDiskLimit: true
logLevel: info
initialized: true
```

## 八、桌面版与 CLI 版的关系

| 维度 | 桌面版 | CLI 版 |
| --- | --- | --- |
| 目标 | 单机使用 | 服务器部署 |
| 启动 | 双击 | `systemctl start xrepo` |
| 监听 | 仅 `127.0.0.1`（不对外） | 可 `0.0.0.0` |
| 数据 | 用户配置目录 | `/var/lib/xrepo` |
| 配置 | `settings.yaml`（精简） | `config.yaml`（完整） |
| 多实例 | 文件锁禁止 | 建议单实例 |
| 功能 | 全部（含容器部署） | 全部 |

**两者功能完全一致**，因为共用同一套 `internal` 包。桌面版只是换了一种启动与承载方式。

桌面版同样提供 HTTP 服务，因此：

```bash
# 桌面运行时，CLI 也能连上它（便于脚本化操作）
xrepo login --server http://127.0.0.1:19090 --username admin --password 'Xrepo@123456'
xrepo ls
xrepo container run library/nginx:1.25 --name web-01 --cpu 2 --memory 1024
```

## 九、容器功能

桌面版同样支持容器部署，依赖宿主机 Docker / Podman：

- 未安装时：镜像仓库功能**完全正常**，容器页会显示明确提示与修复建议；
- 已安装时：可部署容器并限制 CPU / 内存 / 磁盘 / 端口。

在应用内「运维」页或执行 `xrepo doctor` 可查看运行时状态：

```
[通过] 运行时连接   Docker/Podman 24.0.7（API 1.43）
[通过] 存储驱动     overlay2（后端 xfs），支持容器磁盘限制
[警告] 磁盘限制     配置项 runtime.allowDiskLimit 已关闭
```

## 十、Linux 安装

```bash
# 方式一：deb/rpm 包（推荐）
sudo dpkg -i xrepo-desktop_1.0.0_amd64.deb
# 或
sudo rpm -ivh xrepo-desktop-1.0.0.x86_64.rpm

# 方式二：手工部署
sudo mkdir -p /opt/xrepo-desktop
sudo cp -r dist/desktop/* /opt/xrepo-desktop/
sudo cp /opt/xrepo-desktop/xrepo-desktop.desktop /usr/share/applications/
sudo chmod +x /opt/xrepo-desktop/xrepo-desktop-linux-amd64
```

安装后从应用菜单启动「xrepo 镜像仓库」。

**缺少 WebKit 库时**（窗口打不开或启动即退出）：

```bash
# 麒麟 / openEuler
sudo dnf install webkit2gtk3 gtk3
# 统信 UOS / Debian
sudo apt install libwebkit2gtk-4.0-37 libgtk-3-0
```

用 `ldd /opt/xrepo-desktop/xrepo-desktop | grep "not found"` 可确认缺失的库。

## 十一、卸载与数据

```bash
sudo dpkg -r xrepo-desktop    # 或 sudo rpm -e xrepo-desktop
```

卸载**保留**用户数据。彻底清理：

```bash
rm -rf ~/.config/xrepo-desktop          # Linux
rm -rf ~/Library/Application\ Support/xrepo-desktop   # macOS
```

## 十二、故障排查

| 现象 | 原因 | 处理 |
| --- | --- | --- |
| 双击无反应 | 缺 WebKit/GTK 库 | `ldd` 查缺失库并安装 |
| 提示「已在运行」 | 单实例锁生效 | 检查是否已有窗口；异常退出会残留锁文件，删除 `xrepo-desktop.lock` |
| 端口被占用 | 端口冲突 | 会自动后移；也可编辑 `settings.yaml` 的 `port` |
| 界面空白 | 内置服务未启动 | 查看终端日志；确认数据目录可写 |
| 提示「未获得访问授权」 | 服务端未开免登录且无令牌 | 桌面版检查 `localNoAuth: true`；服务器版用 `xrepo login` |
| 容器页提示不可用 | 未装 Docker | 安装并启动 docker/podman，或忽略（镜像仓库不受影响） |
| 忘记密码 | — | 桌面版免登录无需密码；CLI 版可删除 `xrepo.db` 后用配置密码重建 |

## 十三、已知限制

- **DMG 未做公证（notarization）**：无 Apple 开发者账号，产物为未签名版本，
  首次打开需右键授权；拿到证书后可用 `--sign` 一步完成签名；
- **Linux 产物未在真机验证**：本项目开发环境为 macOS，Linux 桌面版的
  WebKit 链接与运行需在麒麟/统信机器上实测确认；
- 桌面版仅监听回环地址，不支持多机共享（需要共享请用 CLI 版部署到服务器）；
- 单实例运行，不支持同时打开多个窗口连接不同数据目录；
- 容器部署功能的完整验证依赖真实 Docker 环境（开发环境用兼容 Engine API
  的模拟服务验证了协议与参数映射）。
