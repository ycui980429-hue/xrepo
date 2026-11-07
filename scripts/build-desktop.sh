#!/usr/bin/env bash
#
# xrepo 桌面版构建脚本
#
# 产出：
#   macOS   dist/desktop/xrepo-desktop.app   可直接双击的应用程序
#   Linux   dist/desktop/xrepo-desktop       可执行文件（配合 .desktop 菜单项）
#   Windows dist/desktop/xrepo-desktop.exe
#
# 前置条件：
#   - Go 1.21+（已具备）
#   - wails CLI：go install github.com/wailsapp/wails/v2/cmd/wails@v2.9.2
#   - Linux 构建机需安装：libgtk-3-dev libwebkit2gtk-4.0-dev
#     （麒麟 V10：yum/dnf install webkit2gtk3-devel gtk3-devel）
#
# 用法：
#   ./scripts/build-desktop.sh              # 构建当前平台
#   ./scripts/build-desktop.sh --package    # 构建并打包 deb/rpm
#   ./scripts/build-desktop.sh --check      # 仅检查环境依赖

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
DIST_DIR="$ROOT_DIR/dist/desktop"
DESKTOP_DIR="$ROOT_DIR/desktop"
FRONTEND_SRC="$ROOT_DIR/web"
FRONTEND_DST="$DESKTOP_DIR/frontend/dist"

VERSION="${VERSION:-1.0.0}"

# 把 go install 的二进制目录加入 PATH，避免用户需手动配置。
if command -v go >/dev/null 2>&1; then
  GOBIN_DIR="$(go env GOPATH)/bin"
  case ":$PATH:" in
    *":$GOBIN_DIR:"*) ;;
    *) export PATH="$GOBIN_DIR:$PATH" ;;
  esac
fi

if [ -t 1 ]; then
  C_GREEN="\033[32m"; C_RED="\033[31m"; C_YELLOW="\033[33m"; C_BLUE="\033[36m"; C_RESET="\033[0m"
else
  C_GREEN=""; C_RED=""; C_YELLOW=""; C_BLUE=""; C_RESET=""
fi

info() { printf "${C_BLUE}[INFO]${C_RESET} %s\n" "$1"; }
ok()   { printf "${C_GREEN}[ OK ]${C_RESET} %s\n" "$1"; }
warn() { printf "${C_YELLOW}[WARN]${C_RESET} %s\n" "$1"; }
fail() { printf "${C_RED}[FAIL]${C_RESET} %s\n" "$1" >&2; exit 1; }

# checkDeps 检查构建依赖。
checkDeps() {
  local missing=0

  if ! command -v go >/dev/null 2>&1; then
    printf "  %-16s 缺失（请安装 Go 1.21+）\n" "go"
    missing=1
  else
    printf "  %-16s %s\n" "go" "$(go version | awk '{print $3}')"
  fi

  if ! command -v wails >/dev/null 2>&1; then
    printf "  %-16s 缺失（go install github.com/wailsapp/wails/v2/cmd/wails@v2.9.2）\n" "wails"
    missing=1
  else
    printf "  %-16s %s\n" "wails" "$(wails version 2>/dev/null | head -1)"
  fi

  # Linux 需要 WebKit 开发包，否则链接阶段失败。
  if [ "$(uname -s)" = "Linux" ]; then
    if command -v pkg-config >/dev/null 2>&1; then
      if pkg-config --exists webkit2gtk-4.0 2>/dev/null; then
        printf "  %-16s 已安装\n" "webkit2gtk-4.0"
      elif pkg-config --exists webkit2gtk-4.1 2>/dev/null; then
        printf "  %-16s 已安装（4.1）\n" "webkit2gtk"
      else
        printf "  %-16s 缺失（dnf install webkit2gtk3-devel 或 apt install libwebkit2gtk-4.0-dev）\n" "webkit2gtk"
        missing=1
      fi
    else
      printf "  %-16s 缺失（需要 pkg-config 用于探测 WebKit）\n" "pkg-config"
      missing=1
    fi
  fi

  if [ "$missing" -ne 0 ]; then
    return 1
  fi
  return 0
}

