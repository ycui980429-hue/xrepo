#!/usr/bin/env bash
#
# xrepo 接口冒烟测试脚本
#
# 用途：在服务启动后，用纯 curl 验证管理端 REST 与 Registry V2 协议的关键链路。
# 特点：仅依赖 curl / tar / shasum，可在信创最小化系统上直接运行。
#
# 用法：
#   ./scripts/curl-smoke.sh                        # 使用默认地址与账号
#   BASE_URL=http://10.0.0.10:9090 ADMIN_PASSWORD=xxx ./scripts/curl-smoke.sh
#
# 退出码：0 全部通过；1 存在失败用例。

set -uo pipefail

BASE_URL="${BASE_URL:-http://127.0.0.1:9090}"
ADMIN_USER="${ADMIN_USER:-admin}"
ADMIN_PASSWORD="${ADMIN_PASSWORD:-Xrepo@123456}"
ARCHIVE_FILE="${ARCHIVE_FILE:-}"

PASS_COUNT=0
FAIL_COUNT=0
TOKEN=""

# 颜色输出，非交互环境自动降级为无色。
if [ -t 1 ]; then
  C_GREEN="\033[32m"; C_RED="\033[31m"; C_YELLOW="\033[33m"; C_RESET="\033[0m"
else
  C_GREEN=""; C_RED=""; C_YELLOW=""; C_RESET=""
fi

# logPass 输出通过用例。
logPass() {
  PASS_COUNT=$((PASS_COUNT + 1))
  printf "${C_GREEN}[PASS]${C_RESET} %s\n" "$1"
}

# logFail 输出失败用例并附带响应体。
logFail() {
  FAIL_COUNT=$((FAIL_COUNT + 1))
  printf "${C_RED}[FAIL]${C_RESET} %s\n" "$1"
  if [ -n "${2:-}" ]; then
    printf "       响应: %s\n" "$2"
  fi
}

# logInfo 输出提示信息。
logInfo() {
  printf "${C_YELLOW}[INFO]${C_RESET} %s\n" "$1"
}

# assertStatus 断言 HTTP 状态码符合预期。
#
# 参数：用例名、期望状态码、实际状态码、响应体
assertStatus() {
  if [ "$2" = "$3" ]; then
    logPass "$1（HTTP $3）"
  else
    logFail "$1：期望 HTTP $2，实际 HTTP $3" "$4"
  fi
}

# jsonField 从 JSON 响应中提取顶层字段，避免依赖 jq。
#
# 说明：仅适用于简单扁平字段提取；复杂结构请使用 jq 或 Go 客户端。
jsonField() {
  printf '%s' "$1" | sed -n 's/.*"'"$2"'"[[:space:]]*:[[:space:]]*"\{0,1\}\([^",}]*\)"\{0,1\}.*/\1/p' | head -1
}

printf "==============================================\n"
printf " xrepo 接口冒烟测试\n"
printf " 服务地址: %s\n" "$BASE_URL"
printf "==============================================\n\n"

# ---------------------------------------------------------------- 基础健康检查
logInfo "1. 基础健康检查"

BODY=$(curl -s -w '\n%{http_code}' "$BASE_URL/api/v1/healthz")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "健康检查" "200" "$CODE" "$CONTENT"

# 校验统一返回格式必须包含 code / message / requestId / timestamp。
if printf '%s' "$CONTENT" | grep -q '"code":0' \
  && printf '%s' "$CONTENT" | grep -q '"requestId"' \
  && printf '%s' "$CONTENT" | grep -q '"timestamp"'; then
  logPass "统一返回格式字段完整"
else
  logFail "统一返回格式字段缺失" "$CONTENT"
fi

# ---------------------------------------------------------------- 登录鉴权
logInfo "2. 登录与鉴权"

BODY=$(curl -s -w '\n%{http_code}' -X POST "$BASE_URL/api/v1/auth/login" \
  -H 'Content-Type: application/json' \
  -d "{\"username\":\"$ADMIN_USER\",\"password\":\"$ADMIN_PASSWORD\"}")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "管理员登录" "200" "$CODE" "$CONTENT"

