#!/bin/bash
# =============================================================================
# Argus 内置 Runner: mock-deploy —— 平台常驻 mock 服务接入（role: deploy，仅内置，D-80）
#
# 逻辑拷贝自 exist-deploy（1.0.3 起）并按预设需要裁剪，**独立镜像、独立版本线**
# （D-85 用户裁决 2026-12-02：解除 D-80 的「同镜像」约束——mock 仅仅只是预填，
# 不该与通用接入 runner 版本互相绑架；exist-deploy 每次发版都牵动 mock 重发，
# 内网 1.0.2→1.0.3 连锁升版即痛点）。两份脚本的行为契约保持一致，漂移靠
# registry_test 的镜像断言 + exist-deploy README 的行为矩阵对齐提醒兜住。
# 与 exist-deploy 的差异：无 --list-models 模式（那是目录服务 D-81 的职责，
# 由 exist-deploy 镜像承载）；env 预填含 AG_MODEL_PATH 缺省。
#
# 契约：design/ARCHITECTURE.md §9.1（exist-deploy 行为契约——本 Runner 同源）、
#       §5.3（输入三通道）、§5.8（退出码）、§5.12（导出契约）、§12.4（凭据只走 env）；
#       server/internal/deploystate/deploystate.go（deploy-state.json 的解析 schema）。
#
# 不创建任何集群对象（无 Helm release、无 Pod），只「接入」常驻 mock 服务：
#   1. 读参数（JSONL 单行，三通道：--params-file > $AG_PARAMS_FILE > /workspace/input/params.jsonl）：
#        url                    可选（env AG_ENDPOINT_URL 缺省指向 chart 内置 mock-llm）
#        model_name             可选；**给了直接用，不校验 /models**（1.0.2 同款裁决：
#                               不是所有服务都实现 /models；可用性归 pre_check）；
#                               没给则取列表首项（gpt-zero 首项 gpt-3.5-turbo）
#        model_path             可选；容器内权重路径；env AG_MODEL_PATH 给了缺省
#                               （/models/Qwen3-32B，下游 tokenizer runner 消费）
#        ready_timeout_seconds  可选；就绪窗口，缺省 120
#   2. 探 GET {url}/models：2xx 可达；**401/403 立即失败**（鉴权错不重试）；
#      连接拒绝 / 5xx 在窗口内退避重试。404 的语义按分支：
#      已填 model_name = 可达但未实现 /models，**视为就绪**（WARN）；未填 = 无法自动取
#      模型名，快速失败（DEPLOY_FAILED，提示填 model_name，不白等一个窗口）。
#   3. 写 $AG_OUTPUT_DIR/deploy-state.json（phase=ready、pods 空）与 exports.env 四件套，退出 0
#
# 不声明 clean_runner（无自有资源）→ 平台不注入 clean。
#
# 退出码：0 ready；1 超窗未就绪（DEPLOY_BLOCKED）；2 参数/鉴权错误（DEPLOY_FAILED）。
# =============================================================================
set -euo pipefail

VERSION="1.2.5"
OUT="${AG_OUTPUT_DIR:-/workspace/output}"
mkdir -p "${OUT}/logs" 2>/dev/null || { echo "无法创建输出目录 ${OUT}" >&2; exit 2; }

LOG="${OUT}/logs/deploy.log"
log() { printf '[%s] %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*" | tee -a "${LOG}"; }

command -v curl >/dev/null 2>&1 || { log "缺少 curl"; exit 2; }
command -v jq >/dev/null 2>&1   || { log "缺少 jq"; exit 2; }

START="$(date +%s)"
STATE_FILE="${OUT}/deploy-state.json"
EXPORTS_FILE="${OUT}/exports.env"

num() { case "${1:-}" in ''|*[!0-9]*) printf '0' ;; *) printf '%s' "$(( 10#$1 ))" ;; esac; }

