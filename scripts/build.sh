#!/usr/bin/env bash
#
# xrepo 多架构构建脚本
#
# 产出：
#   dist/xrepo-linux-amd64           Linux x86_64 静态二进制
#   dist/xrepo-linux-arm64           Linux aarch64 静态二进制
#   dist/xrepo-darwin-amd64          macOS Intel 二进制
#   dist/xrepo-darwin-arm64          macOS Apple Silicon 二进制
#   dist/xrepo-offline-<arch>.tar.gz 离线安装包（含二进制、配置、systemd、脚本）
#
# 用法：
#   ./scripts/build.sh              # 构建全部平台
#   ./scripts/build.sh linux        # 仅构建 Linux
#   ./scripts/build.sh --package    # 构建并打包离线安装包
#
# 说明：使用 CGO_ENABLED=0 保证静态链接，可在任意信创发行版直接运行，
#      无需安装 glibc 之外的依赖（SQLite 使用纯 Go 驱动，不依赖 libsqlite3）。

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
DIST_DIR="$ROOT_DIR/dist"

BINARY_NAME="xrepo"
MAIN_PACKAGE="./cmd/xrepo"

# 版本信息，可通过环境变量覆盖。
VERSION="${VERSION:-1.0.0}"
COMMIT="${COMMIT:-$(git -C "$ROOT_DIR" rev-parse --short HEAD 2>/dev/null || echo dev)}"
BUILD_TIME="${BUILD_TIME:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"

# 链接期注入版本变量。
LDFLAGS="-s -w \
  -X github.com/xrepo/xrepo/internal/version.Version=$VERSION \
  -X github.com/xrepo/xrepo/internal/version.Commit=$COMMIT \
  -X github.com/xrepo/xrepo/internal/version.BuildTime=$BUILD_TIME"

if [ -t 1 ]; then
  C_GREEN="\033[32m"; C_BLUE="\033[36m"; C_YELLOW="\033[33m"; C_RESET="\033[0m"
else
  C_GREEN=""; C_BLUE=""; C_YELLOW=""; C_RESET=""
fi

info() { printf "${C_BLUE}[INFO]${C_RESET} %s\n" "$1"; }
ok()   { printf "${C_GREEN}[ OK ]${C_RESET} %s\n" "$1"; }
warn() { printf "${C_YELLOW}[WARN]${C_RESET} %s\n" "$1"; }

# buildOne 编译指定平台与架构。
#
# 参数：目标系统、目标架构
buildOne() {
  local targetOs="$1" targetArch="$2"
  local output="$DIST_DIR/${BINARY_NAME}-${targetOs}-${targetArch}"

  info "编译 $targetOs/$targetArch ..."
  CGO_ENABLED=0 GOOS="$targetOs" GOARCH="$targetArch" \
    go build -trimpath -ldflags "$LDFLAGS" -o "$output" "$MAIN_PACKAGE"

  local size
  size="$(du -h "$output" | awk '{print $1}')"
  ok "已生成 $output（$size）"
}

# packageOffline 打包 Linux 离线安装包。
#
# 参数：目标架构
packageOffline() {
  local targetArch="$1"
  local packageName="${BINARY_NAME}-offline-${targetArch}"
  local staging="$DIST_DIR/$packageName"

  info "打包离线安装包 $packageName ..."
  rm -rf "$staging"
  mkdir -p "$staging"

  # 主程序按安装脚本约定的名称放置。
  cp "$DIST_DIR/${BINARY_NAME}-linux-${targetArch}" "$staging/xrepo-linux-${targetArch}"
  chmod 0755 "$staging/xrepo-linux-${targetArch}"

  # 配置模板与部署文件。
  cp "$ROOT_DIR/deploy/config.example.yaml" "$staging/config.example.yaml"
  cp "$ROOT_DIR/deploy/systemd/xrepo.service" "$staging/xrepo.service"
  cp "$ROOT_DIR/scripts/offline-install.sh" "$staging/offline-install.sh"
  chmod 0755 "$staging/offline-install.sh"

  # 文档随包分发，便于内网离线查阅。
  for doc in README.md docs/DEPLOY.md docs/API.md; do
    if [ -f "$ROOT_DIR/$doc" ]; then
      mkdir -p "$staging/$(dirname "$doc")"
      cp "$ROOT_DIR/$doc" "$staging/$doc"
    fi
  done

  # 生成校验清单，便于内网分发后校验完整性。
  (
    cd "$staging"
    find . -type f ! -name "SHA256SUMS" -exec shasum -a 256 {} \; > SHA256SUMS
  )

  tar -czf "$DIST_DIR/${packageName}.tar.gz" -C "$DIST_DIR" "$packageName"
  rm -rf "$staging"

  local size
  size="$(du -h "$DIST_DIR/${packageName}.tar.gz" | awk '{print $1}')"
  ok "已生成 $DIST_DIR/${packageName}.tar.gz（$size）"
}

# signDarwinBinaries 为 macOS 二进制注入虚拟化权限（ad-hoc 签名）。
#
# 为什么必须：Virtualization.framework 要求进程持有
# com.apple.security.virtualization entitlement，普通 go build
# 产物没有——VM 驱动会在启动时报「Invalid virtual machine
# configuration」。ad-hoc 重签即可注入，无需开发者账号。
signDarwinBinaries() {
  local entitlements="$ROOT_DIR/scripts/xrepo.entitlements"
  if [ ! -f "$entitlements" ]; then
    warn "缺少 $entitlements，跳过签名（VM 驱动将无法启动）"
    return 0
  fi
  if ! command -v codesign >/dev/null 2>&1; then
    warn "未找到 codesign，跳过签名"
    return 0
  fi
  local arch
  for arch in amd64 arm64; do
    local binary="$DIST_DIR/xrepo-darwin-$arch"
    [ -f "$binary" ] || continue
    if codesign --force --sign - --entitlements "$entitlements" "$binary" >/dev/null 2>&1; then
      ok "已注入虚拟化权限：$(basename "$binary")"
    else
      warn "签名失败：$(basename "$binary")（VM 驱动将无法启动）"
    fi
  done
}

# main 主流程。
main() {
  local target="${1:-all}"
  local doPackage="false"
  local buildOs="all"

  case "$target" in
    --package)
      doPackage="true"
      ;;
    linux|darwin|all)
      buildOs="$target"
      ;;
    *)
      printf "用法：%s [linux|darwin|all|--package]\n" "$0"
      exit 2
      ;;
  esac

  if [ "$doPackage" = "false" ] && [ "${2:-}" = "--package" ]; then
    doPackage="true"
  fi

  mkdir -p "$DIST_DIR"
  cd "$ROOT_DIR"

  info "构建版本 $VERSION（commit $COMMIT）"

  if [ "$buildOs" = "all" ] || [ "$buildOs" = "linux" ]; then
    buildOne linux amd64
    buildOne linux arm64
  fi
  if [ "$buildOs" = "all" ] || [ "$buildOs" = "darwin" ]; then
    buildOne darwin amd64
    buildOne darwin arm64
    signDarwinBinaries
  fi

  if [ "$doPackage" = "true" ] || [ "$buildOs" = "all" ]; then
    packageOffline amd64
    packageOffline arm64
  fi

  printf "\n构建完成，产物位于 %s\n" "$DIST_DIR"
  ls -1sh "$DIST_DIR"
}

main "$@"
