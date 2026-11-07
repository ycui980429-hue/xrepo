#!/usr/bin/env bash
#
# xrepo 离线安装脚本
#
# 适用系统：麒麟 V10 / 统信 UOS / openEuler / CentOS 7+ / 龙蜥 Anolis
# 支持架构：x86_64（海光、兆芯）、aarch64（飞腾、鲲鹏）
#
# 用法：
#   sudo ./offline-install.sh                # 交互式安装
#   sudo ./offline-install.sh --uninstall    # 卸载（保留数据）
#   sudo ./offline-install.sh --purge        # 卸载并删除数据
#
# 脚本假定同目录下存在：
#   xrepo-linux-<arch>      主程序二进制
#   config.yaml             服务端配置（可由 config.example.yaml 复制修改）
#
# 全程无外网依赖，可在完全隔离的内网执行。

set -euo pipefail

# ---------------------------------------------------------------- 常量定义
INSTALL_BIN="/usr/local/bin/xrepo"
CONFIG_DIR="/etc/xrepo"
CONFIG_FILE="$CONFIG_DIR/config.yaml"
DATA_DIR="/var/lib/xrepo"
SERVICE_FILE="/etc/systemd/system/xrepo.service"
RUN_USER="xrepo"
RUN_GROUP="xrepo"

# 脚本自身所在目录，用于定位随包文件。
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# ---------------------------------------------------------------- 输出工具
if [ -t 1 ]; then
  C_GREEN="\033[32m"; C_RED="\033[31m"; C_YELLOW="\033[33m"; C_BLUE="\033[36m"; C_RESET="\033[0m"
else
  C_GREEN=""; C_RED=""; C_YELLOW=""; C_BLUE=""; C_RESET=""
fi

info()  { printf "${C_BLUE}[INFO]${C_RESET} %s\n" "$1"; }
ok()    { printf "${C_GREEN}[ OK ]${C_RESET} %s\n" "$1"; }
warn()  { printf "${C_YELLOW}[WARN]${C_RESET} %s\n" "$1"; }
fail()  { printf "${C_RED}[FAIL]${C_RESET} %s\n" "$1" >&2; exit 1; }

# ---------------------------------------------------------------- 前置检查
# requireRoot 校验当前用户为 root。
requireRoot() {
  if [ "$(id -u)" -ne 0 ]; then
    fail "请使用 root 权限执行：sudo $0"
  fi
}

# detectArch 识别 CPU 架构并映射到二进制后缀。
detectArch() {
  local machine
  machine="$(uname -m)"
  case "$machine" in
    x86_64|amd64)
      echo "amd64"
      ;;
    aarch64|arm64)
      echo "arm64"
      ;;
    loongarch64)
      # 龙芯架构当前版本暂未提供官方构建产物，需自行编译。
      fail "检测到 loongarch64（龙芯）。当前发行版未提供该架构二进制，请参考 docs/BUILD.md 自行交叉编译。"
      ;;
    *)
      fail "检测到不支持的 CPU 架构：$machine（当前支持 x86_64 / aarch64）"
      ;;
  esac
}

# requireSystemd 校验 systemd 可用。
requireSystemd() {
  if ! command -v systemctl >/dev/null 2>&1; then
    fail "未检测到 systemd，当前系统可能为容器环境。请改用 Docker Compose 或 Helm 部署方式。"
  fi
}

# ---------------------------------------------------------------- 安装流程
# createUser 创建专用运行用户（无登录权限）。
createUser() {
  if id "$RUN_USER" >/dev/null 2>&1; then
    info "运行用户 $RUN_USER 已存在，跳过创建"
    return
  fi
  groupadd --system "$RUN_GROUP" 2>/dev/null || true
  useradd --system --gid "$RUN_GROUP" --home-dir "$DATA_DIR" \
    --shell /sbin/nologin --comment "xrepo service account" "$RUN_USER"
  ok "已创建运行用户 $RUN_USER"
}

