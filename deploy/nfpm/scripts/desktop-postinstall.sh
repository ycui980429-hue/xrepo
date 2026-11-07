#!/bin/sh
#
# 桌面版安装后脚本：刷新桌面数据库，让菜单项立即生效。

set -e

if command -v update-desktop-database >/dev/null 2>&1; then
    update-desktop-database /usr/share/applications >/dev/null 2>&1 || true
fi

# 检查 WebKit 运行库是否存在，缺失时提示（不阻断安装）。
if ! ldconfig -p 2>/dev/null | grep -q 'libwebkit2gtk-4'; then
    echo ""
    echo "提示：未检测到 libwebkit2gtk-4。"
    echo "  麒麟/openEuler：sudo dnf install webkit2gtk3"
    echo "  统信 UOS      ：sudo apt install libwebkit2gtk-4.0-37"
    echo "缺少该库时应用无法打开窗口。"
    echo ""
fi

echo "xrepo 桌面版安装完成，可从应用菜单启动。"
exit 0
