#!/bin/sh
# 只停服务，不动 /var/lib/xrepo（镜像/容器数据保留，方案 §11.7）。
systemctl stop xrepod 2>/dev/null || true
systemctl disable xrepod 2>/dev/null || true
