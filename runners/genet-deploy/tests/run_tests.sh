#!/bin/bash
# =============================================================================
# service-deploy 内置 Runner 冒烟测试（stub Genet，不依赖真实集群 / genet-local）
#
# 覆盖路径（execution §9.3 / 任务验收）：
#   S1 ready           ：GET 404 → POST 202 → 轮询 → deployed+endpoint ready
#                        → exports 四件套 + deploy-state phase=ready，exit 0
#   S2 幂等恢复        ：GET 200（release 已存在）→ 直接轮询，绝不重发 POST
#   S3 POST 400 冲突   ：GET 404 → POST 400(protected metadata) → GET 复核当幂等成功
#                        → 404 宽限窗内 accepted → 可见后 ready
#   S4 blocked（helm） ：release failed（D-47 折叠）→ DEPLOY_BLOCKED，exit 1
#   S5 blocked（endpoint）：deployed 但 endpoint.status=blocked → DEPLOY_BLOCKED，exit 1
#   —   S6 窗口用尽        ：Genet 不可达/未就绪 + AG_DEPLOY_TIMEOUT 用尽 → DEPLOY_BLOCKED(timeout)，exit 1
#   S7 缺部署描述      ：三通道皆无 → 退出码 2（§5.3/§5.8）
#   S8 空部署描述      ：values/templatePath 全空 → 退出码 2（参数预检，不发请求）
#   S11 缺 service.role ：stack values 缺 service.role → block 模式 exit 2（issue #244 预检）
#   S12 roles 无 ports  ：roles 未声明任何 ports → block 模式 exit 2（issue #244 预检）
#   S13 嵌套 role 诱饵  ：values-check 精确解析（docker）；native 回退启发式
#   S14 缺 service.role + 默认 warn → 告警继续（issue #303）
#   S15/16 无缩进块序列  ：默认 warn / block 都正常解析（issue #303）
#   S17/18 锚点/别名    ：values-check ok=false → 回退启发式（issue #303）
#
# 每个 case 断言 deploy-state.json：
#   1. python -c "import json;json.load(...)" 可解析（任务验收口径）；
#   2. tests/validate_deploystate.py 通过（逐条对齐 deploystate.Parse/validate）。
#
# 运行方式（自动选择）：
#   - native：宿主机有 bash+curl+jq（jq>=1.6，--rawfile）→ 直接跑 run.sh；
#   - docker：否则构建 build/Dockerfile（argus-service-deploy:dev）并在容器内跑
#     （容器经 host.docker.internal 访问宿主上的 stub）。
# 用法：bash runners/service-deploy/tests/run_tests.sh
# =============================================================================
set -uo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
DEPLOY_DIR="$(cd "${HERE}/.." && pwd)"
DEPLOY_IMAGE="${DEPLOY_IMAGE:-argus-service-deploy:dev}"
TOKEN="stub-genet-key"

# ---- 依赖与模式 --------------------------------------------------------------
# 注意：Windows 的 python3 可能是 Microsoft Store 别名（存在但不可用），必须实际验证。
PY=""
for cand in python python3 py; do
  cand_path="$(command -v "${cand}" 2>/dev/null || true)"
  if [ -n "${cand_path}" ] && "${cand_path}" -c "import json" >/dev/null 2>&1; then PY="${cand_path}"; break; fi
done
[ -n "${PY}" ] || { echo "需要可用的 python（stub 与断言用）"; exit 1; }
HAVE_JQ=0; HAVE_CURL=0
command -v jq   >/dev/null 2>&1 && HAVE_JQ=1
command -v curl >/dev/null 2>&1 && HAVE_CURL=1
MODE=""
if [ "${HAVE_JQ}" -eq 1 ] && [ "${HAVE_CURL}" -eq 1 ]; then
  MODE="native"
elif command -v docker >/dev/null 2>&1; then
  MODE="docker"
else
  echo "需要（bash+curl+jq）原生运行，或 docker 运行；二者皆缺。" >&2
  exit 1
fi

