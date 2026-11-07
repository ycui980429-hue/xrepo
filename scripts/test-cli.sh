#!/usr/bin/env bash
#
# xrepo CLI 全命令测试脚本
#
# 目的：逐条验证每个子命令的正常路径与错误路径，输出可核对的通过/失败清单。
#
# 前置条件：
#   - 服务端已启动，监听 $SERVER
#   - 假 Engine 已启动（容器相关用例需要），$ENGINE
#
# 用法：
#   ./scripts/test-cli.sh
#   SERVER=http://127.0.0.1:19100 ./scripts/test-cli.sh

set -uo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="$ROOT_DIR/bin/xrepo"
SERVER="${SERVER:-http://127.0.0.1:19100}"
ENGINE="${ENGINE:-http://127.0.0.1:23750}"
ARCHIVE_DIR="${ARCHIVE_DIR:-/tmp/xrepo-e2e}"
CONFIG="${CLI_CONFIG:-/tmp/cli-test/client.conf}"

PASS=0
FAIL=0
FAILED_CASES=()

if [ -t 1 ]; then
  G="\033[32m"; R="\033[31m"; Y="\033[33m"; B="\033[36m"; N="\033[0m"
else
  G=""; R=""; Y=""; B=""; N=""
fi

# ---------------------------------------------------------------- 断言工具
pass() { PASS=$((PASS+1)); printf "${G}  ✓${N} %s\n" "$1"; }

fail() {
  FAIL=$((FAIL+1))
  FAILED_CASES+=("$1")
  printf "${R}  ✗${N} %s\n" "$1"
  if [ -n "${2:-}" ]; then
    printf "      %s\n" "$(printf '%s' "$2" | head -3 | tr '\n' ' ')"
  fi
}

# 断言命令成功（退出码 0）
expect_ok() {
  local label="$1"; shift
  local out
  out=$("$@" 2>&1)
  local code=$?
  if [ $code -eq 0 ]; then pass "$label"; else fail "$label" "exit=$code | $out"; fi
}

# 断言命令失败（退出码非 0）
expect_fail() {
  local label="$1"; shift
  local out
  out=$("$@" 2>&1)
  local code=$?
  if [ $code -ne 0 ]; then pass "$label"; else fail "$label" "期望失败但成功: $out"; fi
}

# 断言输出包含指定文本
expect_contains() {
  local label="$1" needle="$2"; shift 2
  local out
  out=$("$@" 2>&1)
  if printf '%s' "$out" | grep -q -- "$needle"; then
    pass "$label"
  else
    fail "$label" "未找到「$needle」，实际输出: $out"
  fi
}

# 断言输出是合法 JSON
expect_json() {
  local label="$1"; shift
  local out
  out=$("$@" 2>&1)
  if printf '%s' "$out" | python3 -m json.tool >/dev/null 2>&1; then
    pass "$label"
  else
    fail "$label" "非合法 JSON: $(printf '%s' "$out" | head -2)"
  fi
}

section() { printf "\n${B}%s${N}\n" "$1"; }

# cli 包装：统一附带 --server，避免用例受凭证文件状态影响。
# config/login/logout 等凭证类命令由调用处显式传参。
cli() { "$BIN" "$@" --server "$SERVER"; }

# ---------------------------------------------------------------- 环境检查
section "0. 环境准备"
[ -x "$BIN" ] || { echo "未找到 $BIN，请先 go build -o bin/xrepo ./cmd/xrepo"; exit 1; }
mkdir -p "$(dirname "$CONFIG")"
rm -f "$CONFIG"
pass "二进制存在：$BIN"

if curl -sf "$SERVER/api/v1/healthz" >/dev/null 2>&1; then
  pass "服务端可达：$SERVER"
else
  echo "服务端不可达：$SERVER"; exit 1
fi

ENGINE_OK=0
if curl -sf "$ENGINE/v1.43/_ping" >/dev/null 2>&1; then
  ENGINE_OK=1
  pass "运行时可达：$ENGINE"
