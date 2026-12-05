#!/bin/bash
# =============================================================================
# Argus Runner: sleep —— 定时等待（空跑）
#
# 什么都不做的 test Runner：睡满 duration_seconds 后直接成功。
# 不发请求、不碰服务端点、无集群副作用、无业务产物——唯一产物是平台契约要求的
# 最小 result.json（D-74：role=test 三选一产物至少其一非 0 字节；本 Runner 选
# result.json，metrics 为空数组）。用途见 ../README.md。
#
# 契约：design/impl/execution.md §5.3（输入三通道）、§5.8（退出码）、§5.10（独立运行）、
#       附录 A（result.json schema 2.0）、D-74（产物三选一）、D-67（placeholder 同格式）。
#
# 行为：
#   1. 读参数（JSONL 单行，三通道：--params-file > $AG_PARAMS_FILE > /workspace/input/params.jsonl）：
#        duration_seconds  可选；非负整数，缺省 0（= 立即成功）。未声明字段从严拒绝。
#   2. 分片睡满（≤30s 一片，每片落一行心跳日志，长睡可见进度）；Task 级
#      timeout_seconds 到点平台会杀 Job（RUNNER_TIMEOUT），本 Runner 不另设上限。
#   3. 写 $AG_OUTPUT_DIR/result.json（status=succeeded、metrics=[]），退出 0。
#
# 退出码（§5.8）：0 成功；2 参数/输入错误。无运行时重试（D-69）。
# =============================================================================
set -euo pipefail

VERSION="1.0.0"
OUT="${AG_OUTPUT_DIR:-/workspace/output}"
mkdir -p "${OUT}/logs" 2>/dev/null || { echo "无法创建输出目录 ${OUT}" >&2; exit 2; }

LOG="${OUT}/logs/sleep.log"
log() { printf '[%s] %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*" | tee -a "${LOG}" >&2; }

# 元信息（§5.3）：平台注入；独立运行缺省 local / 1 / 1
TASK_ID="${AG_TASK_ID:-local}"
ATTEMPT_NO="${AG_ATTEMPT:-1}"
RUNNER_SEQ="${AG_RUNNER_SEQ:-1}"
IMAGE_REF="${AG_RUNNER_IMAGE:-unknown}"

STARTED="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
START="$(date +%s)"
DURATION="0"

command -v jq >/dev/null 2>&1 || { log "缺少 jq"; exit 2; }

num() { case "$1" in ''|*[!0-9]*) printf '0' ;; *) printf '%s' "$(( 10#$1 ))" ;; esac; }

# --- result.json 写入与统一出口（先定义：输入解析阶段就可能调用）------------------
write_result() {   # $1=status  $2=error.code  $3=message
  local elapsed=$(( $(date +%s) - START ))
  jq -n --arg sv "2.0" --arg task "${TASK_ID}" \
     --argjson attempt "$(num "${ATTEMPT_NO}")" --argjson seq "$(num "${RUNNER_SEQ}")" \
     --arg ver "${VERSION}" --arg img "${IMAGE_REF}" --arg status "$1" \
     --arg started "${STARTED}" --arg finished "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
     --argjson dur "$(num "${DURATION}")" --argjson wait "${elapsed}" \
     --arg code "$2" --arg msg "$3" \
     '{schema_version: $sv, task_id: $task, attempt_no: $attempt, runner_seq: $seq,
       runner: {name: "sleep", version: $ver, image_ref: $img},
       status: $status, started_at: $started, finished_at: $finished,
       duration_ms: ($wait * 1000),
       workload: {duration_seconds: $dur},
       metrics: [],
       notes: "sleep-only runner：无业务指标（D-74 最小 result.json）",
       error: (if $code == "" then null else {code: $code, message: $msg} end)}' \
     > "${OUT}/result.json" || return 1
}
finish() {         # $1=exit  $2=status  $3=code  $4=message
  log "结论：status=$2 ${4:-}"
  write_result "$2" "$3" "${4:-}" || { log "result.json 写入失败"; exit 2; }
  exit "$1"
}

# --- 输入三通道（§5.3）：--params-file > $AG_PARAMS_FILE > 缺省路径 ---------------
PARAMS_FILE="${AG_PARAMS_FILE:-/workspace/input/params.jsonl}"
if [ "${1:-}" = "--params-file" ] && [ -n "${2:-}" ]; then
  PARAMS_FILE="$2"
fi

case "${1:-}" in
  --help|-h)
    printf '用法: %s [--params-file <jsonl>]\n' "$0" >&2
    printf '输入文件（JSONL，每行一个 JSON 对象）字段:\n' >&2
    printf '  {"duration_seconds":60}\n' >&2
    exit 2 ;;
esac

# --- 参数解析（§5.4）：逐行 JSON 对象；未声明字段从严拒绝；多行后面的值覆盖前面 ---
lineno=0
if [ -s "$PARAMS_FILE" ]; then
  while IFS= read -r line || [ -n "${line}" ]; do
    lineno=$(( lineno + 1 ))
    [ -z "$(printf '%s' "${line}" | tr -d ' \t\r')" ] && continue
    printf '%s' "${line}" | jq -e 'type == "object"' >/dev/null 2>&1 \
      || finish 2 failed VALIDATION_ERROR "输入第 ${lineno} 行不是 JSON 对象：${line:0:120}"
    while IFS= read -r key; do
      case "${key}" in
        duration_seconds) : ;;
        *) finish 2 failed VALIDATION_ERROR "输入第 ${lineno} 行含未声明字段：${key}（本 Runner 只接受 duration_seconds）" ;;
      esac
    done < <(printf '%s' "${line}" | jq -r 'keys[]')
    # tojson + 去引号：数字原样取出；不能用 `.x // empty`——jq 的 `//` 把 0 当空值，
    # {"duration_seconds": 0} 会被静默丢成缺省。
    v="$(printf '%s' "${line}" | jq -r 'if has("duration_seconds") and .duration_seconds != null then .duration_seconds|tojson else empty end')"
    [ -n "${v}" ] && DURATION="${v//\"/}"
  done < "$PARAMS_FILE"
fi

case "$DURATION" in ''|*[!0-9]*)
  finish 2 failed VALIDATION_ERROR "duration_seconds 必须是非负整数（秒），得到：${DURATION}（JSON 布尔/浮点/负数都拒绝）" ;;
esac

# --- 睡满（分片 ≤30s，长睡有心跳日志可辨伪挂死）----------------------------------
log "sleep v${VERSION}：task=${TASK_ID} attempt=${ATTEMPT_NO} seq=${RUNNER_SEQ}；duration_seconds=${DURATION}"
REMAINING="$DURATION"
while [ "$REMAINING" -gt 0 ]; do
  if [ "$REMAINING" -gt 30 ]; then SLICE=30; else SLICE="$REMAINING"; fi
  sleep "$SLICE"
  REMAINING=$(( REMAINING - SLICE ))
  if [ "$REMAINING" -gt 0 ]; then
    log "已等待 $(( $(date +%s) - START ))s，剩余 ${REMAINING}s"
  fi
done

# --- 收尾：最小 result.json（D-74），无任何业务产物 -------------------------------
finish 0 succeeded "" "睡满 ${DURATION}s，未产出任何业务数据"