WORK="$(mktemp -d "${TMPDIR:-/tmp}/svc-deploy-tests.XXXXXX")"
PASS=0; FAIL=0; STUB_PID=""; STUB_PORT=""

cleanup() {
  [ -n "${STUB_PID}" ] && kill "${STUB_PID}" 2>/dev/null
  rm -rf "${WORK}" 2>/dev/null
}
trap cleanup EXIT

ok()  { printf '  [PASS] %s\n' "$1"; PASS=$((PASS + 1)); }
bad() { printf '  [FAIL] %s\n' "$1"; FAIL=$((FAIL + 1)); }
check_eq() { # desc want got
  if [ "$3" = "$2" ]; then ok "$1"; else bad "$1（want=[$2] got=[$3]）"; fi
}
check_contains() { # desc needle haystack
  case "$3" in *"$2"*) ok "$1" ;; *) bad "$1（未包含 [$2]）" ;; esac
}

# jf FILE EXPR —— 用 python 当断言用 jq（宿主机可能没有 jq）
jf() {
  "${PY}" -c '
import json, sys
d = json.load(open(sys.argv[1], encoding="utf-8"))
x = eval(sys.argv[2])
if isinstance(x, (dict, list)):
    print(json.dumps(x, ensure_ascii=False))
elif x is None:
    print("null")
else:
    print(x)
' "$1" "$2" 2>/dev/null
}

start_stub() { # start_stub <case名> [stub 参数...]
  local case_name="$1"; shift
  "$PY" "${HERE}/stub_genet.py" --token "${TOKEN}" "$@" >"${WORK}/stub-${case_name}.log" 2>&1 &
  STUB_PID=$!
  STUB_PORT=""
  local i port
  for i in $(seq 1 50); do
    port="$(sed -n 's/^STUB_PORT=//p' "${WORK}/stub-${case_name}.log" | head -n 1)"
    if [ -n "${port}" ]; then STUB_PORT="${port}"; break; fi
    sleep 0.1
  done
  if [ -z "${STUB_PORT}" ]; then
    echo "stub 启动失败（case=${case_name}）"; cat "${WORK}/stub-${case_name}.log"; exit 1
  fi
  for i in $(seq 1 50); do
    curl -s -o /dev/null --max-time 1 "http://127.0.0.1:${STUB_PORT}/__counters" && break
    sleep 0.1
  done
}
stop_stub() { [ -n "${STUB_PID}" ] && kill "${STUB_PID}" 2>/dev/null && wait "${STUB_PID}" 2>/dev/null; STUB_PID=""; }

counters() { curl -s --max-time 3 "http://127.0.0.1:${STUB_PORT}/__counters"; }
counter()  { counters | "${PY}" -c 'import json,sys; print(json.load(sys.stdin)["counters"][sys.argv[1]])' "$1" 2>/dev/null; }

# releaseName 派生（与 run.sh / domain.ReleaseName 同式，断言确定性）
relname() { printf 'arg-%s' "$(printf '%s' "$1:$2" | sha256sum | cut -c1-12)"; }

BASE_URL=""   # runner 视角的 stub 地址（docker 用 host.docker.internal）