# write_state PHASE REASON FCODE FREASON FMSG —— 原子写 deploy-state.json（temp+rename）。
# FCODE 为空表示无 failure。写失败不中断主流程（平台按「下轮重读」处理，§9.5）。
write_state() {
  local phase="$1" reason="$2" fcode="${3:-}" freason="${4:-}" fmsg="${5:-}"
  local waited; waited="$(num "$(( $(date +%s) - START ))")"
  local tmp; tmp="$(mktemp "${STATE_FILE}.XXXXXX" 2>/dev/null)" || return 0
  if jq -n \
      --arg ph "$phase" --arg reason "$reason" \
      --arg url "${SERVED_URL:-}" --arg model "${MODEL_NAME:-}" \
      --arg mpath "${MODEL_PATH:-}" --arg ref "${DEPLOY_REF:-}" \
      --argjson waited "$waited" \
      --arg fc "$fcode" --arg fr "$freason" --arg fm "$fmsg" \
      '{release_name:"", namespace:"", genet_status:"", endpoint_status:"",
        phase:$ph, reason:$reason, waited_seconds:$waited, label_selector:"",
        pods:[], queue:null,
        exports:{"AG_SERVED_URL":$url, "AG_SERVED_MODEL_NAME":$model,
                 "AG_MODEL_PATH":$mpath, "AG_DEPLOY_REF":$ref},
        failure:(if $fc == "" then null else {code:$fc, reason:$fr, message:$fm} end)}' \
      > "$tmp" 2>>"${LOG}" && mv -f "$tmp" "$STATE_FILE"; then
    return 0
  fi
  rm -f "$tmp" 2>/dev/null || true
  log "WARN: deploy-state.json 写入失败（下轮重写）"
  return 0
}

# --- 参数预检（任何执行动作前完成，§5.8）--------------------------------------
PARAMS_FILE="${AG_PARAMS_FILE:-/workspace/input/params.jsonl}"
if [ "${1:-}" = "--params-file" ] && [ -n "${2:-}" ]; then
  PARAMS_FILE="$2"
fi
line=""
if [ -s "$PARAMS_FILE" ]; then
  line="$(head -n 1 "$PARAMS_FILE")"
fi

# 空输入合法（预设全靠 env 缺省：地址、模型路径都有缺省，模型名自动取首项）；
# 给了就必须是单行 JSON 对象
if [ -n "$line" ] && ! printf '%s' "$line" | jq -e 'type == "object"' >/dev/null 2>&1; then
  log "参数不是合法的 JSON 对象（JSONL 单行）：${line:0:120}"
  exit 2
fi

# jget KEY DEFAULT —— 取字段（缺失 / null / **空输入**都回落缺省）
jget() {
  if [ -z "$line" ]; then
    printf '%s' "$2"
    return 0
  fi
  printf '%s' "$line" | jq -r --arg key "$1" --arg d "$2" \
    'if has($key) and .[$key] != null then (.[$key]|tostring) else $d end' 2>/dev/null \
    || printf '%s' "$2"
}

# url：参数 url > 参数 base_url（兼容旧输入）> env 缺省（chart 内置 mock-llm）
URL="$(jget url "$(jget base_url "${AG_ENDPOINT_URL:-}")")"
MODEL_NAME="$(jget model_name "${AG_ENDPOINT_MODEL:-}")"
MODEL_PATH="$(jget model_path "${AG_MODEL_PATH:-}")"   # 参数 > env 缺省（/models/Qwen3-32B）
READY_TIMEOUT="$(jget ready_timeout_seconds "${AG_DEPLOY_READY_TIMEOUT:-120}")"
POLL_INTERVAL="${AG_DEPLOY_POLL_INTERVAL:-2}"
API_KEY="${ENDPOINT_API_KEY:-}"

case "$READY_TIMEOUT" in ''|*[!0-9]*) log "ready_timeout_seconds 不是非负整数：$READY_TIMEOUT"; exit 2 ;; esac
case "$POLL_INTERVAL" in ''|*[!0-9]*) POLL_INTERVAL=2 ;; esac
[ "$POLL_INTERVAL" -gt 0 ] || POLL_INTERVAL=2

# base_url 去尾斜杠；不带 /v1 时自动补（§5.4.1 公共参数同口径）
URL="${URL%/}"
if [ -z "$URL" ]; then
  log "url 为空（参数与 AG_ENDPOINT_URL 都没给）"
  write_state "blocked" "invalid_url" "DEPLOY_FAILED" "invalid_url" "url 为空"
  exit 2
fi
case "$URL" in
  http://*|https://*) ;;
  *) URL="http://${URL}" ;;
esac
case "$URL" in
  */v1) ;;
  *) URL="${URL}/v1" ;;
esac
SERVED_URL="$URL"
PROBE_URL="${URL}/models"

# AG_DEPLOY_REF：无 release 可引用，用 `service:<host:port>` 标识端点（D-79）
HOSTPORT="$(printf '%s' "$URL" | sed -E 's#^[a-zA-Z]+://##; s#/.*$##')"
DEPLOY_REF="service:${HOSTPORT}"

AUTH=()
if [ -n "$API_KEY" ]; then
  AUTH=(-H "Authorization: Bearer ${API_KEY}")
fi

