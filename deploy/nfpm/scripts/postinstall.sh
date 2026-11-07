#!/bin/sh
#
# 安装后脚本：初始化配置、加载 systemd 单元。
#
# 说明：配置文件不存在时才写入模板并生成随机密钥，
#      因此升级安装不会覆盖用户已有配置。

set -e

CONFIG_DIR="/etc/xrepo"
CONFIG_FILE="$CONFIG_DIR/config.yaml"
TEMPLATE="/etc/xrepo/config.example.yaml"

mkdir -p "$CONFIG_DIR"

if [ ! -f "$CONFIG_FILE" ] && [ -f "$TEMPLATE" ]; then
    cp "$TEMPLATE" "$CONFIG_FILE"
    chmod 0640 "$CONFIG_FILE"

    # 生成 48 字节随机密钥（96 位十六进制字符）。
    SECRET="$(head -c 64 /dev/urandom | od -An -tx1 | tr -d ' \n')"
    if sed -i "s|jwtSecret:.*|jwtSecret: \"$SECRET\"|" "$CONFIG_FILE" 2>/dev/null; then
        :
    else
        # BSD sed 语法差异兜底。
        sed -i '' "s|jwtSecret:.*|jwtSecret: \"$SECRET\"|" "$CONFIG_FILE" 2>/dev/null || true
    fi

    echo "已生成配置文件：$CONFIG_FILE"
    echo "请修改 adminPassword 后执行：systemctl restart xrepo"
fi

# 重载 systemd 并启用服务（不自动启动，避免首次安装即暴露未改密码的实例）。
systemctl daemon-reload >/dev/null 2>&1 || true
systemctl enable xrepo >/dev/null 2>&1 || true

echo ""
echo "xrepo 安装完成。"
echo "  1. 编辑配置：$CONFIG_FILE"
echo "  2. 启动服务：systemctl start xrepo"
echo "  3. 查看日志：journalctl -u xrepo -f"
echo ""

exit 0