# run_deploy <case名> <params文件|空> <task_id> [KEY=VAL ...] —— 跑一次 runner，回传 RC
run_deploy() {
  local case_name="$1" params="$2" task_id="$3"; shift 3
  local out="${WORK}/${case_name}/out"
  mkdir -p "${out}"
  local rc=0
  if [ "${MODE}" = "docker" ]; then
    local args=(-e "AG_TASK_ID=${task_id}" -e "AG_ATTEMPT=1" -e "AG_RUNNER_SEQ=1"
                -e "AG_OUTPUT_DIR=/workspace/output"
                -e "AG_GENET_BASE_URL=${BASE_URL}" -e "GENET_API_KEY=${TOKEN}"
                -e "AG_DEPLOY_POLL_FAST_INTERVAL=1")
    local kv
    for kv in "$@"; do args+=(-e "${kv}"); done
    # Git Bash 下 -v /tmp/... 会被 MSYS 路径改写吞掉：统一转成 Windows 混合形式（C:/...）
    local out_host="${out}" params_host="${params}"
    if command -v cygpath >/dev/null 2>&1; then
      out_host="$(cygpath -m "${out}")"
      [ -n "${params_host}" ] && params_host="$(cygpath -m "${params_host}")"
    fi
    [ -n "${params_host}" ] && args+=(-v "${params_host}:/workspace/input/params.yaml:ro")
    # MSYS 自动路径转换会破坏挂载参数（容器写进被调包的目标）→ 仅对 docker run 禁用；
    # 挂载路径已用 cygpath -m 显式转成 Windows 形式，build 等其他 docker 调用不受影响。
    MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL="*" docker run --rm "${args[@]}" \
      -v "${out_host}:/workspace/output" "${DEPLOY_IMAGE}" || rc=$?
  else
    local envs=(AG_TASK_ID="${task_id}" AG_ATTEMPT=1 AG_RUNNER_SEQ=1 AG_OUTPUT_DIR="${out}"
                AG_GENET_BASE_URL="${BASE_URL}" GENET_API_KEY="${TOKEN}"
                AG_DEPLOY_POLL_FAST_INTERVAL=1)
    local kv
    for kv in "$@"; do envs+=("${kv}"); done
    [ -n "${params}" ] && envs+=(AG_PARAMS_FILE="${params}")
    env "${envs[@]}" bash "${DEPLOY_DIR}/run.sh" || rc=$?
  fi
  RUN_OUT_DIR="${out}"
  return "${rc}"
}

# assert_state <case名> <期望phase> <期望failure.code|none> —— json.load + Parse 等价校验
assert_state() {
  local case_name="$1" want_phase="$2" want_failure="$3"
  local f="${WORK}/${case_name}/out/deploy-state.json"
  if [ ! -s "$f" ]; then bad "${case_name}: deploy-state.json 缺失或为空"; return 1; fi
  # 任务验收口径：python -c "import json;json.load(...)" 可解析（路径走 argv，勿内嵌字符串——
  # 内嵌时 Git Bash 的 MSYS 路径转换不会生效，Windows python 会打不开 /tmp/... 形态的路径）。
  if "${PY}" -c "import json,sys;json.load(open(sys.argv[1],encoding='utf-8'))" "$f" >/dev/null 2>&1; then
    ok "${case_name}: deploy-state.json 可被 json.load 解析"
  else
    bad "${case_name}: deploy-state.json 不是合法 JSON"
  fi
  local vout; vout="$("${PY}" "${HERE}/validate_deploystate.py" "$f" 2>&1)"
  if [ $? -eq 0 ]; then ok "${case_name}: ${vout}"; else bad "${case_name}: ${vout}"; fi
  check_eq "${case_name}: phase=${want_phase}" "${want_phase}" "$(jf "$f" 'd["phase"]')"
  local got_failure
  got_failure="$(jf "$f" '(d.get("failure") or {}).get("code", "none")')"
  check_eq "${case_name}: failure.code=${want_failure}" "${want_failure}" "${got_failure}"
}

echo "== service-deploy 冒烟测试（mode=${MODE}）=="

if [ "${MODE}" = "docker" ]; then
  echo "-- 构建 ${DEPLOY_IMAGE}（build/Dockerfile，上下文=Runner 根目录）"
  # Git Bash（MSYS）会把 /d/... 形态的路径改写进 docker 参数——构建上下文同样要用
  # Windows 混合形式（与下方 run 阶段的 cygpath 处理同因，实测 /mnt/d/... 会被 docker 拒绝）。
  local_deploy_dir="${DEPLOY_DIR}"
  if command -v cygpath >/dev/null 2>&1; then local_deploy_dir="$(cygpath -m "${DEPLOY_DIR}")"; fi
  if ! docker build -q -f "${DEPLOY_DIR}/build/Dockerfile" -t "${DEPLOY_IMAGE}" "${local_deploy_dir}" >/dev/null 2>&1; then
    echo "   默认源构建失败，改用清华 apk 镜像重试（网络环境旋钮 APK_MIRROR）"
    docker build -q --build-arg APK_MIRROR=https://mirrors.tuna.tsinghua.edu.cn/alpine \
      -f "${DEPLOY_DIR}/build/Dockerfile" -t "${DEPLOY_IMAGE}" "${local_deploy_dir}" >/dev/null || {
      echo "镜像构建失败"; exit 1; }
  fi
