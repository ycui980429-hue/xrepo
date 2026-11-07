#!/bin/sh
#
# 安装前脚本：创建 xrepo 系统用户与组。
#
# 说明：set -e 保证任何失败都中断安装，避免出现「用户未创建但服务已注册」的半成品状态。

set -e

# 创建系统组（已存在则跳过）。
if ! getent group xrepo >/dev/null 2>&1; then
    groupadd --system xrepo 2>/dev/null || true
fi

# 创建系统用户，禁止登录。
if ! getent passwd xrepo >/dev/null 2>&1; then
    useradd --system \
            --gid xrepo \
            --home-dir /var/lib/xrepo \
            --shell /sbin/nologin \
            --comment "xrepo service account" \
            xrepo
fi

# 确保数据目录存在且属主正确。
mkdir -p /var/lib/xrepo
chown xrepo:xrepo /var/lib/xrepo
chmod 0750 /var/lib/xrepo

exit 0
