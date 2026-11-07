#!/usr/bin/env bash
#
# xrepo 桌面版 DMG 安装包构建脚本（macOS）
#
# 产出：dist/desktop/xrepo-desktop-<版本>-<架构>.dmg
#
# 特点：
#   - 仅使用 macOS 自带工具（hdiutil / sips / iconutil / codesign），
#     不依赖 create-dmg 等第三方工具，适合离线构建；
#   - DMG 内含 .app 与指向 /Applications 的快捷方式，用户拖拽即可安装；
#   - 支持可选代码签名与公证（需开发者证书）。
#
# 用法：
#   ./scripts/build-dmg.sh                 # 构建 DMG
#   ./scripts/build-dmg.sh --sign "Developer ID Application: Xxx (TEAMID)"
#   ./scripts/build-dmg.sh --no-build      # 复用已有 .app，只重新打包
#
# 关于签名：
#   未签名的应用在 macOS 10.15+ 上首次打开会被 Gatekeeper 拦截，
#   用户需右键「打开」或在「系统设置 → 隐私与安全性」中允许。
#   如需内部大量分发，建议使用企业证书签名。

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
DIST_DIR="$ROOT_DIR/dist/desktop"
APP_NAME="xrepo-desktop.app"
APP_PATH="$DIST_DIR/$APP_NAME"
VOLUME_NAME="xrepo 镜像仓库"

VERSION="${VERSION:-1.0.0}"
SIGN_IDENTITY=""
SKIP_BUILD=0

if [ -t 1 ]; then
  C_GREEN="\033[32m"; C_RED="\033[31m"; C_YELLOW="\033[33m"; C_BLUE="\033[36m"; C_RESET="\033[0m"
else
  C_GREEN=""; C_RED=""; C_YELLOW=""; C_BLUE=""; C_RESET=""
fi

info() { printf "${C_BLUE}[INFO]${C_RESET} %s\n" "$1"; }
ok()   { printf "${C_GREEN}[ OK ]${C_RESET} %s\n" "$1"; }
warn() { printf "${C_YELLOW}[WARN]${C_RESET} %s\n" "$1"; }
fail() { printf "${C_RED}[FAIL]${C_RESET} %s\n" "$1" >&2; exit 1; }

# requireMac 校验运行平台。
requireMac() {
  if [ "$(uname -s)" != "Darwin" ]; then
    fail "DMG 只能在 macOS 上构建（当前系统：$(uname -s)）"
  fi
  command -v hdiutil >/dev/null 2>&1 || fail "未找到 hdiutil（macOS 自带工具）"
}

# parseArgs 解析命令行参数。
parseArgs() {
  while [ $# -gt 0 ]; do
    case "$1" in
      --sign)
        SIGN_IDENTITY="${2:-}"
        [ -n "$SIGN_IDENTITY" ] || fail "--sign 需要指定签名标识"
        shift 2
        ;;
      --no-build)
        SKIP_BUILD=1
        shift
        ;;
      --version)
        VERSION="${2:-}"
        [ -n "$VERSION" ] || fail "--version 需要版本号"
        shift 2
        ;;
      *)
        printf "用法：%s [--sign <标识>] [--no-build] [--version <版本>]\n" "$0"
        exit 2
        ;;
    esac
  done
}

# buildApp 构建 .app（调用已有构建脚本）。
buildApp() {
  if [ "$SKIP_BUILD" -eq 1 ]; then
    info "跳过构建，复用已有 .app"
    [ -d "$APP_PATH" ] || fail "未找到 $APP_PATH，请先执行 ./scripts/build-desktop.sh"
    return
  fi

  info "构建桌面应用"
  VERSION="$VERSION" "$SCRIPT_DIR/build-desktop.sh" 2>&1 | tail -4
  [ -d "$APP_PATH" ] || fail "构建后未找到 $APP_PATH"
}

# ensureIcon 确保 .app 内含图标。
#
# 说明：Wails 在 desktop/build/appicon.png 存在时会自动生成 .icns；
# 若缺失则手动从 PNG 生成，保证 DMG 内应用有正确图标。
ensureIcon() {
  local icns="$APP_PATH/Contents/Resources/iconfile.icns"
  local sourcePng="$ROOT_DIR/desktop/build/appicon.png"

  if [ -f "$icns" ]; then
    ok "应用图标已就绪（$(du -h "$icns" | awk '{print $1}')）"
    return
  fi

  if [ -f "$sourcePng" ]; then
    info "从 PNG 生成 .icns"
    local iconset
    iconset="$(mktemp -d)/appicon.iconset"
    mkdir -p "$iconset"
    for size in 16 32 64 128 256 512; do
      sips -z $size $size "$sourcePng" --out "$iconset/icon_${size}x${size}.png" >/dev/null 2>&1
      sips -z $((size * 2)) $((size * 2)) "$sourcePng" --out "$iconset/icon_${size}x${size}@2x.png" >/dev/null 2>&1
    done
    iconutil -c icns "$iconset" -o "$icns"
    ok "已生成图标"
  else
    warn "未找到图标源文件，应用将使用系统默认图标"
  fi
}