fi

# ---- 部署描述 fixture（Genet 部署描述原文；values 透传）------------------------
PARAMS="${WORK}/params.yaml"
cat > "${PARAMS}" <<'EOF'
# Genet 部署描述（原文透传为 values）
replicaCount: 1
model: Qwen3-32B
model_path: /models/Qwen3-32B
package_type: stack
service:
  role: mock-llm
  type: ClusterIP
  port: 18080
EOF
EMPTY_PARAMS="${WORK}/params-empty.yaml"
: > "${EMPTY_PARAMS}"

# ============== S1 ready ==============
echo "-- S1 ready：POST 202 → 轮询 → ready（exports 四件套）"
CASE="s1"; start_stub "${CASE}" --ready-after 0
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
RN="$(relname t-s1 1)"
run_deploy "${CASE}" "${PARAMS}" "t-s1" "AG_DEPLOY_TIMEOUT=60"; RC=$?
check_eq "S1: exit=0" "0" "${RC}"
E="${RUN_OUT_DIR}/exports.env"
for k in AG_SERVED_URL AG_SERVED_MODEL_NAME AG_MODEL_PATH AG_DEPLOY_REF; do
  grep -q "^${k}=" "${E}" 2>/dev/null && ok "S1: exports.env 含 ${k}" || bad "S1: exports.env 缺 ${k}"
done
check_eq "S1: AG_SERVED_URL（Genet 返回值原样）" \
  "http://${RN}-mock-llm.argus-svc.svc:18080/v1" "$(sed -n 's/^AG_SERVED_URL=//p' "${E}" 2>/dev/null)"
check_eq "S1: AG_SERVED_MODEL_NAME" "Qwen3-32B" "$(sed -n 's/^AG_SERVED_MODEL_NAME=//p' "${E}" 2>/dev/null)"
check_eq "S1: AG_MODEL_PATH（描述字段）" "/models/Qwen3-32B" "$(sed -n 's/^AG_MODEL_PATH=//p' "${E}" 2>/dev/null)"
check_eq "S1: AG_DEPLOY_REF（ns/releaseName）" "argus-svc/${RN}" "$(sed -n 's/^AG_DEPLOY_REF=//p' "${E}" 2>/dev/null)"
assert_state "${CASE}" "ready" "none"
F="${RUN_OUT_DIR}/deploy-state.json"
check_eq "S1: deploy-state.release_name" "${RN}" "$(jf "$F" 'd["release_name"]')"
check_eq "S1: deploy-state.genet_status=deployed" "deployed" "$(jf "$F" 'd["genet_status"]')"
check_eq "S1: deploy-state.endpoint_status=ready" "ready" "$(jf "$F" 'd["endpoint_status"]')"
check_eq "S1: queue.position 恒 null（D-46）" "null" "$(jf "$F" 'd["queue"]["position"]')"
check_eq "S1: deploy-state.exports 与 exports.env 四件套一致" "4" "$(jf "$F" 'len(d["exports"])')"
check_contains "S1: label_selector" "helm-release-name=${RN}" "$(jf "$F" 'd["label_selector"]')"
check_eq "S1: POST 恰好 1 次" "1" "$(counter post_install)"
stop_stub

# ============== S2 幂等恢复（GET 200，不重发 POST）==============
echo "-- S2 幂等恢复：release 已存在（GET 200）→ 直接轮询，绝不 POST"
CASE="s2"; RN="$(relname t-s2 1)"
start_stub "${CASE}" --preinstall "${RN}"
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "${PARAMS}" "t-s2" "AG_DEPLOY_TIMEOUT=60"; RC=$?
check_eq "S2: exit=0" "0" "${RC}"
check_eq "S2: 未发 POST（幂等恢复）" "0" "$(counter post_install)"
assert_state "${CASE}" "ready" "none"
stop_stub