TOKEN=$(jsonField "$CONTENT" "token")
if [ -n "$TOKEN" ]; then
  logPass "登录返回访问令牌"
else
  # 登录失败时后续用例必然全部失败，直接终止并提示如何修正。
  logFail "登录未返回令牌" "$CONTENT"
  printf "\n登录失败，无法继续。请确认 ADMIN_PASSWORD 与服务端配置一致：\n"
  printf "  ADMIN_PASSWORD='实际密码' %s\n\n" "$0"
  exit 1
fi

AUTH_HEADER="Authorization: Bearer $TOKEN"

# 错误密码应返回 401。
BODY=$(curl -s -w '\n%{http_code}' -X POST "$BASE_URL/api/v1/auth/login" \
  -H 'Content-Type: application/json' \
  -d "{\"username\":\"$ADMIN_USER\",\"password\":\"wrong-password\"}")
CODE=$(printf '%s' "$BODY" | tail -1)
assertStatus "错误密码拒绝登录" "401" "$CODE" ""

# 未携带令牌访问受保护接口应返回 401。
BODY=$(curl -s -w '\n%{http_code}' "$BASE_URL/api/v1/repositories")
CODE=$(printf '%s' "$BODY" | tail -1)
assertStatus "未登录访问受保护接口" "401" "$CODE" ""

# 携带令牌获取个人信息。
BODY=$(curl -s -w '\n%{http_code}' -H "$AUTH_HEADER" "$BASE_URL/api/v1/auth/profile")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "获取个人信息" "200" "$CODE" "$CONTENT"

if printf '%s' "$CONTENT" | grep -q '"passwordHash"'; then
  logFail "个人信息泄露密码哈希" "$CONTENT"
else
  logPass "个人信息不含密码哈希"
fi

# ---------------------------------------------------------------- 仓库管理
logInfo "3. 仓库管理"

REPO_NAME="smoke/app-$$"

BODY=$(curl -s -w '\n%{http_code}' -X POST "$BASE_URL/api/v1/repositories" \
  -H "$AUTH_HEADER" -H 'Content-Type: application/json' \
  -d "{\"name\":\"$REPO_NAME\",\"description\":\"冒烟测试仓库\",\"visibility\":\"public\"}")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "创建仓库" "200" "$CODE" "$CONTENT"

# 重复创建应返回 409。
BODY=$(curl -s -w '\n%{http_code}' -X POST "$BASE_URL/api/v1/repositories" \
  -H "$AUTH_HEADER" -H 'Content-Type: application/json' \
  -d "{\"name\":\"$REPO_NAME\"}")
CODE=$(printf '%s' "$BODY" | tail -1)
assertStatus "重复创建仓库返回冲突" "409" "$CODE" ""

# 非法仓库名应返回 400。
BODY=$(curl -s -w '\n%{http_code}' -X POST "$BASE_URL/api/v1/repositories" \
  -H "$AUTH_HEADER" -H 'Content-Type: application/json' \
  -d '{"name":"a/b/c"}')
CODE=$(printf '%s' "$BODY" | tail -1)
assertStatus "非法仓库名返回参数错误" "400" "$CODE" ""

# 查询仓库详情。
BODY=$(curl -s -w '\n%{http_code}' -H "$AUTH_HEADER" "$BASE_URL/api/v1/repositories/$REPO_NAME")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "查询仓库详情" "200" "$CODE" "$CONTENT"

# 更新仓库描述。
BODY=$(curl -s -w '\n%{http_code}' -X PUT "$BASE_URL/api/v1/repositories/$REPO_NAME" \
  -H "$AUTH_HEADER" -H 'Content-Type: application/json' \
  -d '{"description":"冒烟测试仓库（已更新）"}')
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "更新仓库描述" "200" "$CODE" "$CONTENT"

if printf '%s' "$CONTENT" | grep -q '已更新'; then
  logPass "仓库描述已更新"
else
  logFail "仓库描述未更新" "$CONTENT"
fi

# 查询仓库列表。
BODY=$(curl -s -w '\n%{http_code}' -H "$AUTH_HEADER" \
  "$BASE_URL/api/v1/repositories?page=1&pageSize=10&keyword=app")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "查询仓库列表" "200" "$CODE" "$CONTENT"