# installBinary 安装主程序。
installBinary() {
  local arch source_bin
  arch="$(detectArch)"

  # 优先使用带架构后缀的随包二进制，其次使用同名文件。
  for candidate in \
    "$SCRIPT_DIR/xrepo-linux-$arch" \
    "$SCRIPT_DIR/xrepo-$arch" \
    "$SCRIPT_DIR/xrepo"; do
    if [ -f "$candidate" ]; then
      source_bin="$candidate"
      break
    fi
  done

  if [ -z "${source_bin:-}" ]; then
    fail "未找到 xrepo 二进制。请在安装包目录放置 xrepo-linux-$arch"
  fi

  install -m 0755 "$source_bin" "$INSTALL_BIN"
  ok "已安装主程序到 $INSTALL_BIN"
}

# installConfig 安装配置文件，已存在时不覆盖。
installConfig() {
  mkdir -p "$CONFIG_DIR"

  if [ -f "$CONFIG_FILE" ]; then
    warn "配置文件已存在，保留原文件：$CONFIG_FILE"
    return
  fi

  if [ -f "$SCRIPT_DIR/config.yaml" ]; then
    install -m 0640 "$SCRIPT_DIR/config.yaml" "$CONFIG_FILE"
  elif [ -f "$SCRIPT_DIR/config.example.yaml" ]; then
    install -m 0640 "$SCRIPT_DIR/config.example.yaml" "$CONFIG_FILE"
    # 首次安装自动生成随机签名密钥，避免使用示例中的占位值。
    local secret
    secret="$(head -c 64 /dev/urandom | od -An -tx1 | tr -d ' \n')"
    sed -i "s|jwtSecret:.*|jwtSecret: \"$secret\"|" "$CONFIG_FILE"
    ok "已生成随机签名密钥并写入配置"
  else
    fail "未找到配置文件模板 config.yaml"
  fi

  chown root:"$RUN_GROUP" "$CONFIG_FILE"
  chmod 0640 "$CONFIG_FILE"
  ok "已安装配置到 $CONFIG_FILE"
}

# prepareDataDir 准备数据目录。
prepareDataDir() {
  mkdir -p "$DATA_DIR"
  chown -R "$RUN_USER":"$RUN_GROUP" "$DATA_DIR"
  chmod 0750 "$DATA_DIR"
  ok "已准备数据目录 $DATA_DIR"
}

# installService 安装 systemd 单元。
installService() {
  local source_unit="$SCRIPT_DIR/xrepo.service"

  if [ -f "$source_unit" ]; then
    install -m 0644 "$source_unit" "$SERVICE_FILE"
  else
    # 内联默认单元，避免安装包遗漏文件导致安装失败。
    cat > "$SERVICE_FILE" <<'EOF'
[Unit]
Description=xrepo 信创容器镜像仓库
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=xrepo
Group=xrepo
ExecStart=/usr/local/bin/xrepo serve --config /etc/xrepo/config.yaml
Restart=on-failure
RestartSec=5s
KillSignal=SIGTERM
TimeoutStopSec=40
StateDirectory=xrepo
StateDirectoryMode=0750
WorkingDirectory=/var/lib/xrepo
StandardOutput=journal
StandardError=journal
SyslogIdentifier=xrepo
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/xrepo
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
EOF
  fi

  systemctl daemon-reload
  systemctl enable xrepo >/dev/null 2>&1 || true
  ok "已安装并启用 systemd 服务"
}

# startService 启动服务并做健康检查。
startService() {
  systemctl restart xrepo
  info "等待服务就绪..."

  local port
  port="$(sed -n 's/^[[:space:]]*port:[[:space:]]*\([0-9]*\).*/\1/p' "$CONFIG_FILE" | head -1)"
  port="${port:-9090}"

  local attempt=0
  while [ "$attempt" -lt 30 ]; do
    if curl -fsS "http://127.0.0.1:$port/api/v1/healthz" >/dev/null 2>&1; then
      ok "服务已就绪，监听端口 $port"
      return
    fi
    attempt=$((attempt + 1))
    sleep 1
  done

  fail "服务启动超时，请执行 journalctl -u xrepo -n 100 查看日志"
}