# ============== S3 POST 400 冲突 → GET 复核幂等 ==============
echo "-- S3 POST 400(protected metadata) → GET 复核当幂等 → 宽限窗后 ready"
CASE="s3"; RN="$(relname t-s3 1)"
start_stub "${CASE}" --preinstall "${RN}" --delayed-visible 4
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "${PARAMS}" "t-s3" "AG_DEPLOY_TIMEOUT=60"; RC=$?
check_eq "S3: exit=0" "0" "${RC}"
check_eq "S3: POST 恰好 1 次（400 后不再重发）" "1" "$(counter post_install)"
assert_state "${CASE}" "ready" "none"
stop_stub

# ============== S4 blocked（helm failed，D-47 折叠）==============
echo "-- S4 blocked：release failed → DEPLOY_BLOCKED"
CASE="s4"; start_stub "${CASE}" --fail-after 3
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
RN="$(relname t-s4 1)"
run_deploy "${CASE}" "${PARAMS}" "t-s4" "AG_DEPLOY_TIMEOUT=60"; RC=$?
check_eq "S4: exit=1" "1" "${RC}"
assert_state "${CASE}" "blocked" "DEPLOY_BLOCKED"
F="${RUN_OUT_DIR}/deploy-state.json"
check_eq "S4: genet_status=failed（原值保留）" "failed" "$(jf "$F" 'd["genet_status"]')"
check_contains "S4: failure.message 带 releaseName 上下文" "${RN}" "$(jf "$F" 'd["failure"]["message"]')"
stop_stub

# ============== S5 blocked（endpoint.status=blocked）==============
echo "-- S5 blocked：deployed 但 endpoint blocked → DEPLOY_BLOCKED"
CASE="s5"; start_stub "${CASE}" --ready-after 1 --endpoint-blocked
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "${PARAMS}" "t-s5" "AG_DEPLOY_TIMEOUT=60"; RC=$?
check_eq "S5: exit=1" "1" "${RC}"
assert_state "${CASE}" "blocked" "DEPLOY_BLOCKED"
F="${RUN_OUT_DIR}/deploy-state.json"
check_eq "S5: genet_status=deployed 且 endpoint_status=blocked" "deployed|blocked" \
  "$(jf "$F" 'd["genet_status"]+"|"+d["endpoint_status"]')"
stop_stub

# ============== S6 窗口用尽 → DEPLOY_BLOCKED(timeout) ==============
echo "-- S6 窗口用尽：AG_DEPLOY_TIMEOUT 用尽 → DEPLOY_BLOCKED(reason=timeout)"
CASE="s6"
run_deploy "${CASE}" "${PARAMS}" "t-s6" "AG_DEPLOY_TIMEOUT=3" "AG_GENET_BASE_URL=http://127.0.0.1:9"; RC=$?
check_eq "S6: exit=1" "1" "${RC}"
assert_state "${CASE}" "blocked" "DEPLOY_BLOCKED"
F="${RUN_OUT_DIR}/deploy-state.json"
check_eq "S6: failure.reason=timeout" "timeout" "$(jf "$F" 'd["failure"]["reason"]')"
stop_stub

# ============== S7 缺部署描述 → 退出码 2 ==============
echo "-- S7 缺部署描述（三通道皆无）→ exit 2"
CASE="s7"; start_stub "${CASE}"
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "" "t-s7" "AG_DEPLOY_TIMEOUT=10"; RC=$?
check_eq "S7: exit=2（参数错误，任何执行动作前）" "2" "${RC}"
check_eq "S7: 未发任何 POST" "0" "$(counter post_install)"
stop_stub