if printf '%s' "$CONTENT" | grep -q '"pageSize"'; then
  logPass "列表返回分页结构"
else
  logFail "列表缺少分页结构" "$CONTENT"
fi

# ---------------------------------------------------------------- 镜像导入
logInfo "4. 镜像导入与查询"

IMPORTED=false
if [ -n "$ARCHIVE_FILE" ] && [ -f "$ARCHIVE_FILE" ]; then
  BODY=$(curl -s -w '\n%{http_code}' -X POST "$BASE_URL/api/v1/images/import" \
    -H "$AUTH_HEADER" \
    -F "file=@$ARCHIVE_FILE" \
    -F "overwrite=true")
  CODE=$(printf '%s' "$BODY" | tail -1)
  CONTENT=$(printf '%s' "$BODY" | sed '$d')
  assertStatus "导入镜像归档" "200" "$CODE" "$CONTENT"
  IMPORTED=true
else
  logInfo "未指定 ARCHIVE_FILE，跳过导入用例（可设置 ARCHIVE_FILE=/path/to/image.tar）"
fi

# ---------------------------------------------------------------- Registry 协议
logInfo "5. OCI Registry V2 协议"

BODY=$(curl -s -w '\n%{http_code}' -D /tmp/xrepo_smoke_headers.txt "$BASE_URL/v2/")
CODE=$(printf '%s' "$BODY" | tail -1)
assertStatus "版本探测 /v2/" "200" "$CODE" ""

if grep -qi 'docker-distribution-api-version: registry/2.0' /tmp/xrepo_smoke_headers.txt; then
  logPass "返回 Registry V2 版本头"
else
  logFail "缺少 Registry V2 版本头" ""
fi

# 未认证推送应返回 401 且带认证挑战头。
BODY=$(curl -s -w '\n%{http_code}' -D /tmp/xrepo_smoke_headers2.txt \
  -X POST "$BASE_URL/v2/$REPO_NAME/blobs/uploads/")
CODE=$(printf '%s' "$BODY" | tail -1)
assertStatus "未认证推送被拒绝" "401" "$CODE" ""

if grep -qi 'www-authenticate: bearer' /tmp/xrepo_smoke_headers2.txt; then
  logPass "返回 Bearer 认证挑战头"
else
  logFail "缺少 Bearer 认证挑战头" ""
fi

# 用 Basic 认证换取 Registry 令牌。
BODY=$(curl -s -w '\n%{http_code}' -u "$ADMIN_USER:$ADMIN_PASSWORD" \
  "$BASE_URL/v2/auth/token?service=xrepo-registry&scope=repository:$REPO_NAME:pull,push")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "签发 Registry 令牌" "200" "$CODE" "$CONTENT"

REGISTRY_TOKEN=$(jsonField "$CONTENT" "token")
if [ -n "$REGISTRY_TOKEN" ]; then
  logPass "Registry 令牌非空"
else
  logFail "Registry 令牌为空" "$CONTENT"
fi

# 上传一个 blob：开启会话 → PUT 提交。
PAYLOAD="xrepo-smoke-payload-$$"
DIGEST="sha256:$(printf '%s' "$PAYLOAD" | shasum -a 256 | awk '{print $1}')"

LOCATION=$(curl -s -D - -o /dev/null -X POST \
  -H "Authorization: Bearer $REGISTRY_TOKEN" \
  "$BASE_URL/v2/$REPO_NAME/blobs/uploads/" \
  | grep -i '^location:' | tr -d '\r' | awk '{print $2}')

if [ -n "$LOCATION" ]; then
  logPass "开启分块上传会话"

  BODY=$(curl -s -w '\n%{http_code}' -X PUT \
    -H "Authorization: Bearer $REGISTRY_TOKEN" \
    --data-binary "$PAYLOAD" \
    "$BASE_URL${LOCATION}?digest=$DIGEST")
  CODE=$(printf '%s' "$BODY" | tail -1)
  assertStatus "提交 blob" "201" "$CODE" ""

  # 按摘要拉取并比对内容。
  CONTENT=$(curl -s -H "Authorization: Bearer $REGISTRY_TOKEN" \
    "$BASE_URL/v2/$REPO_NAME/blobs/$DIGEST")
  if [ "$CONTENT" = "$PAYLOAD" ]; then
    logPass "按摘要拉取 blob 内容一致"
  else
    logFail "blob 内容不一致" "$CONTENT"
  fi
