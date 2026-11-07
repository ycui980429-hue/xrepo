# xrepo 容器镜像构建文件
#
# 用途：把 xrepo 自身打包成容器镜像，便于在 Docker / K8s 环境中部署。
# 构建方式（需在有网络或已缓存基础镜像的环境）：
#   docker build -f deploy/Dockerfile -t xrepo/xrepo:1.0.0 .
#
# 信创适配说明：
#   - 基础镜像选用 Alpine（多架构支持 amd64/arm64），体积小、依赖少；
#   - 产物为静态链接二进制，理论上也可直接放入 distroless / scratch，
#     选择 Alpine 是为了保留 shell 以便排障。

# ---------- 构建阶段 ----------
FROM golang:1.24-alpine AS builder

WORKDIR /src

# 先复制依赖清单，利用层缓存减少重复下载。
COPY go.mod go.sum ./
RUN go env -w GOPROXY=https://goproxy.cn,direct && go mod download

COPY . .

# 静态编译，确保二进制不依赖构建机 glibc。
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags "-s -w \
      -X github.com/xrepo/xrepo/internal/version.Version=1.0.0 \
      -X github.com/xrepo/xrepo/internal/version.Commit=docker \
      -X github.com/xrepo/xrepo/internal/version.BuildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo unknown)" \
    -o /out/xrepo ./cmd/xrepo

# ---------- 运行阶段 ----------
FROM alpine:3.19

# 安装 CA 证书与 curl（健康检查与 HTTPS 拉取需要）。
RUN apk add --no-cache ca-certificates curl tzdata \
    && addgroup -S -g 10001 xrepo \
    && adduser -S -u 10001 -G xrepo -h /var/lib/xrepo xrepo \
    && mkdir -p /var/lib/xrepo /etc/xrepo \
    && chown -R xrepo:xrepo /var/lib/xrepo

COPY --from=builder /out/xrepo /usr/local/bin/xrepo
COPY deploy/config.example.yaml /etc/xrepo/config.example.yaml
COPY web /opt/xrepo/web

# 数据目录挂载点。
VOLUME ["/var/lib/xrepo"]

# 使用非 root 用户运行，符合容器安全基线要求。
USER xrepo
WORKDIR /var/lib/xrepo

EXPOSE 9090

# 默认使用环境变量覆盖配置，便于 K8s / Compose 注入。
ENV XREPO_SERVER__HOST=0.0.0.0 \
    XREPO_SERVER__PORT=9090 \
    XREPO_DATABASE__PATH=/var/lib/xrepo/xrepo.db \
    XREPO_STORAGE__ROOTDIR=/var/lib/xrepo/storage \
    XREPO_LOG__OUTPUT=stdout

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD curl -fsS http://127.0.0.1:9090/api/v1/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/xrepo"]
CMD ["serve", "--config", "/etc/xrepo/config.yaml"]