else
  printf "${Y}  ! 运行时不可达，容器用例将跳过${N}\n"
fi

# ---------------------------------------------------------------- 基础命令
section "1. 基础命令"

expect_contains "version 输出版本号" "xrepo 1" cli version
expect_contains "help 输出用法" "用法" cli help
expect_contains "无参数输出用法" "用法" "$BIN"
expect_contains "未知命令返回用法" "未知命令" "$BIN" notacommand

# ---------------------------------------------------------------- 客户端配置
section "2. 客户端配置（login/logout/config/whoami）"

expect_contains "未登录时 config 显示未设置" "未设置" "$BIN" config --config "$CONFIG"

expect_ok "login 登录成功" "$BIN" login --server "$SERVER" --username admin --password 'Xrepo@123456' --config "$CONFIG"
expect_contains "login 提示保存路径" "凭证已保存" "$BIN" login --server "$SERVER" --username admin --password 'Xrepo@123456' --config "$CONFIG"
expect_fail "login 密码错误应失败" "$BIN" login --server "$SERVER" --username admin --password 'wrong' --config "$CONFIG"

expect_contains "config 显示当前服务端" "$SERVER" "$BIN" config --config "$CONFIG"
expect_contains "whoami 显示用户名" "admin" cli whoami --config "$CONFIG"
expect_contains "whoami 显示角色" "管理员" cli whoami --config "$CONFIG"
expect_json "whoami -o json 合法" cli whoami --config "$CONFIG" -o json

expect_contains "status 显示健康" "正常" cli status --config "$CONFIG"
expect_contains "status 显示版本" "1.0.0" cli status --config "$CONFIG"
expect_json "status -o json 合法" cli status --config "$CONFIG" -o json

expect_contains "doctor 输出检查项" "服务连通性" cli doctor --config "$CONFIG"

# ---------------------------------------------------------------- 仓库管理
section "3. 仓库管理（repo create/update/inspect + ls + rm）"

expect_ok "repo create 单段名" cli repo create --name webapp --desc "测试仓库" --visibility private --config "$CONFIG"
expect_contains "repo create 自动补 library/ 前缀" "library/webapp" cli repo create --name webapp2 --config "$CONFIG"
expect_fail "repo create 重名应失败" cli repo create --name webapp --config "$CONFIG"
expect_fail "repo create 非法名应失败" cli repo create --name "bad/name/too" --config "$CONFIG"
expect_fail "repo create 大写名应失败" cli repo create --name "UPPER" --config "$CONFIG"

expect_contains "repo update 修改描述" "已更新" cli repo update library/webapp --desc "新描述" --config "$CONFIG"
expect_contains "repo update 修改可见性" "已更新" cli repo update library/webapp --visibility public --config "$CONFIG"
expect_fail "repo update 无参数应失败" cli repo update library/webapp --config "$CONFIG"
expect_fail "repo update 不存在仓库应失败" cli repo update library/nonexistent --desc x --config "$CONFIG"

expect_contains "inspect 显示仓库详情" "仓库详情" cli inspect library/webapp --config "$CONFIG"
expect_contains "inspect 显示可见性" "可见性" cli inspect library/webapp --config "$CONFIG"
expect_contains "inspect 给出常用命令" "xrepo ls" cli inspect library/webapp --config "$CONFIG"
expect_json "inspect -o json 合法" cli inspect library/webapp --config "$CONFIG" -o json
expect_fail "inspect 不存在仓库应失败" cli inspect library/nonexistent --config "$CONFIG"

expect_contains "ls 列出仓库" "library/webapp" cli ls --config "$CONFIG"
expect_json "ls -o json 合法" cli ls --config "$CONFIG" -o json
expect_contains "ls 关键词过滤" "webapp" cli ls --keyword webapp --config "$CONFIG"

# ---------------------------------------------------------------- 镜像导入
section "4. 镜像导入（import）"