# fixBundleMetadata 修正 Info.plist 元数据。
#
# 背景：Wails 把 Bundle Identifier 硬编码为 com.wails.<名称>，
# 不读取配置。若不修正会与官方示例冲突，且不利于系统识别与更新管理。
# 同时补齐本地化名称，让 Finder 与启动台显示中文名。
fixBundleMetadata() {
  local plist="$APP_PATH/Contents/Info.plist"
  local bundleId="cn.xrepo.desktop"

  if [ ! -f "$plist" ]; then
    warn "未找到 Info.plist，跳过元数据修正"
    return
  fi

  info "修正 Bundle 元数据"
  /usr/libexec/PlistBuddy -c "Set :CFBundleIdentifier $bundleId" "$plist" 2>/dev/null \
    || /usr/libexec/PlistBuddy -c "Add :CFBundleIdentifier string $bundleId" "$plist"
  /usr/libexec/PlistBuddy -c "Set :CFBundleName xrepo 镜像仓库" "$plist" 2>/dev/null \
    || /usr/libexec/PlistBuddy -c "Add :CFBundleName string xrepo 镜像仓库" "$plist"
  /usr/libexec/PlistBuddy -c "Set :CFBundleShortVersionString $VERSION" "$plist" 2>/dev/null \
    || /usr/libexec/PlistBuddy -c "Add :CFBundleShortVersionString string $VERSION" "$plist"
  /usr/libexec/PlistBuddy -c "Set :CFBundleVersion $VERSION" "$plist" 2>/dev/null \
    || /usr/libexec/PlistBuddy -c "Add :CFBundleVersion string $VERSION" "$plist"
  /usr/libexec/PlistBuddy -c "Set :CFBundleGetInfoString 信创离线容器镜像仓库" "$plist" 2>/dev/null \
    || /usr/libexec/PlistBuddy -c "Add :CFBundleGetInfoString string 信创离线容器镜像仓库" "$plist"

  # 声明支持高分屏与暗色模式（避免系统自动反色导致图标失真）。
  /usr/libexec/PlistBuddy -c "Set :NSRequiresAquaSystemAppearance false" "$plist" 2>/dev/null || true

  # 抹掉构建机残留的扩展属性，避免 DMG 内出现 _CodeSignature 冲突。
  xattr -cr "$APP_PATH" 2>/dev/null || true

  ok "Bundle ID 已设为 $bundleId"
}

# signApp 可选代码签名。
signApp() {
  if [ -z "$SIGN_IDENTITY" ]; then
    warn "未指定签名标识，产物为未签名版本"
    warn "  用户首次打开需右键 → 打开，或在系统设置中允许"
    return
  fi

  info "代码签名：$SIGN_IDENTITY"
  # 深度签名，确保内嵌可执行文件也被覆盖。
  codesign --force --deep --options runtime \
    --sign "$SIGN_IDENTITY" \
    --timestamp \
    "$APP_PATH" 2>&1 | tail -3

  # 校验签名有效性。
  if codesign --verify --deep --strict --verbose=2 "$APP_PATH" 2>&1 | grep -q "valid on disk"; then
    ok "签名校验通过"
  else
    warn "签名校验未完全通过，请检查证书"
  fi
}

# createDmg 生成 DMG。
createDmg() {
  local arch
  arch="$(lipo -archs "$APP_PATH/Contents/MacOS/xrepo-desktop" 2>/dev/null | tr ' ' '_' || echo unknown)"
  case "$arch" in
    *x86_64*arm64*|*arm64*x86_64*) arch="universal" ;;
  esac

  local dmgPath="$DIST_DIR/xrepo-desktop-${VERSION}-${arch}.dmg"

  info "准备 DMG 内容（架构：$arch）"
  # 用临时目录做暂存，避免污染 dist。
  local staging
  staging="$(mktemp -d)"
  # shellcheck disable=SC2064
  trap "rm -rf '$staging'" EXIT

  cp -R "$APP_PATH" "$staging/"

  # CLI 二进制（与桌面版同一代码，供终端使用）。
  local cliArch
  cliArch="$(uname -m)"
  case "$cliArch" in
    x86_64|amd64) cliArch="amd64" ;;
    aarch64|arm64) cliArch="arm64" ;;
  esac
  local cliBin="$ROOT_DIR/dist/xrepo-darwin-${cliArch}"
  if [ -f "$cliBin" ]; then
    cp "$cliBin" "$staging/xrepo-cli"
    chmod 0755 "$staging/xrepo-cli"
  fi

  # 安装脚本：自动安装 CLI 到 PATH 并打开应用。
  cat > "$staging/install-cli.sh" <<'INSTALL'
#!/bin/bash
set -e
if [ -f "$(dirname "$0")/xrepo-cli" ]; then
    mkdir -p ~/.local/bin
    cp "$(dirname "$0")/xrepo-cli" ~/.local/bin/xrepo
    chmod +x ~/.local/bin/xrepo
    if ! echo "$PATH" | grep -q "$HOME/.local/bin"; then
        echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.zshrc
        echo "已添加 ~/.local/bin 到 PATH（新终端生效）"
    fi
    echo "CLI 已安装到 ~/.local/bin/xrepo"