# ============== S8 空部署描述 → 退出码 2 ==============
echo "-- S8 空部署描述（values/templatePath 全空）→ exit 2"
CASE="s8"; start_stub "${CASE}"
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "${EMPTY_PARAMS}" "t-s8" "AG_DEPLOY_TIMEOUT=10"; RC=$?
check_eq "S8: exit=2" "2" "${RC}"
check_eq "S8: 未发任何 POST（参数预检拦截，§9.2）" "0" "$(counter post_install)"
stop_stub

# ============== S11 stack 缺 service.role → 退出码 2（issue #244 预检）==============
echo "-- S11 stack values 缺 service.role → exit 2（Genet 不会生成 <release>-api，endpoint 永远 pending）"
NOSVC_PARAMS="${WORK}/params-no-service-role.yaml"
cat > "${NOSVC_PARAMS}" <<'EOF'
replicaCount: 1
model: Qwen3-32B
package_type: stack
gang:
  - prefill
EOF
CASE="s11"; start_stub "${CASE}"
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "${NOSVC_PARAMS}" "t-s11" "AG_DEPLOY_TIMEOUT=10" "AG_DEPLOY_PRECHECK=block"; RC=$?
check_eq "S11: exit=2" "2" "${RC}"
check_eq "S11: 未发任何请求（POST 之前拦截）" "0" "$(counter post_install)"
assert_state "${CASE}" "blocked" "DEPLOY_FAILED"
check_contains "S11: 报错写明 service.role" "service.role"     "$(jf "${RUN_OUT_DIR}/deploy-state.json" 'd["failure"]["message"]')"
stop_stub

# ============== S12 roles 无任何 ports → 退出码 2（issue #244 预检）==============
echo "-- S12 roles 未声明 ports → exit 2（无 HTTP 端口就没有可暴露的 Service）"
NOPORT_PARAMS="${WORK}/params-no-ports.yaml"
cat > "${NOPORT_PARAMS}" <<'EOF'
roles:
  - name: engine
    image: example/vllm-ascend:dev
    script: /uc-stack/engine.sh
service:
  role: engine
EOF
CASE="s12"; start_stub "${CASE}"
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "${NOPORT_PARAMS}" "t-s12" "AG_DEPLOY_TIMEOUT=10" "AG_DEPLOY_PRECHECK=block"; RC=$?
check_eq "S12: exit=2" "2" "${RC}"
check_eq "S12: 未发任何请求（POST 之前拦截）" "0" "$(counter post_install)"
assert_state "${CASE}" "blocked" "DEPLOY_FAILED"
stop_stub

# ============== S13 values-check 精确解析：嵌套 annotations.role 不是 service.role（issue #244）==============
# 行级启发式会把 service 块里嵌套的 annotations.role 误当已声明（放行 → 空转）；
# 镜像里的 values-check（Go YAML 子集解析器）必须拦下它。native 模式没有二进制，
# 走启发式回退（此时用例预期退化为 exit 0），故仅 docker 模式断言。
echo "-- S13 嵌套 annotations.role 诱饵 → values-check 精确拦截（exit 2）"
DECOY_PARAMS="${WORK}/params-decoy.yaml"
cat > "${DECOY_PARAMS}" <<'EOF'
package_type: stack
service:
  type: ClusterIP
  annotations:
    role: my-annotation
roles:
  - name: engine
    http:
      ports:
        - port: 80
EOF
CASE="s13"; start_stub "${CASE}"
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "${DECOY_PARAMS}" "t-s13" "AG_DEPLOY_TIMEOUT=10" "AG_DEPLOY_PRECHECK=block"; RC=$?
if [ "${MODE}" = "docker" ]; then
  check_eq "S13(docker): exit=2" "2" "${RC}"
  check_eq "S13(docker): 未发任何请求" "0" "$(counter post_install)"
  assert_state "${CASE}" "blocked" "DEPLOY_FAILED"
else
  check_eq "S13(native): 启发式回退放行 → exit 0（记录在案，不视为缺陷）" "0" "${RC}"
fi
stop_stub

