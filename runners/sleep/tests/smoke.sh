#!/bin/bash
# =============================================================================
# sleep Runner 离线冒烟（宿主直跑，不需要 Docker / 集群 / 被测服务）
#
# 覆盖：
#   1. --params-file 通道 + 正常睡满（2s）→ exit 0，result.json 合规（D-74/schema 2.0）
#   2. 空输入合法（全走缺省 duration_seconds=0，立即成功）
#   3. $AG_PARAMS_FILE 环境变量通道
#   4. 负数 / 浮点 / 未声明字段 → exit 2（§5.8 参数错误）
#
# 依赖：bash、jq。用法：bash runners/sleep/tests/smoke.sh
# =============================================================================
set -u

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RUN_SH="${HERE}/../run.sh"

command -v jq >/dev/null 2>&1 || { echo "缺少 jq" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

PASS=0
FAIL=0
ok()   { PASS=$(( PASS + 1 )); printf '  PASS  %s\n' "$1"; }
bad()  { FAIL=$(( FAIL + 1 )); printf '  FAIL  %s\n' "$1"; }

expect_exit() {  # $1=期望退出码  $2=用例名  之后：要执行的命令
  local want="$1" name="$2"; shift 2
  local got=0
  "$@" >/dev/null 2>&1 || got=$?
  if [ "$got" = "$want" ]; then ok "${name}（exit=${got}）"; else bad "${name}：期望 exit=${want}，得到 ${got}"; fi
}

check_json() {   # $1=用例名  $2=result.json 路径  $3=jq 断言表达式
  local name="$1" file="$2" expr="$3"
  if jq -e "${expr}" "${file}" >/dev/null 2>&1; then ok "${name}"
  else bad "${name}：断言未通过 ${expr}（内容见 ${file}）"; fi
}

echo "== 1. --params-file 通道 + 正常睡满 =="
printf '{"duration_seconds":2}\n' > "${TMP}/p1.jsonl"
OUT1="${TMP}/out1"
t0=$(date +%s)
AG_OUTPUT_DIR="$OUT1" bash "$RUN_SH" --params-file "${TMP}/p1.jsonl" >/dev/null 2>&1
rc=$?; t1=$(date +%s)
if [ "$rc" = 0 ] && [ $(( t1 - t0 )) -ge 2 ]; then ok "exit=0 且真实耗时 >= 2s（$(( t1 - t0 ))s）"
else bad "exit=${rc}，耗时 $(( t1 - t0 ))s（应 >= 2s）"; fi
check_json "result.json schema 2.0 / succeeded / 空 metrics / 身份三元组" "$OUT1/result.json" \
  '.schema_version=="2.0" and .status=="succeeded" and (.metrics==[]) and .task_id=="local" and .attempt_no==1 and .runner_seq==1 and .runner.name=="sleep" and (.error==null)'
check_json "workload.duration_seconds 记录入参" "$OUT1/result.json" '.workload.duration_seconds==2'
[ -s "$OUT1/logs/sleep.log" ] && ok "logs/sleep.log 落盘" || bad "logs/sleep.log 缺失"

echo "== 2. 空输入合法（缺省 0，立即成功） =="
OUT2="${TMP}/out2"
AG_OUTPUT_DIR="$OUT2" bash "$RUN_SH" >/dev/null 2>&1; rc=$?
if [ "$rc" = 0 ]; then ok "空输入 exit=0"; else bad "空输入：期望 exit=0，得到 ${rc}"; fi
check_json "空输入 result.json：duration_seconds=0" "$OUT2/result.json" '.status=="succeeded" and .workload.duration_seconds==0'

echo "== 3. AG_PARAMS_FILE 环境变量通道 =="
printf '{"duration_seconds":1}\n' > "${TMP}/p3.jsonl"
OUT3="${TMP}/out3"
t0=$(date +%s)
AG_OUTPUT_DIR="$OUT3" AG_PARAMS_FILE="${TMP}/p3.jsonl" bash "$RUN_SH" >/dev/null 2>&1
rc=$?; t1=$(date +%s)
if [ "$rc" = 0 ] && [ $(( t1 - t0 )) -ge 1 ]; then ok "env 通道 exit=0 且耗时 >= 1s"; else bad "env 通道：exit=${rc}，耗时 $(( t1 - t0 ))s"; fi

echo "== 4. 参数错误 → exit 2 =="
printf '{"duration_seconds":-1}\n' > "${TMP}/pneg.jsonl"
OUT4="${TMP}/out4"
expect_exit 2 "负数拒绝" env AG_OUTPUT_DIR="$OUT4" bash "$RUN_SH" --params-file "${TMP}/pneg.jsonl"
check_json "失败路径也写 result.json（status=failed + error.code）" "$OUT4/result.json" \
  '.status=="failed" and .error.code=="VALIDATION_ERROR"'

printf '{"duration_seconds":1.5}\n' > "${TMP}/pfloat.jsonl"
expect_exit 2 "浮点拒绝" env AG_OUTPUT_DIR="${TMP}/out5" bash "$RUN_SH" --params-file "${TMP}/pfloat.jsonl"

printf '{"foo":1}\n' > "${TMP}/punknown.jsonl"
expect_exit 2 "未声明字段从严拒绝" env AG_OUTPUT_DIR="${TMP}/out6" bash "$RUN_SH" --params-file "${TMP}/punknown.jsonl"

echo
echo "结果：PASS=${PASS} FAIL=${FAIL}"
[ "$FAIL" = 0 ]
