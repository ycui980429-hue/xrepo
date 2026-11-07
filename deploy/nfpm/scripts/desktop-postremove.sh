#!/bin/sh
#
# 桌面版卸载后脚本：刷新桌面数据库，保留用户数据。

set -e

if command -v update-desktop-database >/dev/null 2>&1; then
    update-desktop-database /usr/share/applications >/dev/null 2>&1 || true
fi

echo ""
echo "xrepo 桌面版已卸载。"
echo "用户配置与镜像数据仍保留在 ~/.config/xrepo-desktop"
echo "如需彻底清理：rm -rf ~/.config/xrepo-desktop"
echo ""
exit 0
