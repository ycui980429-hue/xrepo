# xrepo 常用开发与交付命令
#
# 用法：make <目标>
#   make help      查看全部目标
#   make test      运行全部测试
#   make build     构建本机二进制
#   make package   构建双架构离线安装包

SHELL := /bin/bash
BINARY := xrepo
VERSION ?= 1.0.0
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
BUILD_TIME := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

LDFLAGS := -s -w \
	-X github.com/xrepo/xrepo/internal/version.Version=$(VERSION) \
	-X github.com/xrepo/xrepo/internal/version.Commit=$(COMMIT) \
	-X github.com/xrepo/xrepo/internal/version.BuildTime=$(BUILD_TIME)

.PHONY: help
help:
	@echo "xrepo 可用目标："
	@echo "  help       显示本帮助"
	@echo "  fmt        格式化代码"
	@echo "  lint       静态检查（gofmt + go vet）"
	@echo "  test       运行全部测试"
	@echo "  test-race  竞态检测"
	@echo "  cover      生成测试覆盖率报告"
	@echo "  build      构建本机二进制到 bin/"
	@echo "  build-all  构建全部平台到 dist/"
	@echo "  package    构建双架构离线安装包"
	@echo "  run        本地启动服务（临时数据目录）"
	@echo "  smoke      运行接口冒烟测试（需服务已启动）"
	@echo "  desktop    构建桌面应用（当前平台）"
	@echo "  desktop-check  检查桌面版构建依赖"
	@echo "  dmg        构建 macOS DMG 安装包"
	@echo "  clean      清理构建产物"

.PHONY: fmt
fmt:
	gofmt -w .

.PHONY: lint
lint:
	@echo "检查格式..."
	@test -z "$$(gofmt -l . | grep -v '^dist/')" || (echo "以下文件未格式化："; gofmt -l . | grep -v '^dist/'; exit 1)
	@echo "运行 go vet..."
	@go vet ./...
	@echo "检查分层依赖..."
	@! go list -deps ./internal/service | grep -q 'gin-gonic/gin' || (echo "违规：service 层不得依赖 gin"; exit 1)
	@! go list -deps ./internal/store | grep -q 'internal/service' || (echo "违规：store 层不得依赖 service"; exit 1)
	@echo "全部检查通过"

.PHONY: test
test:
	go test ./...

.PHONY: test-race
test-race:
	go test -race ./...

.PHONY: cover
cover:
	go test -coverprofile=coverage.out -covermode=atomic ./...
	go tool cover -func=coverage.out | tail -20
	@echo "生成 HTML 报告：go tool cover -html=coverage.out -o coverage.html"

.PHONY: build
build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY) ./cmd/xrepo

.PHONY: build-all
build-all:
	./scripts/build.sh all

.PHONY: package
package:
	./scripts/build.sh all --package

.PHONY: run
run: build
	@mkdir -p /tmp/xrepo-dev
	./bin/$(BINARY) serve \
		--config deploy/config.example.yaml \
		--addr 127.0.0.1:9090 \
		--data-dir /tmp/xrepo-dev \
		--jwt-secret $$(openssl rand -hex 48 2>/dev/null || echo 0123456789abcdef0123456789abcdef0123456789abcdef)

.PHONY: smoke
smoke:
	./scripts/curl-smoke.sh

.PHONY: desktop
desktop:
	./scripts/build-desktop.sh

.PHONY: desktop-check
desktop-check:
	./scripts/build-desktop.sh --check

.PHONY: dmg
dmg:
	./scripts/build-dmg.sh

.PHONY: clean
clean:
	rm -rf bin dist coverage.out coverage.html
	rm -rf desktop/build desktop/frontend/dist/*