# ============== S14 默认 warn：缺 service.role 只告警，不拦截（issue #303）==============
echo "-- S14 缺 service.role + 默认 warn → 告警但继续部署（exit 0）"
CASE="s14"; start_stub "${CASE}"
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "${NOSVC_PARAMS}" "t-s14" "AG_DEPLOY_TIMEOUT=60"; RC=$?
check_eq "S14: exit=0（默认 warn 不拦）" "0" "${RC}"
check_eq "S14: 已发 POST（继续部署）" "1" "$(counter post_install)"
check_contains "S14: 日志有 warn 提示" "AG_DEPLOY_PRECHECK=warn" "$(cat "${RUN_OUT_DIR}/logs/deploy.log" 2>/dev/null)"
assert_state "${CASE}" "ready" "none"
stop_stub

# ============== S15 无缩进块序列：默认 warn 不误杀（issue #303）==============
echo "-- S15 roles/containers 与父键同列 → 默认 warn 正常解析（exit 0）"
UNINDENTED_PARAMS="${WORK}/params-unindented.yaml"
cat > "${UNINDENTED_PARAMS}" <<'EOF'
environment:
  podTemplate:
    spec:
      containers:
      - name: main
roles:
- name: engine
  http:
    ports:
    - port: 80
service:
  role: engine
  type: ClusterIP
  port: 80
EOF
CASE="s15"; start_stub "${CASE}"
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "${UNINDENTED_PARAMS}" "t-s15" "AG_DEPLOY_TIMEOUT=60"; RC=$?
check_eq "S15: exit=0" "0" "${RC}"
check_eq "S15: 已发 POST" "1" "$(counter post_install)"
check_eq "S15: 不应误报缺 service.role" "0" "$(grep -c 'values 未声明 service.role' "${RUN_OUT_DIR}/logs/deploy.log" 2>/dev/null || true)"
assert_state "${CASE}" "ready" "none"
stop_stub

# ============== S16 无缩进块序列 + block：解析器必须支持（issue #303）==============
echo "-- S16 无缩进块序列 + AG_DEPLOY_PRECHECK=block → 仍 exit 0（不误杀）"
CASE="s16"; start_stub "${CASE}"
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "${UNINDENTED_PARAMS}" "t-s16" "AG_DEPLOY_TIMEOUT=60" "AG_DEPLOY_PRECHECK=block"; RC=$?
check_eq "S16: exit=0（block 模式也不误杀）" "0" "${RC}"
check_eq "S16: 已发 POST" "1" "$(counter post_install)"
assert_state "${CASE}" "ready" "none"
stop_stub

# ============== S17 锚点/别名：默认 warn 回退启发式（issue #303）==============
echo "-- S17 锚点/别名 → values-check ok=false，回退启发式（exit 0）"
ANCHOR_PARAMS="${WORK}/params-anchor.yaml"
cat > "${ANCHOR_PARAMS}" <<'EOF'
package_type: stack
podDefaults:
  resources: &r
    cpu: '1'
roles:
- name: engine
  http:
    ports:
    - port: 80
service:
  role: engine
  type: ClusterIP
  port: 80
EOF
CASE="s17"; start_stub "${CASE}"
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "${ANCHOR_PARAMS}" "t-s17" "AG_DEPLOY_TIMEOUT=60"; RC=$?
check_eq "S17: exit=0" "0" "${RC}"
check_eq "S17: 已发 POST" "1" "$(counter post_install)"
check_eq "S17: 不应误报缺 service.role" "0" "$(grep -c 'values 未声明 service.role' "${RUN_OUT_DIR}/logs/deploy.log" 2>/dev/null || true)"
assert_state "${CASE}" "ready" "none"
stop_stub

# ============== S18 锚点/别名 + block：回退启发式仍能放行（issue #303）==============
echo "-- S18 锚点/别名 + AG_DEPLOY_PRECHECK=block → 回退启发式（exit 0）"
CASE="s18"; start_stub "${CASE}"
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "${ANCHOR_PARAMS}" "t-s18" "AG_DEPLOY_TIMEOUT=60" "AG_DEPLOY_PRECHECK=block"; RC=$?
check_eq "S18: exit=0" "0" "${RC}"
check_eq "S18: 已发 POST" "1" "$(counter post_install)"
assert_state "${CASE}" "ready" "none"
stop_stub

