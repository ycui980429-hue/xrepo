#!/bin/sh
# 装完即自启（方案 §11.1）。
systemctl daemon-reload
systemctl enable --now xrepod
echo "xrepod 已启动：管理界面 http://127.0.0.1:9090（默认 admin / Xrepo@123456，请立即改密）"