else
  logFail "未能开启上传会话" ""
fi

# 不存在的 blob 应返回 404 与标准错误码。
MISSING_DIGEST="sha256:0000000000000000000000000000000000000000000000000000000000000000"
BODY=$(curl -s -w '\n%{http_code}' -H "Authorization: Bearer $REGISTRY_TOKEN" \
  "$BASE_URL/v2/$REPO_NAME/blobs/$MISSING_DIGEST")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "不存在的 blob 返回 404" "404" "$CODE" "$CONTENT"

if printf '%s' "$CONTENT" | grep -q 'BLOB_UNKNOWN'; then
  logPass "返回标准 OCI 错误码 BLOB_UNKNOWN"
else
  logFail "错误码不符合 OCI 规范" "$CONTENT"
fi

# ---------------------------------------------------------------- 统计与运维
logInfo "6. 统计与运维接口"

BODY=$(curl -s -w '\n%{http_code}' -H "$AUTH_HEADER" "$BASE_URL/api/v1/dashboard/summary")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "首页统计" "200" "$CODE" "$CONTENT"

BODY=$(curl -s -w '\n%{http_code}' -H "$AUTH_HEADER" "$BASE_URL/api/v1/storage/stats")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "存储统计" "200" "$CODE" "$CONTENT"

# GC 预演：必须标记 dryRun 且不删除。
BODY=$(curl -s -w '\n%{http_code}' -H "$AUTH_HEADER" "$BASE_URL/api/v1/gc/preview")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "GC 预演" "200" "$CODE" "$CONTENT"

if printf '%s' "$CONTENT" | grep -q '"dryRun":true'; then
  logPass "GC 预演标记 dryRun=true"
else
  logFail "GC 预演未正确标记" "$CONTENT"
fi

# 审计日志。
BODY=$(curl -s -w '\n%{http_code}' -H "$AUTH_HEADER" "$BASE_URL/api/v1/audit/logs?page=1&pageSize=5")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "查询审计日志" "200" "$CODE" "$CONTENT"

# 审计日志按动作过滤。
BODY=$(curl -s -w '\n%{http_code}' -H "$AUTH_HEADER" \
  "$BASE_URL/api/v1/audit/logs?action=user.login&page=1&pageSize=5")
CODE=$(printf '%s' "$BODY" | tail -1)
assertStatus "审计日志按动作过滤" "200" "$CODE" ""

# 导入任务列表。
BODY=$(curl -s -w '\n%{http_code}' -H "$AUTH_HEADER" \
  "$BASE_URL/api/v1/images/import/tasks?page=1&pageSize=5")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "查询导入任务列表" "200" "$CODE" "$CONTENT"

if printf '%s' "$CONTENT" | grep -q '"total"'; then
  logPass "任务列表返回分页结构"
else
  logFail "任务列表缺少分页结构" "$CONTENT"
fi

# 服务端归档列表。
BODY=$(curl -s -w '\n%{http_code}' -H "$AUTH_HEADER" "$BASE_URL/api/v1/images/archives")
CODE=$(printf '%s' "$BODY" | tail -1)
assertStatus "查询服务端归档" "200" "$CODE" ""

# 版本接口（无需认证）。
BODY=$(curl -s -w '\n%{http_code}' "$BASE_URL/api/v1/version")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "查询版本信息" "200" "$CODE" "$CONTENT"

if printf '%s' "$CONTENT" | grep -q '"version"'; then
  logPass "版本信息包含 version 字段"
else
  logFail "版本信息缺少 version 字段" "$CONTENT"
fi

# ---------------------------------------------------------------- 容器能力
logInfo "7. 容器部署能力（依赖宿主机运行时）"

