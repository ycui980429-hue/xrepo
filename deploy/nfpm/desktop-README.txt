xrepo 镜像仓库桌面版
====================

启动方式
--------
从应用菜单打开「xrepo 镜像仓库」，或执行：
  /opt/xrepo-desktop/xrepo-desktop

首次启动
--------
1. 应用会在 19090 端口启动内置服务；若被占用会自动后移。
2. 自动生成配置与签名密钥，位置：
     ~/.config/xrepo-desktop/settings.yaml
3. 默认管理员：admin / Xrepo@123456
   首次登录后请立即在「账号」中修改密码。

功能
----
- 镜像仓库：导入 docker save / OCI Layout 归档，导出为可 docker load 的 tar
- 镜像分发：标准 OCI Registry V2 协议，可被 docker / podman / skopeo 使用
- 容器部署：CPU / 内存 / 磁盘 / 端口限制，日志与资源监控
- 运维：垃圾回收、操作审计、存储统计

容器功能依赖
------------
容器部署需要宿主机安装并运行 Docker 或 Podman。
若未安装，镜像仓库功能仍可正常使用；
在应用内「运维」页可看到运行时的具体状态与修复建议。

依赖缺失处理
------------
若启动报缺少 WebKit 库：
  RHEL 系（麒麟 / openEuler）：sudo dnf install webkit2gtk3 gtk3
  Debian 系（统信 UOS）：sudo apt install libwebkit2gtk-4.0-37

卸载
----
  sudo dnf remove xrepo-desktop   或   sudo apt remove xrepo-desktop
用户数据不会被删除，如需清理请手动删除 ~/.config/xrepo-desktop