# ============== S9 roles 模板启发式：脚本体里的模型路径与服务名 ==============
echo "-- S9 roles 模板：MODEL_PATH= 赋值 + --served-model-name（启发式导出）"
ROLES_PARAMS="${WORK}/params-roles.yaml"
cat > "${ROLES_PARAMS}" <<'EOF'
# roles 模板（unified-cache-stack 新版）：模型路径与服务名在脚本体里
roles:
  - name: prefill
    image: example/vllm-ascend:dev
    replicas: 1
    podsPerInstance: 4
    http:
      ports:
        - port: 8100
          servicePort: 80
    script: /uc-stack/prefill.sh
    files:
      /uc-stack/prefill.sh: |
        #!/usr/bin/env bash
        set -eo pipefail
        MODEL_PATH="/mnt/model/GLM-5.3-w8a8c8"   # 权重挂载点
        export HCCL_BUFFSIZE=1024
        exec vllm serve "$MODEL_PATH" \
          --port "$PORT" \
          --served-model-name glm \
          --trust-remote-code
gang:
  - prefill
service:
  role: prefill
EOF
CASE="s9"; RN="$(relname t-s9 1)"
# --model 传 release 名：复现真实 Genet 的 callInfo.model 兜底形态（此时脚本服务名应获胜）
start_stub "${CASE}" --ready-after 0 --model "${RN}"
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "${ROLES_PARAMS}" "t-s9" "AG_DEPLOY_TIMEOUT=60"; RC=$?
check_eq "S9: exit=0" "0" "${RC}"
E="${RUN_OUT_DIR}/exports.env"
check_eq "S9: AG_MODEL_PATH（脚本体 MODEL_PATH=）" "/mnt/model/GLM-5.3-w8a8c8" "$(sed -n 's/^AG_MODEL_PATH=//p' "${E}" 2>/dev/null)"
check_eq "S9: AG_SERVED_MODEL_NAME（--served-model-name 优先于 release 兜底）" "glm" "$(sed -n 's/^AG_SERVED_MODEL_NAME=//p' "${E}" 2>/dev/null)"
assert_state "${CASE}" "ready" "none"
stop_stub

# ============== S9b roles 模板启发式：vllm serve 首参是字面路径 ==============
echo "-- S9b roles 模板：vllm serve 首参为字面路径（M2 回退）"
LIT_PARAMS="${WORK}/params-roles-literal.yaml"
cat > "${LIT_PARAMS}" <<'EOF'
roles:
  - name: prefill
    image: example/vllm-ascend:dev
    http:
      ports:
        - port: 8100
          servicePort: 80
    script: /uc-stack/prefill.sh
    files:
      /uc-stack/prefill.sh: |
        #!/usr/bin/env bash
        exec vllm serve /models/Literal-7B --port "$PORT"
service:
  role: prefill
EOF
CASE="s9b"; start_stub "${CASE}" --ready-after 0
if [ "${MODE}" = "docker" ]; then BASE_URL="http://host.docker.internal:${STUB_PORT}"; else BASE_URL="http://127.0.0.1:${STUB_PORT}"; fi
run_deploy "${CASE}" "${LIT_PARAMS}" "t-s9b" "AG_DEPLOY_TIMEOUT=60"; RC=$?
check_eq "S9b: exit=0" "0" "${RC}"
E="${RUN_OUT_DIR}/exports.env"
check_eq "S9b: AG_MODEL_PATH（serve 首参字面路径）" "/models/Literal-7B" "$(sed -n 's/^AG_MODEL_PATH=//p' "${E}" 2>/dev/null)"
assert_state "${CASE}" "ready" "none"
stop_stub

echo "== 结果：PASS=${PASS} FAIL=${FAIL} =="
[ "${FAIL}" -eq 0 ]