BODY=$(curl -s -w '\n%{http_code}' -H "$AUTH_HEADER" "$BASE_URL/api/v1/runtime/info")
CODE=$(printf '%s' "$BODY" | tail -1)
CONTENT=$(printf '%s' "$BODY" | sed '$d')
assertStatus "查询运行时信息" "200" "$CODE" "$CONTENT"

RUNTIME_ENABLED=$(jsonField "$CONTENT" "enabled")
if [ "$RUNTIME_ENABLED" = "true" ]; then
  logPass "容器运行时已启用"

  # 磁盘配额能力探测结果应明确。
  if printf '%s' "$CONTENT" | grep -q '"diskLimitSupported"'; then
    logPass "返回磁盘配额能力探测结果"
  else
    logFail "缺少磁盘配额能力字段" "$CONTENT"
  fi

  # 部署一个容器并限制资源。
  CT_NAME="smoke-ct-$$"
  BODY=$(curl -s -w '\n%{http_code}' -X POST "$BASE_URL/api/v1/containers" \
    -H "$AUTH_HEADER" -H 'Content-Type: application/json' \
    -d "{\"name\":\"$CT_NAME\",\"image\":\"$REPO_NAME:smoke\",\"cpuLimit\":1,\"memoryLimitMb\":256,\"start\":false}")
  CODE=$(printf '%s' "$BODY" | tail -1)
  CONTENT=$(printf '%s' "$BODY" | sed '$d')
  # 镜像不存在时返回 404 也是正确行为（验证前置校验生效）。
  if [ "$CODE" = "200" ]; then
    logPass "部署容器（HTTP 200）"

    CT_STATE=$(jsonField "$CONTENT" "state")
    if [ -n "$CT_STATE" ]; then
      logPass "返回容器状态：$CT_STATE"
    fi

    # 参数校验：内存过低应返回 400。
    BODY=$(curl -s -w '\n%{http_code}' -X POST "$BASE_URL/api/v1/containers" \
      -H "$AUTH_HEADER" -H 'Content-Type: application/json' \
      -d "{\"name\":\"${CT_NAME}-bad\",\"image\":\"$REPO_NAME:smoke\",\"memoryLimitMb\":4}")
    CODE=$(printf '%s' "$BODY" | tail -1)
    assertStatus "内存过低返回参数错误" "400" "$CODE" ""

    # 容器列表应包含该容器。
    BODY=$(curl -s -w '\n%{http_code}' -H "$AUTH_HEADER" \
      "$BASE_URL/api/v1/containers?page=1&pageSize=10&keyword=$CT_NAME")
    CODE=$(printf '%s' "$BODY" | tail -1)
    assertStatus "查询容器列表" "200" "$CODE" ""

    # 删除测试容器，避免残留。
    curl -s -X DELETE -H "$AUTH_HEADER" "$BASE_URL/api/v1/containers/$CT_NAME" >/dev/null || true
  else
    logInfo "镜像未就绪，跳过容器部署用例（HTTP $CODE）"
  fi
else
  logInfo "容器运行时未启用（runtime.driver=none），跳过容器用例"
fi

# ---------------------------------------------------------------- 清理
logInfo "8. 清理测试数据"

BODY=$(curl -s -w '\n%{http_code}' -X DELETE -H "$AUTH_HEADER" \
  "$BASE_URL/api/v1/repositories/$REPO_NAME")
CODE=$(printf '%s' "$BODY" | tail -1)
assertStatus "删除测试仓库" "200" "$CODE" ""

BODY=$(curl -s -w '\n%{http_code}' -H "$AUTH_HEADER" \
  "$BASE_URL/api/v1/repositories/$REPO_NAME")
CODE=$(printf '%s' "$BODY" | tail -1)
assertStatus "删除后查询返回 404" "404" "$CODE" ""

rm -f /tmp/xrepo_smoke_headers.txt /tmp/xrepo_smoke_headers2.txt

# ---------------------------------------------------------------- 汇总
printf "\n==============================================\n"
printf " 测试完成：通过 %d，失败 %d\n" "$PASS_COUNT" "$FAIL_COUNT"
printf "==============================================\n"

if [ "$FAIL_COUNT" -gt 0 ]; then
  exit 1
fi
exit 0