fi
INSTALL
  chmod 0755 "$staging/install-cli.sh"

  # 指向 /Applications 的软链，用户拖拽即可安装。
  ln -s /Applications "$staging/Applications"

  # 附一份简要说明，降低用户面对 Gatekeeper 提示的困惑。
  cat > "$staging/安装说明.txt" <<EOF
xrepo 镜像仓库 ${VERSION}
========================

安装
----
将「xrepo-desktop」拖到右侧的 Applications（应用程序）文件夹即可。

首次打开被系统拦截时
--------------------
本应用未经过 Apple 公证签名，首次启动可能提示
「无法验证开发者」。处理方法（任选其一）：

  1. 在「应用程序」中右键点击 xrepo-desktop → 选择「打开」→ 再点「打开」
  2. 打开「系统设置 → 隐私与安全性」，在底部点击「仍要打开」

仅需操作一次，之后可正常双击启动。

命令行安装
----------
双击 install-cli.sh 即可安装命令行工具（或在终端执行 bash install-cli.sh）。
安装后可在终端使用 xrepo 命令：
  xrepo images          查看全部镜像
  xrepo search nginx    搜索镜像
  xrepo status          查看服务状态

首次使用
--------
1. 应用会在本机 19090 端口启动内置镜像仓库服务；
   若端口被占用会自动顺延，界面顶部会显示实际地址。
2. 默认管理员：admin / Xrepo@123456
   请在「账号」中立即修改密码。
3. 数据位置：
   ~/Library/Application Support/xrepo-desktop/

容器功能
--------
部署容器需要本机已安装并启动 Docker 或 Podman。
未安装时镜像仓库功能完全正常，容器页会显示具体原因。

卸载
----
将应用拖到废纸篓即可。用户数据需手动删除：
  rm -rf ~/Library/Application\ Support/xrepo-desktop
EOF

  info "创建 DMG"
  rm -f "$dmgPath"

  # UDZO = 压缩只读格式，兼容性最好，体积最小。
  hdiutil create \
    -volname "$VOLUME_NAME" \
    -srcfolder "$staging" \
    -ov \
    -format UDZO \
    -fs HFS+ \
    -imagekey zlib-level=9 \
    "$dmgPath" 2>&1 | tail -3

  [ -f "$dmgPath" ] || fail "DMG 创建失败"

  ok "已生成 $dmgPath（$(du -h "$dmgPath" | awk '{print $1}')）"
  printf "\n"
}

# verifyDmg 校验 DMG 可挂载且内容完整。
verifyDmg() {
  local dmgPath="$1"

  info "校验 DMG"

  # hdiutil verify 检查镜像结构完整性。
  if hdiutil verify "$dmgPath" >/dev/null 2>&1; then
    ok "镜像结构校验通过"
  else
    fail "镜像损坏"
  fi

  # 挂载检查内容。
  local mountPoint
  mountPoint="$(mktemp -d)"
  hdiutil attach "$dmgPath" -mountpoint "$mountPoint" -nobrowse -quiet 2>/dev/null || {
    rmdir "$mountPoint" 2>/dev/null || true
    fail "挂载失败"
  }

  local appFound=0
  local linkFound=0
  [ -d "$mountPoint/$APP_NAME" ] && appFound=1
  [ -L "$mountPoint/Applications" ] && linkFound=1

  hdiutil detach "$mountPoint" -quiet 2>/dev/null || true
  rmdir "$mountPoint" 2>/dev/null || true

  [ "$appFound" -eq 1 ] || fail "DMG 内缺少 $APP_NAME"
  ok "包含应用程序包"

  [ "$linkFound" -eq 1 ] || fail "DMG 内缺少 Applications 快捷方式"
  ok "包含 Applications 快捷方式（可拖拽安装）"
}

# printSummary 输出结果。
printSummary() {
  local dmgPath="$1"

  printf "\n"
  printf "==============================================\n"
  printf " DMG 构建完成\n"
  printf "==============================================\n"
  printf " 文件   : %s\n" "$dmgPath"
  printf " 体积   : %s\n" "$(du -h "$dmgPath" | awk '{print $1}')"
  printf " 校验和 : %s\n" "$(shasum -a 256 "$dmgPath" | awk '{print $1}')"
  printf "\n"
  printf " 安装方式：双击 DMG → 拖拽应用到 Applications\n"
  printf " 内网分发：可直接拷贝该 dmg 文件\n"
  printf "==============================================\n"
}

# main 主流程。
main() {
  parseArgs "$@"
  requireMac
  buildApp
  ensureIcon
  fixBundleMetadata
  signApp
  createDmg
  local dmgPath
  dmgPath="$(ls -t "$DIST_DIR"/xrepo-desktop-*.dmg 2>/dev/null | head -1)"
  [ -n "$dmgPath" ] || fail "未找到生成的 DMG"
  verifyDmg "$dmgPath"
  printSummary "$dmgPath"
}

main "$@"
