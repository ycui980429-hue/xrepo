#!/bin/sh
#
# 卸载后脚本：重载 systemd 并提示数据保留位置。
# 刻意不删除用户、数据目录与配置文件，避免误删生产镜像数据。

set -e

systemctl daemon-reload >/dev/null 2>&1 || true

echo ""
echo "xrepo 已卸载。"
echo "镜像数据与配置仍保留："
echo "  /var/lib/xrepo   （镜像层与元数据）"
echo "  /etc/xrepo       （配置文件，含签名密钥）"
echo "如需彻底清理，请手动删除上述目录并执行 userdel xrepo。"
echo ""

exit 0
