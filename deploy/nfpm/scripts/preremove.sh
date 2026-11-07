#!/bin/sh
#
# 卸载前脚本：停止并禁用服务。
# 数据目录 /var/lib/xrepo 不在包管理范围内，卸载后自然保留。

set -e

if systemctl list-unit-files 2>/dev/null | grep -q '^xrepo.service'; then
    systemctl stop xrepo >/dev/null 2>&1 || true
    systemctl disable xrepo >/dev/null 2>&1 || true
fi

exit 0