# syncFrontend 把单一前端源同步到桌面工程目录。
#
# 说明：仓库只有 web/index.html 一份前端代码，桌面版通过复制而非
# 另建工程来复用，避免两份界面逐渐不一致。
syncFrontend() {
  info "同步前端资源 web/ → desktop/frontend/dist"
  rm -rf "$FRONTEND_DST"
  mkdir -p "$FRONTEND_DST"

  if [ ! -f "$FRONTEND_SRC/index.html" ]; then
    fail "未找到 $FRONTEND_SRC/index.html"
  fi
  cp "$FRONTEND_SRC/index.html" "$FRONTEND_DST/index.html"

  # 若前端后续拆分为多文件，一并同步静态资源。
  for asset in "$FRONTEND_SRC"/*.css "$FRONTEND_SRC"/*.js "$FRONTEND_SRC"/*.png "$FRONTEND_SRC"/*.svg; do
    [ -e "$asset" ] || continue
    cp "$asset" "$FRONTEND_DST/"
  done

  ok "前端资源已同步（$(ls -1 "$FRONTEND_DST" | wc -l | tr -d ' ') 个文件）"
}

# desktopTag 生成 Linux .desktop 菜单项。
writeDesktopEntry() {
  local target="$1"
  mkdir -p "$target"

  cat > "$target/xrepo-desktop.desktop" <<EOF
[Desktop Entry]
Type=Application
Name=xrepo 镜像仓库
Name[zh_CN]=xrepo 镜像仓库
Comment=信创离线容器镜像仓库
Comment[zh_CN]=信创离线容器镜像仓库
Exec=xrepo-desktop
Terminal=false
Categories=Development;System;
Keywords=container;registry;docker;oci;
StartupWMClass=xrepo-desktop
EOF

  cat > "$target/README.txt" <<EOF
xrepo 桌面版安装说明
====================

1. 将本目录整体复制到 /opt/xrepo-desktop/：
     sudo cp -r . /opt/xrepo-desktop/

2. 安装菜单项与图标：
     sudo cp /opt/xrepo-desktop/xrepo-desktop.desktop /usr/share/applications/
     sudo update-desktop-database /usr/share/applications 2>/dev/null || true

3. 赋可执行权限：
     sudo chmod +x /opt/xrepo-desktop/xrepo-desktop

4. 从应用菜单启动，或直接执行：
     /opt/xrepo-desktop/xrepo-desktop

依赖说明
--------
桌面版使用系统 WebKit 渲染界面。麒麟 V10 / 统信 UOS 通常已预装；
若提示缺少库，安装：
  dnf install webkit2gtk3 gtk3        （RHEL 系：麒麟、openEuler）
  apt install libwebkit2gtk-4.0-37    （Debian 系：统信 UOS）

数据位置
--------
配置：~/.config/xrepo-desktop/settings.yaml
数据：~/.config/xrepo-desktop/data/

端口
----
默认 19090。若被占用，首次启动会自动后移；
也可直接编辑 settings.yaml 中的 port 后重启应用。
EOF

  ok "已生成菜单项与安装说明"
}

# buildDesktop 执行 wails 构建。
buildDesktop() {
  local targetOs
  targetOs="$(uname -s)"

  info "构建桌面应用（$targetOs）"
  mkdir -p "$DIST_DIR"

  # wails 要求在工程目录（含 wails.json）下执行。
  cd "$DESKTOP_DIR"

  # 桌面工程是独立 Go 模块，首次构建需拉取依赖。
  if [ ! -f go.sum ]; then
    info "初始化桌面工程依赖"
    GOPROXY="${GOPROXY:-https://goproxy.cn,direct}" go mod tidy 2>&1 | tail -3
    GOPROXY="${GOPROXY:-https://goproxy.cn,direct}" go mod download 2>&1 | tail -3
  fi

  case "$targetOs" in
    Darwin)
      # darwin/universal 同时产出 Intel 与 Apple Silicon，体积翻倍但覆盖更广。
      wails build -clean -tags xrepodesktop -platform darwin/universal 2>&1 | tail -8

      local appPath="$DESKTOP_DIR/build/bin/xrepo-desktop.app"
      if [ -d "$appPath" ]; then
        rm -rf "$DIST_DIR/xrepo-desktop.app"
        cp -R "$appPath" "$DIST_DIR/"
        ok "已生成 $DIST_DIR/xrepo-desktop.app"
      else
        fail "未找到构建产物 $appPath"
      fi
      ;;

    Linux)
      local arch
      arch="$(uname -m)"
      case "$arch" in
        x86_64|amd64) arch="amd64" ;;
        aarch64|arm64) arch="arm64" ;;
      esac

      # Linux 只构建当前架构：WebKit 依赖与目标机强绑定，交叉意义有限。
      wails build -clean -tags xrepodesktop -platform "linux/$arch" 2>&1 | tail -8

      local binPath="$DESKTOP_DIR/build/bin/xrepo-desktop"
      if [ -x "$binPath" ]; then
        # 命名带架构后缀，供 nfpm 按 ARCH 取用。
        cp "$binPath" "$DIST_DIR/xrepo-desktop-linux-$arch"
        chmod 0755 "$DIST_DIR/xrepo-desktop-linux-$arch"
        writeDesktopEntry "$DIST_DIR"
        ok "已生成 $DIST_DIR/xrepo-desktop-linux-$arch"
      else
        fail "未找到构建产物 $binPath"
      fi
      ;;

    *)
      wails build -clean -tags xrepodesktop -platform windows/amd64 2>&1 | tail -8
      ok "已生成 desktop/build/bin/xrepo-desktop.exe"
      ;;
  esac
}

# packageLinux 生成 deb 与 rpm 包。
packageLinux() {
  if [ "$(uname -s)" != "Linux" ]; then
    warn "deb/rpm 打包需在 Linux 上执行，已跳过"
    return
  fi
  if ! command -v nfpm >/dev/null 2>&1; then
    warn "未找到 nfpm，跳过打包（go install github.com/goreleaser/nfpm/v2/cmd/nfpm@latest）"
    return
  fi

  info "打包桌面版 deb/rpm"
  local arch
  arch="$(uname -m)"
  case "$arch" in
    x86_64|amd64) arch="amd64" ;;
    aarch64|arm64) arch="arm64" ;;
  esac

  ARCH="$arch" VERSION="$VERSION" \
    nfpm package -f "$ROOT_DIR/deploy/nfpm/desktop.yaml" -p deb -t "$DIST_DIR/" 2>&1 | tail -5
  ARCH="$arch" VERSION="$VERSION" \
    nfpm package -f "$ROOT_DIR/deploy/nfpm/desktop.yaml" -p rpm -t "$DIST_DIR/" 2>&1 | tail -5

  ok "已生成 deb/rpm（$arch）"
}

# main 主流程。
main() {
  case "${1:-}" in
    --check)
      info "检查桌面版构建依赖"
      if checkDeps; then
        ok "依赖齐全，可以构建"
        exit 0
      fi
      fail "依赖不完整，请按上方提示安装"
      ;;
    --package)
      syncFrontend
      buildDesktop
      packageLinux
      ;;
    "")
      syncFrontend
      buildDesktop
      ;;
    *)
      printf "用法：%s [--check|--package]\n" "$0"
      printf "  （无参数）   构建当前平台桌面应用\n"
      printf "  --package    构建并打包 deb/rpm（仅 Linux）\n"
      printf "  --check      检查构建依赖\n"
      exit 2
      ;;
  esac
}

main "$@"
