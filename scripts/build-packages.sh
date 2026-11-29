#!/usr/bin/env bash
#
# XRepo 信创打包脚本（方案 §11.1）：静态二进制 + nfpm 出 deb/rpm。
#
# 架构矩阵：
#   amd64   → 海光 / 兆芯（x86_64）        → deb + rpm
#   arm64   → 鲲鹏 / 飞腾（aarch64）       → deb + rpm
#   loong64 → 龙芯 3A5000/3C5000           → deb + rpm（rpm 架构名 loongarch64，nfpm 自动映射）
#
# 前置：go（1.22+）与 nfpm（go install github.com/goreleaser/nfpm/v2/cmd/nfpm@latest）。
# 产物：dist/xrepo_<版本>_<arch>.deb 与 dist/xrepo-<版本>-1.<arch>.rpm
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
DIST_DIR="$ROOT_DIR/dist"
VERSION="${1:-1.0.0}"
# 默认 amd64 + arm64（首批实测矩阵）；loong64 需先升级
# modernc.org/sqlite 到支持 loong64 的版本（当前 v1.29.5 无该架构
# 的 libc 移植），显式传参开启：./build-packages.sh 1.0.0 "amd64 arm64 loong64"
ARCHS="${2:-amd64 arm64}"

NFPM_BIN="$(command -v nfpm || echo "$HOME/go/bin/nfpm")"
if [ ! -x "$NFPM_BIN" ]; then
  echo "[错误] 未找到 nfpm。安装：GOPROXY=https://goproxy.cn,direct go install github.com/goreleaser/nfpm/v2/cmd/nfpm@latest" >&2
  exit 1
fi

cd "$ROOT_DIR"
mkdir -p "$DIST_DIR"

# ── 前端构建：控制台编进二进制（web/web.go go:embed dist）──
# Node 不可用时跳过（沿用二进制里已有的内嵌产物，便于纯 Go 环境重打包）。
if command -v npm >/dev/null 2>&1; then
  echo "── 构建前端（web/）──"
  (cd web && npm ci --silent 2>/dev/null || npm install --silent) \
    && (cd web && npm run build --silent) \
    && mkdir -p desktop/frontend/dist \
    && cp -R web/dist/. desktop/frontend/dist/ \
    && echo "前端产物已同步桌面版"
else
  echo "⚠ 未检测到 npm，沿用已有内嵌前端产物"
fi

for A in $ARCHS; do
  echo "── 构建 linux/$A ──"
  # 纯静态二进制：不依赖 glibc，麒麟 V10 / UOS / openEuler 通吃（方案 §4.2）。
  CGO_ENABLED=0 GOOS=linux GOARCH="$A" \
    go build -trimpath -ldflags "-s -w" -o "dist/xrepo-linux-$A" ./cmd/xrepo

  echo "── 出包 $A ──"
  # nfpm 对 contents.src 的环境变量替换在部分版本不生效，
  # 按架构生成临时配置（稳定做法）。
  sed -e "s/\${ARCH}/$A/g" -e "s/\${VERSION}/$VERSION/g" \
    packaging/nfpm.yaml > dist/nfpm-$A.yaml
  "$NFPM_BIN" package \
    -f dist/nfpm-$A.yaml -p deb -t "dist/xrepo_${VERSION}_${A}.deb" >/dev/null
  "$NFPM_BIN" package \
    -f dist/nfpm-$A.yaml -p rpm -t "dist/xrepo-${VERSION}-1.${A}.rpm" >/dev/null
  rm -f dist/nfpm-$A.yaml
done

echo "── 校验和 ──"
(cd "$DIST_DIR" && shasum -a 256 xrepo_${VERSION}_*.deb xrepo-${VERSION}-1.*.rpm > SHA256SUMS-packages)

echo "完成。产物："
ls -1sh "$DIST_DIR" | grep -E "deb|rpm" || true
echo ""
echo "架构名提醒（方案 §11.7）：deb 用 loong64，rpm 用 loongarch64——写错会「装得上但 yum/apt 找不到包」。"