DOCKER_ARCHIVE="$ARCHIVE_DIR/demo-docker.tar"
OCI_ARCHIVE="$ARCHIVE_DIR/demo-oci.tar"

if [ -f "$DOCKER_ARCHIVE" ]; then
  expect_ok "import docker save 归档" cli import -f "$DOCKER_ARCHIVE" -r library/webapp -t v1 --overwrite --config "$CONFIG"
  expect_contains "import 显示平台" "linux/amd64" cli import -f "$DOCKER_ARCHIVE" -r library/webapp -t v1 --overwrite --config "$CONFIG"
  expect_contains "import 幂等（跳过）" "跳过 1" cli import -f "$DOCKER_ARCHIVE" -r library/webapp -t v1 --config "$CONFIG"
  expect_json "import -o json 合法" cli import -f "$DOCKER_ARCHIVE" -r library/webapp -t v2 --config "$CONFIG" -o json
else
  printf "${Y}  ! 缺少 $DOCKER_ARCHIVE，跳过${N}\n"
fi

if [ -f "$OCI_ARCHIVE" ]; then
  expect_ok "import OCI layout 归档" cli import -f "$OCI_ARCHIVE" -r library/redis -t 7.2 --config "$CONFIG"
else
  printf "${Y}  ! 缺少 $OCI_ARCHIVE，跳过${N}\n"
fi

expect_fail "import 文件不存在应失败" cli import -f /tmp/not-exist.tar --config "$CONFIG"
expect_fail "import 非归档应失败" bash -c "echo 'not a tar' > /tmp/cli-test/bad.tar && $BIN import -f /tmp/cli-test/bad.tar --config $CONFIG"
expect_fail "import 缺 --file 应失败" cli import --config "$CONFIG"

# ---------------------------------------------------------------- 镜像查询与导出
section "5. 镜像查询与导出（ls/export/pull/archive）"

expect_contains "ls 标签显示版本" "v1" cli ls library/webapp --config "$CONFIG"
expect_json "ls 标签 -o json 合法" cli ls library/webapp --config "$CONFIG" -o json

expect_ok "export 到本地 docker-archive" cli export library/webapp:v1 -f /tmp/cli-test/out.tar --format docker-archive --config "$CONFIG"
if [ -f /tmp/cli-test/out.tar ]; then
  if tar -tf /tmp/cli-test/out.tar | grep -q "manifest.json"; then
    pass "导出归档含 manifest.json"
  else
    fail "导出归档缺 manifest.json"
  fi
else
  fail "导出文件未生成"
fi

expect_ok "pull 拉取到本地" cli pull library/webapp:v1 -f /tmp/cli-test/pulled.tar --config "$CONFIG"
expect_ok "export 到服务端" cli export library/webapp:v1 --format oci-layout --config "$CONFIG"
expect_contains "archive list 列出归档" ".tar" cli archive list --config "$CONFIG"
expect_json "archive list -o json 合法" cli archive list --config "$CONFIG" -o json
expect_fail "export 不存在镜像应失败" cli export library/webapp:v99 -f /tmp/cli-test/x.tar --config "$CONFIG"
expect_fail "export 缺镜像参数应失败" cli export -f /tmp/cli-test/x.tar --config "$CONFIG"

# ---------------------------------------------------------------- 任务管理
section "6. 异步任务（task）"

expect_ok "import --async 提交任务" cli import --async -f "$DOCKER_ARCHIVE" -r library/webapp -t async1 --config "$CONFIG"
sleep 2
expect_contains "task list 显示任务" "成功" cli task list --config "$CONFIG"
expect_json "task list -o json 合法" cli task list --config "$CONFIG" -o json
expect_contains "task list 按状态过滤" "成功" cli task list --status success --config "$CONFIG"
expect_fail "task get 不存在的任务应失败" cli task get nonexistent-id --config "$CONFIG"
expect_fail "task 缺子命令应失败" cli task notacommand