# extract_models FILE —— 从 /models 应答里取模型名（兼容 {data:[{id}]} / {models:[str]}）
extract_models() {
  jq -r '
    if type != "object" then empty
    else ((.data // .models // []) | .[]) as $m
      | if ($m | type) == "object" then ($m.id // $m.name // empty) else ($m | tostring) end
    end' "$1" 2>/dev/null || true
}

RESP="$(mktemp)"
trap 'rm -f "$RESP"' EXIT

# --- 就绪探测（瞬态都继续等；超窗 DEPLOY_BLOCKED，D-47）------------------------
log "mock-deploy v${VERSION}：探测 ${PROBE_URL}（窗口 ${READY_TIMEOUT}s，间隔 ${POLL_INTERVAL}s；model_name=${MODEL_NAME:-<未填，自动取首项>}）"
deadline=$(( START + READY_TIMEOUT ))
MODELS=""
while :; do
  code="$(curl -sS -o "$RESP" -w '%{http_code}' --connect-timeout 3 --max-time 5 "${AUTH[@]}" "$PROBE_URL" 2>>"${LOG}" || true)"
  [ -n "$code" ] || code="000"
  now="$(date +%s)"
  case "$code" in
    2??)
      if [ -n "$MODEL_NAME" ]; then
        log "服务可达（HTTP ${code}，等待 $(( now - START ))s）；已填 model_name=${MODEL_NAME}，不校验 /models"
      else
        MODELS="$(extract_models "$RESP")"
        log "服务可达（HTTP ${code}，等待 $(( now - START ))s）；/models 返回 $(printf '%s\n' "$MODELS" | sed '/^$/d' | wc -l) 个模型"
      fi
      break ;;
    404)
      # 404 = 服务在应答但没实现 /models。已填 model_name 时它不影响接入
      # （模型名由用户负责，可用性归 pre_check）；未填时拿不到列表，快速失败。
      if [ -n "$MODEL_NAME" ]; then
        log "HTTP 404：服务未实现 /models；已填 model_name=${MODEL_NAME}，视为可达（可用性归 pre_check）"
        break
      fi
      log "HTTP 404：服务未实现 /models，无法自动取模型名 → DEPLOY_FAILED（请填 model_name）"
      write_state "blocked" "models_endpoint_missing" "DEPLOY_FAILED" "models_endpoint_missing" \
        "${PROBE_URL} 返回 404：未实现 /models，自动取模型名需要它——请显式填 model_name"
      exit 2 ;;
    401|403)
      log "鉴权失败（HTTP ${code}）→ DEPLOY_FAILED（不重试）"
      write_state "blocked" "auth_failed" "DEPLOY_FAILED" "auth_failed" \
        "服务返回 HTTP ${code}：检查 ENDPOINT_API_KEY（Task 级 secret）"
      exit 2 ;;
  esac
  if [ "$now" -ge "$deadline" ]; then
    log "超窗未就绪（最后 HTTP ${code}）→ DEPLOY_BLOCKED(reason=timeout)"
    write_state "blocked" "timeout" "DEPLOY_BLOCKED" "timeout" \
      "${PROBE_URL} 在 ${READY_TIMEOUT}s 内未就绪（最后 HTTP ${code}）"
    exit 1
  fi
  sleep "$POLL_INTERVAL"
done

# --- 模型名补全（仅未填时；已填的直接用，不校验列表）---------------------------
if [ -z "$MODEL_NAME" ]; then
  MODEL_NAME="$(printf '%s\n' "$MODELS" | sed '/^$/d' | head -n 1)"
  if [ -n "$MODEL_NAME" ]; then
    log "未给 model_name，取服务端 /models 首项：${MODEL_NAME}"
  else
    log "WARN: 未给 model_name，且服务端 /models 没返回可解析的模型名（exports 的 AG_SERVED_MODEL_NAME 为空）"
  fi
fi

# --- 收尾：deploy-state（ready）+ exports 四件套 -------------------------------
write_state "ready" ""

tmp_exports="$(mktemp "${EXPORTS_FILE}.XXXXXX" 2>/dev/null)" || {
  log "无法写 exports.env"
  exit 2
}
{
  printf 'AG_SERVED_URL=%s\n' "$SERVED_URL"
  printf 'AG_SERVED_MODEL_NAME=%s\n' "$MODEL_NAME"
  printf 'AG_MODEL_PATH=%s\n' "$MODEL_PATH"
  printf 'AG_DEPLOY_REF=%s\n' "$DEPLOY_REF"
} > "$tmp_exports"
mv -f "$tmp_exports" "$EXPORTS_FILE"

log "mock-deploy：已接入 ${SERVED_URL}（model=${MODEL_NAME:-—}，model_path=${MODEL_PATH:-—}），无需拆除"
exit 0
