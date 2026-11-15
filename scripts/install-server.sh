#!/usr/bin/env bash
# 安装 xrepo 常驻本机服务（macOS）：免登录（localNoAuth）+ 开机自启。
#
# 用法：./scripts/install-server.sh
# 效果：launchd 常驻 127.0.0.1:9090，CLI 免登录直用 xrepo ps / pull / run。
set -euo pipefail

HOME_DIR="$(cd ~ && pwd)"
BIN_SRC="${BIN_SRC:-$HOME_DIR/.local/bin/xrepo}"
SERVER_DIR="$HOME_DIR/.xrepo/server"
PLIST="$HOME_DIR/Library/LaunchAgents/com.xrepo.server.plist"

[ -x "$BIN_SRC" ] || { echo "未找到 $BIN_SRC（先安装 CLI 或设 BIN_SRC）"; exit 1; }
mkdir -p "$SERVER_DIR/data" "$HOME_DIR/Library/LaunchAgents"

cat > "$SERVER_DIR/config.yaml" <<EOF
server:
  host: 127.0.0.1
  port: 23567
  registryHost: 127.0.0.1:23567
  vsockPort: 8190
database:
  path: $SERVER_DIR/data/xrepo.db
storage:
  rootDir: $SERVER_DIR/data/storage
auth:
  jwtSecret: xrepo-local-server-0123456789abcdef
  adminUsername: admin
  adminPassword: Xrepo@123456
  localNoAuth: true
runtime:
  driver: vm
log:
  level: info
  format: text
EOF

cat > "$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>com.xrepo.server</string>
	<key>ProgramArguments</key>
	<array>
		<string>$BIN_SRC</string>
		<string>serve</string>
		<string>--config</string>
		<string>$SERVER_DIR/config.yaml</string>
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>XREPO_LINUX_BIN</key>
		<string>${XREPO_LINUX_BIN:-/private/var/www/container/xrepo/dist/xrepo-linux-arm64}</string>
	</dict>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>StandardOutPath</key><string>$SERVER_DIR/server.log</string>
	<key>StandardErrorPath</key><string>$SERVER_DIR/server.log</string>
</dict>
</plist>
EOF

launchctl unload "$PLIST" 2>/dev/null || true
launchctl load "$PLIST"
sleep 3
curl -s -o /dev/null -w "服务已就绪：HTTP %{http_code}（127.0.0.1:23567，免登录）\n" http://127.0.0.1:23567/api/v1/healthz
echo "CLI 指向本服务即可免登录使用：xrepo ps / pull / run"