TASK_ID=$(cli task list --config "$CONFIG" -o json 2>/dev/null | python3 -c "import sys,json;d=json.load(sys.stdin);print(d['items'][0]['id'] if d.get('items') else '')" 2>/dev/null)
if [ -n "$TASK_ID" ]; then
  expect_contains "task get 查询任务详情" "任务详情" cli task get "$TASK_ID" --config "$CONFIG"
  expect_contains "task watch 跟踪已完成任务" "成功" cli task watch "$TASK_ID" --config "$CONFIG"
else
  printf "${Y}  ! 未取到任务号，跳过 task get/watch${N}\n"
fi

# ---------------------------------------------------------------- 容器
section "7. 容器（container 全套）"

if [ "$ENGINE_OK" -eq 1 ]; then
  expect_contains "container run 部署" "已部署" cli container run library/webapp:v1 --name cli-web --port 18080:80 --cpu 1.5 --memory 768 --disk 1024 --pull=false --config "$CONFIG"
  RUN_TAG=$(date +%s)
expect_contains "container run 显示 CPU 限制" "2 核" cli container run library/webapp:v1 --name "cpu-${RUN_TAG}" --cpu 2 --memory 512 --pull=false
expect_contains "container run 显示内存限制" "256 MB" cli container run library/webapp:v1 --name "mem-${RUN_TAG}" --cpu 1 --memory 256 --pull=false
expect_contains "container run 显示磁盘限制" "1.0 GB" cli container run library/webapp:v1 --name "disk-${RUN_TAG}" --disk 1024 --pull=false

  expect_contains "container ls 列出容器" "cli-web" cli container ls --config "$CONFIG"
  expect_json "container ls -o json 合法" cli container ls --config "$CONFIG" -o json
  expect_contains "container ls 状态过滤" "运行中" cli container ls --state running --config "$CONFIG"

  expect_contains "container inspect 显示详情" "容器详情" cli container inspect cli-web --config "$CONFIG"
  expect_contains "container inspect 显示资源限制" "磁盘" cli container inspect cli-web --config "$CONFIG"
  expect_json "container inspect -o json 合法" cli container inspect cli-web --config "$CONFIG" -o json
  expect_fail "container inspect 不存在应失败" cli container inspect no-such-ct --config "$CONFIG"

  expect_contains "container logs 输出日志" "ready" cli container logs cli-web --config "$CONFIG"
  expect_contains "container stats 显示 CPU" "CPU" cli container stats cli-web --config "$CONFIG"
  expect_json "container stats -o json 合法" cli container stats cli-web --config "$CONFIG" -o json

  expect_contains "container stop 停止" "已退出" cli container stop cli-web --config "$CONFIG"
  expect_contains "container start 启动" "运行中" cli container start cli-web --config "$CONFIG"
  expect_contains "container restart 重启" "运行中" cli container restart cli-web --config "$CONFIG"
  expect_contains "container pause 暂停" "已暂停" cli container pause cli-web --config "$CONFIG"
  expect_contains "container unpause 恢复" "运行中" cli container unpause cli-web --config "$CONFIG"

  # 参数校验
  expect_fail "container run 内存过低应失败" cli container run library/webapp:v1 --name bad1 --memory 4 --pull=false --config "$CONFIG"
  expect_fail "container run 磁盘过低应失败" cli container run library/webapp:v1 --name bad2 --disk 5 --pull=false --config "$CONFIG"
  expect_fail "container run 端口越界应失败" cli container run library/webapp:v1 --name bad3 --port 99999:80 --pull=false --config "$CONFIG"
  expect_fail "container run 非法名应失败" cli container run library/webapp:v1 --name "-bad" --pull=false --config "$CONFIG"
  expect_fail "container run 缺镜像应失败" cli container run --config "$CONFIG"

  expect_contains "container rm --force 删除" "已删除" cli container rm cli-web --force --config "$CONFIG"
  expect_fail "container rm 不存在应失败" cli container rm no-such-ct --force --config "$CONFIG"
else
  printf "${Y}  ! 运行时不可达，跳过容器用例${N}\n"
fi