# printSummary 输出安装结果与后续操作提示。
printSummary() {
  local port host admin_user
  port="$(sed -n 's/^[[:space:]]*port:[[:space:]]*\([0-9]*\).*/\1/p' "$CONFIG_FILE" | head -1)"
  port="${port:-9090}"
  host="$(hostname -I 2>/dev/null | awk '{print $1}')"
  host="${host:-127.0.0.1}"
  admin_user="$(sed -n 's/^[[:space:]]*adminUsername:[[:space:]]*\([^ ]*\).*/\1/p' "$CONFIG_FILE" | head -1)"
  admin_user="${admin_user:-admin}"

  printf "\n"
  printf "==============================================\n"
  printf " xrepo 安装完成\n"
  printf "==============================================\n"
  printf " 服务地址 : http://%s:%s\n" "$host" "$port"
  printf " 镜像仓库 : %s:%s\n" "$host" "$port"
  printf " 配置文件 : %s\n" "$CONFIG_FILE"
  printf " 数据目录 : %s\n" "$DATA_DIR"
  printf " 管理员   : %s（密码见配置文件 adminPassword）\n" "$admin_user"
  printf "\n"
  printf " 常用操作：\n"
  printf "   systemctl status xrepo        查看服务状态\n"
  printf "   journalctl -u xrepo -f        实时查看日志\n"
  printf "   xrepo login --server http://%s:%s --username %s\n" "$host" "$port" "$admin_user"
  printf "   xrepo import -f image.tar --server http://%s:%s\n" "$host" "$port"
  printf "\n"
  printf " 安全提示：首次登录后请立即修改管理员密码，\n"
  printf "           并将配置文件权限保持为 0640（含密钥）。\n"
  printf "==============================================\n"
}

# ---------------------------------------------------------------- 卸载流程
# uninstall 卸载程序与配置，默认保留数据目录。
uninstall() {
  local purge="${1:-}"

  requireRoot

  if systemctl list-unit-files 2>/dev/null | grep -q '^xrepo.service'; then
    systemctl stop xrepo 2>/dev/null || true
    systemctl disable xrepo 2>/dev/null || true
    ok "已停止并禁用服务"
  fi

  rm -f "$SERVICE_FILE"
  systemctl daemon-reload 2>/dev/null || true
  ok "已移除 systemd 单元"

  rm -f "$INSTALL_BIN"
  ok "已移除主程序"

  if [ "$purge" = "--purge" ]; then
    if [ -d "$DATA_DIR" ]; then
      warn "即将删除全部数据：$DATA_DIR"
      rm -rf "$DATA_DIR"
      ok "已删除数据目录"
    fi
    rm -rf "$CONFIG_DIR"
    ok "已删除配置目录"

    if id "$RUN_USER" >/dev/null 2>&1; then
      userdel "$RUN_USER" 2>/dev/null || true
      ok "已删除运行用户"
    fi
  else
    warn "已保留数据目录 $DATA_DIR 与配置目录 $CONFIG_DIR"
    warn "如需彻底清除，请执行：sudo $0 --purge"
  fi

  printf "\n卸载完成。\n"
}

# ---------------------------------------------------------------- 主流程
main() {
  case "${1:-}" in
    --uninstall)
      uninstall ""
      ;;
    --purge)
      uninstall "--purge"
      ;;
    --help|-h)
      printf "用法：sudo %s [--uninstall|--purge]\n" "$0"
      printf "  （无参数）   安装或升级\n"
      printf "  --uninstall  卸载程序与配置，保留数据\n"
      printf "  --purge      卸载并删除全部数据\n"
      ;;
    "")
      requireRoot
      requireSystemd

      info "开始安装 xrepo（架构：$(uname -m)）"
      createUser
      installBinary
      installConfig
      prepareDataDir
      installService
      startService
      printSummary
      ;;
    *)
      fail "未知参数：$1（使用 --help 查看用法）"
      ;;
  esac
}

main "$@"
