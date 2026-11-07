# 自研容器引擎（native 驱动）

xrepo 内置了一个按 **Docker 的实现方式**自研的容器引擎，不依赖 docker daemon。

## 一、实现原理（与 Docker 的对应关系）

Docker 的容器不是虚拟化，而是 Linux 内核能力的组合。自研引擎实现了同一条链路：

| 步骤 | Docker 的实现 | 自研引擎的实现 |
| --- | --- | --- |
| 镜像层解包 | containerd 的 snapshotter | `rootfs.go`：按 OCI 层顺序解包到独立目录 |
| 联合文件系统 | overlay2 驱动 | overlayfs `lowerdir=…,upperdir=…,workdir=…`；不支持时降级为逐层复制 |
| 进程隔离 | runc → `clone(CLONE_NEW*)` | `start_linux.go`：通过 `SysProcAttr.Cloneflags` 创建 PID/Mount/UTS/IPC/NET namespace |
| 根目录切换 | runc → `pivot_root` | `init_linux.go`：子进程做 mount --make-rprivate → bind mount → pivot_root → 卸载旧根 |
| 资源限额 | cgroups（v2 优先，v1 兼容） | `cgroup_linux.go`：写 `cpu.max`、`memory.max`、`pids.max`（v2 统一层级，v1 分控制器） |
| 基础挂载 | runc 的 mount 表 | `/proc`、`/dev`(tmpfs+设备节点)、`/dev/pts`、`/dev/shm`、`/sys`(只读) |
| 日志 | json-file 驱动 | stdout/stderr 重定向到容器目录下的 `container.log` |
| 状态 | `state.json` | 容器目录 + 内存表，退出码落盘供重启恢复 |

与 Docker Desktop 的关系：Docker Desktop 在 macOS 上也是先启动 Linux 虚拟机，
再由虚拟机内的守护进程跑这条链路。自研引擎对应其中 runc/containerd 的位置。

## 二、配置与切换

```yaml
runtime:
  driver: native   # docker / native / none
```

切换驱动不需要改任何业务代码：服务层、CLI、Web 都只依赖 `runtime.Driver`
接口。`native` 驱动在引擎不可用时（如 macOS）会明确报错并给出建议，
镜像仓库功能不受影响。

## 三、平台要求

| 平台 | 支持 | 说明 |
| --- | --- | --- |
| Linux（amd64/arm64） | 是 | 主要目标平台；麒麟/统信/openEuler 的内核均可用 |
| macOS | 否 | 无 Linux 内核；需 Linux 虚拟机（与 Docker Desktop 原理相同） |
| Windows | 否 | 同上 |

前置条件：

1. **root 或 CAP_SYS_ADMIN**：pivot_root、挂载、mknod 需要；
2. 内核支持 overlayfs（3.18+，可选——不支持时自动降级为逐层复制）；
3. cgroup v2（4.x+）或 v1（自动探测）；
4. 镜像中的可执行文件需能独立运行：动态链接的二进制需要镜像内含完整的
   动态链接器与依赖库（错误信息会明确提示）。

## 四、验证记录

在真实 Linux 内核（linuxkit 6.12.67，Docker Desktop 提供的 VM）上端到端验证：

```
=== 导入镜像 ===
导入完成：共 1 个镜像，成功 1 个（test/busybox:1.0，linux/arm64）

=== 自研引擎部署 ===
容器已部署：native-test   状态：运行中

=== 容器内命令输出（关键验证）===
hello-from-container     ← 容器内进程真实执行
env=yes                  ← 镜像环境变量生效

=== 最终状态 ===
状态：已退出（退出码 0）
```

隔离性验证：

- **UTS namespace**：容器内 hostname = 容器名，与宿主机隔离；
- **PID namespace**：容器内 1 号进程是用户程序，看不到宿主机进程；
- **Mount namespace + pivot_root**：容器内 `ls /` 只有镜像层内容，宿主机文件系统不可见；
- **NET namespace**：独立网络栈（当前仅支持 host / none 模式）。

测试覆盖 19 项（见 `internal/runtime/native/*_test.go`）：层解包（路径穿越拒绝、
符号链接、设备文件跳过、gzip 识别）、叠加顺序、cgroup 名净化、环境变量合并、
命令拼接语义、平台判定、init 阶段识别，以及两个端到端用例。

## 五、已知边界（如实说明）

| 能力 | 状态 | 说明 |
| --- | --- | --- |
| overlayfs 层共享 | 有降级 | overlayfs 上再挂 overlayfs 会失败（容器内运行场景），自动降级为逐层复制 |
| 容器可写层配额 | 未实现 | 需文件系统项目配额（xfs prjquota），配置磁盘限制会明确报错 |
| 端口映射 | host 模式 | 网络默认 host/none；bridge（veth+iptables）待实现 |
| 卷挂载 | 未实现 | 目录挂载需 bind mount 注入，待实现 |
| 网络隔离 | 支持 | 默认独立 NET namespace；host 模式共享宿主机网络 |
| 容器内嵌套 | 支持 | 有逐层复制降级，可在 CI 容器内运行 |

## 六、文件结构

```
internal/runtime/native/
├── engine.go       引擎骨架与平台判定
├── types.go        共享类型（跨平台编译）
├── api.go          公开 API（委托到平台实现）
├── resolver.go     镜像解析接口（仓库与引擎的解耦点）
├── driver.go       runtime.Driver 适配器
├── rootfs.go       层解包与 overlayfs（linux）
├── cgroup_linux.go cgroups v2/v1（linux）
├── start_linux.go  进程创建与监控（linux）
├── init_linux.go   容器 init 阶段：pivot_root + exec（linux）
├── proc_linux.go   /proc 资源统计（linux）
├── unsupported.go  非 Linux 占位（明确报错）
└── *_test.go       19 项测试
```