# ---------------------------------------------------------------- 用户管理
section "8. 用户管理（user）"

expect_contains "user create 创建用户" "已创建" cli user create --username tester01 --password 'Tester@123456' --role developer --display-name "测试员" --config "$CONFIG"
expect_fail "user create 重名应失败" cli user create --username tester01 --password 'Tester@123456' --config "$CONFIG"
expect_fail "user create 弱密码应失败" cli user create --username tester02 --password '123' --config "$CONFIG"
expect_fail "user create 非法角色应失败" cli user create --username tester03 --password 'Tester@123456' --role superuser --config "$CONFIG"

expect_contains "user list 列出用户" "tester01" cli user list --config "$CONFIG"
expect_contains "user list 显示中文角色" "开发者" cli user list --config "$CONFIG"

expect_contains "user disable 禁用" "禁用" cli user disable --username tester01 --config "$CONFIG"
expect_contains "user enable 启用" "启用" cli user enable --username tester01 --config "$CONFIG"
expect_contains "user passwd 重置密码" "已重置" cli user passwd --username tester01 --password 'NewTester@123' --config "$CONFIG"
expect_fail "user passwd 缺密码应失败" cli user passwd --username tester01 --config "$CONFIG"

expect_contains "user delete 删除" "已删除" cli user delete --username tester01 --config "$CONFIG"
expect_fail "user delete 不存在应失败" cli user delete --username nobody --config "$CONFIG"

# ---------------------------------------------------------------- 审计与运维
section "9. 审计与运维（audit/gc/token）"

expect_contains "audit 输出表头" "操作人" cli audit --config "$CONFIG"
expect_contains "audit 按动作过滤" "user.login" cli audit --action user.login --config "$CONFIG"
expect_contains "audit 按操作人过滤" "admin" cli audit --operator admin --config "$CONFIG"
expect_json "audit -o json 合法" cli audit --config "$CONFIG" -o json
expect_contains "audit 记录仓库创建" "repository.create" cli audit --action repository.create --config "$CONFIG"
expect_contains "audit 记录镜像导入" "image.push" cli audit --action image.push --config "$CONFIG"

expect_contains "gc 默认预演" "预演" cli gc --config "$CONFIG"
expect_contains "gc 预演不删除" "清理 0" cli gc --config "$CONFIG"

TOKEN=$("$BIN" token --username admin --password 'Xrepo@123456' --server "$SERVER" 2>/dev/null | head -1)
if [ -n "$TOKEN" ] && [ ${#TOKEN} -gt 40 ]; then
  pass "token 签发令牌（长度 ${#TOKEN}）"
else
  fail "token 签发令牌" "输出: $TOKEN"
fi
expect_fail "token 缺密码应失败" cli token --username admin --server "$SERVER"

# ---------------------------------------------------------------- 删除
section "10. 删除（rm）"

expect_contains "rm 删除标签" "已删除" cli rm library/webapp:v1 --force --config "$CONFIG"
expect_fail "rm 重复删除应失败" cli rm library/webapp:v1 --force --config "$CONFIG"
expect_contains "rm 删除整个仓库" "已删除" cli rm library/webapp --force --config "$CONFIG"
expect_contains "rm 删除 redis 仓库" "已删除" cli rm library/redis --force --config "$CONFIG"

# ---------------------------------------------------------------- 登出
section "11. 登出（logout）"

expect_contains "logout 清除凭证" "已清除" "$BIN" logout --server "$SERVER" --config "$CONFIG"
expect_fail "logout 后再操作应需重新登录" cli ls --config "$CONFIG"

# ---------------------------------------------------------------- 汇总
printf "\n==============================================\n"
printf " 测试结果：通过 %d，失败 %d\n" "$PASS" "$FAIL"
if [ "$FAIL" -gt 0 ]; then
  printf "\n 失败用例：\n"
  for case in "${FAILED_CASES[@]}"; do printf "   - %s\n" "$case"; done
fi
printf "==============================================\n"

[ "$FAIL" -eq 0 ]
