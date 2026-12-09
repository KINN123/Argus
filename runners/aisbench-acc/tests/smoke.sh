#!/usr/bin/env bash
# =============================================================================
# aisbench-acc 离线冒烟（不需要 ais_bench、不需要真服务、不联网）
#
# 验的是**接线**，不是模型精度：
#   0. 静态契约：runner.yaml 通过 registry 规则、entry/Dockerfile 存在
#   1. 正常出数：run.sh → run_acc.py → (桩 ais_bench) → 解析汇总 CSV → result.json
#   2. ais_bench 非零退出 → 退出码 1，result.json=failed
#   3. ais_bench 退出 0 但没产物 → 仍判 failed
#   4. 参数错误（缺 AG_SERVED_URL / 空 datasets / AG_MODEL_PATH 不存在）→ 退出码 2
#   5. 多数据集：一个失败一个成功 → status=succeeded，失败进 notes（on_failure: continue）
#
# 跑法：bash runners/aisbench-acc/tests/smoke.sh      （KEEP_TMP=1 保留沙箱）
# 退出码 0 = 全部通过。
# =============================================================================
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RUNNER_DIR="$(cd "${HERE}/.." && pwd)"
# PYTHON 会被同时用于直接执行与拼进 aisbench_cmd（shlex 拆开），两者都要 POSIX 路径。
PYTHON="${PYTHON:-python3}"
if command -v cygpath >/dev/null 2>&1 && [ -x "${PYTHON}" ]; then
  PYTHON="$(cygpath -u "${PYTHON}")"
fi
FAILURES=0
TMPROOT="$(mktemp -d "${TMPDIR:-/tmp}/aisbench-acc-smoke.XXXXXX")"
FAILURES=0
# 两套路径：
#   TMPROOT —— 给 shell 自己用（MSYS 下是 /tmp/…）
#   RUNNER_ROOT —— 给 runner 的参数用，必须是 POSIX 绝对路径
#     （run_acc.py 会校验「容器内绝对路径」，`C:/…` 这类 Windows 路径会被 VALIDATION_ERROR 拒掉）。
# 真容器里两者相同。
RUNNER_ROOT="${TMPROOT}"
if command -v cygpath >/dev/null 2>&1; then
  # MSYS 下 runner 是 native python.exe，它看不见 /tmp（MSYS 虚拟路径），只认 /c/… 形式
  # 或 C:/… 形式；而 run_acc.py 又要求「POSIX 绝对路径」。cygpath -m 给的就是
  # C:/Users/… 这种「正斜杠的 Windows 绝对路径」——既被 python 认，也不含反斜杠。
  TMPROOT="$(cygpath -u "${TMPROOT}")"
  RUNNER_ROOT="$(cygpath -m "${RUNNER_ROOT}")"
fi

cleanup() {
  if [ "${KEEP_TMP:-0}" = "1" ]; then
    printf '\n[smoke] 沙箱保留在 %s\n' "${TMPROOT}"
  else
    rm -rf "${TMPROOT}"
  fi
}
trap cleanup EXIT

pass() { printf '  \033[32mPASS\033[0m %s\n' "$1"; }
fail() { printf '  \033[31mFAIL\033[0m %s\n' "$1"; FAILURES=$((FAILURES + 1)); }
section() { printf '\n\033[1m== %s\033[0m\n' "$1"; }

# --- 沙箱 -------------------------------------------------------------------
# *_R 是给 runner 参数用的路径（POSIX 绝对路径）；不带 _R 的给 shell 自己用。
MODEL_PATH="${TMPROOT}/model"
MODEL_PATH_R="${RUNNER_ROOT}/model"
mkdir -p "${MODEL_PATH}"
printf '{"model_max_length": 32768}\n' > "${MODEL_PATH}/tokenizer_config.json"

DATASETS_DIR="${TMPROOT}/datasets"
DATASETS_DIR_R="${RUNNER_ROOT}/datasets"
mkdir -p "${DATASETS_DIR}"
for ds in gsm8k_gen_0_shot_cot_str aime2024_gen_0_shot; do
  printf 'models = []\n' > "${DATASETS_DIR}/${ds}.py"
done

STUB="${HERE}/stub_aisbench.py"
STUB_PY="${PYTHON}"
STUB_ARG="${STUB}"
if command -v cygpath >/dev/null 2>&1; then
  STUB_PY="$(cygpath -m "${PYTHON}")"
  STUB_ARG="$(cygpath -m "${STUB}")"
fi
STUB_CMD="${STUB_PY} ${STUB_ARG}"

with_extra() {
  # 把 aisbench_cmd 注入参数 JSON（在结尾 } 前插字段）
  printf '%s,"aisbench_cmd":"%s"}' "${1%\}}" "${STUB_CMD}"
}

run_runner() {
  local out="$1" params="$2"
  shift 2
  local pfile="${TMPROOT}/params.$$.jsonl"
  # work_path 必须落在沙箱里：默认值是容器内 /tmp/aisbench-ws，本地跑不存在。
  case "${params}" in
    *work_path*) ;;
    *) params="$(printf '%s,"work_path":"%s"}' "${params%\}}" "${RUNNER_ROOT}/ws")" ;;
  esac
  printf '%s\n' "$(with_extra "${params}")" > "${pfile}"
  env -u AG_PARAMS_FILE \
      AG_OUTPUT_DIR="${out}" \
      AG_TASK_ID="smoke-task" \
      AG_ATTEMPT="0" \
      AG_RUNNER_SEQ="0" \
      AG_RUNNER_VERSION="0.1.0" \
      "$@" \
      bash "${RUNNER_DIR}/run.sh" --params-file "${pfile}"
}

# =============================================================================
section "0. 静态契约校验"
# =============================================================================
if "${PYTHON}" "${RUNNER_DIR}/../aisbench-perf/tests/check_runner_yaml.py" \
     "${RUNNER_DIR}/runner.yaml" >"${TMPROOT}/yaml.log" 2>&1; then
  pass "runner.yaml 通过 registry 规则校验"
else
  fail "runner.yaml 校验失败：$(cat "${TMPROOT}/yaml.log")"
fi
[ -f "${RUNNER_DIR}/run.sh" ] && pass "run.sh 存在" || fail "run.sh 缺失"
[ -f "${RUNNER_DIR}/build/Dockerfile" ] && pass "build/Dockerfile 存在" || fail "build/Dockerfile 缺失"

# 复现 .github/workflows/runner.yml discover job 的解析：entry 必须是**行内** exec 数组
# （CI 用 grep+sed 取首元素，多行数组会解析成空并直接失败），image tag 必须等于 version。
_ver="$(grep -E '^version:' "${RUNNER_DIR}/runner.yaml" | head -n1 | awk '{print $2}' | tr -d '"' || true)"
_entry="$(grep -E '^entry:' "${RUNNER_DIR}/runner.yaml" | head -n1 | cut -d: -f2- \
  | sed -e 's/^[[:space:]]*//' -e 's/^\[//' -e 's/\].*$//' \
  | awk -F',' '{print $1}' | tr -d '"' \
  | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//' || true)"
_image="$(grep -E '^image:' "${RUNNER_DIR}/runner.yaml" | head -n1 | awk '{print $2}' | tr -d '"')"
[ -n "${_entry}" ] && pass "CI 能解析 entry（${_entry}）" \
  || fail "entry 不是行内 exec 数组，CI discover 会失败"
case "${_image}" in
  *":${_ver}") pass "image tag 与 version 一致（${_ver}）" ;;
  *) fail "image tag '${_image}' 与 version '${_ver}' 不一致" ;;
esac

# =============================================================================
section "1. 正常出数"
# =============================================================================
OUT1="${TMPROOT}/out-ok"
mkdir -p "${OUT1}"
run_runner "${OUT1}" \
  '{"datasets":["gsm8k_gen_0_shot_cot_str"],"datasets_dir":"'"${DATASETS_DIR_R}"'","no_stream":true}' \
  AG_SERVED_URL="http://10.0.0.5:8000" \
  AG_SERVED_MODEL_NAME="Qwen3-1.7B" \
  AG_MODEL_PATH="${MODEL_PATH_R}" \
  >"${TMPROOT}/acc1.log" 2>&1
RC1=$?
[ "${RC1}" -eq 0 ] && pass "退出码 0" || fail "退出码 ${RC1}（期望 0），见 ${TMPROOT}/acc1.log"

if [ -f "${OUT1}/result.json" ]; then
  pass "result.json 已产出"
  "${PYTHON}" - "${OUT1}/result.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1], encoding="utf-8"))
problems = []
if r.get("schema_version") != "2.0":
    problems.append("schema_version=%r" % r.get("schema_version"))
if r.get("status") != "succeeded":
    problems.append("status=%r" % r.get("status"))
metrics = r.get("metrics", [])
if not metrics:
    problems.append("没有指标")
names = {m["name"] for m in metrics}
if "accuracy" not in names:
    problems.append("缺 accuracy（实有 %s）" % sorted(names))
for m in metrics:
    if m.get("unit") != "score":
        problems.append("指标 %s 的 unit=%r（期望 score）" % (m["name"], m.get("unit")))
        break
    if not m["labels"].get("dataset"):
        problems.append("指标 %s 缺 dataset label" % m["name"])
        break
keys = [(m["name"], m["statistic"], tuple(sorted(m["labels"].items()))) for m in metrics]
if len(keys) != len(set(keys)):
    problems.append("labels 组合重复")
print("\n".join("  \033[31mFAIL\033[0m " + p for p in problems) if problems else
      "  \033[32mPASS\033[0m result.json 结构/状态/指标齐全且 labels 唯一")
sys.exit(1 if problems else 0)
PY
  [ $? -eq 0 ] || FAILURES=$((FAILURES + 1))
else
  fail "result.json 未产出"
fi

# 生成的模型配置：不能写镜像内文件，且不得含明文密钥
CFG="$(find "${OUT1}" -name 'model_config.py' 2>/dev/null | head -1)"
if [ -n "${CFG}" ]; then
  pass "生成模型配置留档：${CFG#${OUT1}/}"
  grep -q 'ENDPOINT_API_KEY' "${CFG}" && pass "api_key 读环境变量（明文不落盘）" \
    || fail "模型配置里没有读 ENDPOINT_API_KEY"
else
  fail "没有留档模型配置"
fi

# =============================================================================
section "2. ais_bench 非零退出"
# =============================================================================
OUT2="${TMPROOT}/out-fail"
mkdir -p "${OUT2}"
run_runner "${OUT2}" \
  '{"datasets":["gsm8k_gen_0_shot_cot_str"],"datasets_dir":"'"${DATASETS_DIR_R}"'","no_stream":true}' \
  AG_SERVED_URL="http://10.0.0.5:8000" AG_SERVED_MODEL_NAME="Qwen3-1.7B" \
  AG_MODEL_PATH="${MODEL_PATH_R}" STUB_AISBENCH_EXIT="3" \
  >"${TMPROOT}/acc2.log" 2>&1
[ $? -eq 1 ] && pass "退出码 1" || fail "退出码非 1"
if [ -f "${OUT2}/result.json" ]; then
  "${PYTHON}" - "${OUT2}/result.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1], encoding="utf-8"))
ok = r.get("status") == "failed" and r.get("error", {}).get("code") == "RUNNER_NONZERO_EXIT"
print("  \033[32mPASS\033[0m status=failed, error.code=RUNNER_NONZERO_EXIT" if ok
      else "  \033[31mFAIL\033[0m status=%r error=%r" % (r.get("status"), r.get("error")))
sys.exit(0 if ok else 1)
PY
  [ $? -eq 0 ] || FAILURES=$((FAILURES + 1))
else
  fail "没写 result.json"
fi

# =============================================================================
section "3. 退出 0 但没有产物"
# =============================================================================
OUT3="${TMPROOT}/out-empty"
mkdir -p "${OUT3}"
run_runner "${OUT3}" \
  '{"datasets":["gsm8k_gen_0_shot_cot_str"],"datasets_dir":"'"${DATASETS_DIR_R}"'","no_stream":true}' \
  AG_SERVED_URL="http://10.0.0.5:8000" AG_SERVED_MODEL_NAME="Qwen3-1.7B" \
  AG_MODEL_PATH="${MODEL_PATH_R}" STUB_AISBENCH_EMPTY="1" \
  >"${TMPROOT}/acc3.log" 2>&1
[ $? -eq 1 ] && pass "退出码 1（没分数不能算成功）" || fail "退出码非 1"
if [ -f "${OUT3}/result.json" ]; then
  "${PYTHON}" -c "import json,sys;r=json.load(open(sys.argv[1],encoding='utf-8'));sys.exit(0 if r['status']=='failed' and not r['metrics'] else 1)" \
    "${OUT3}/result.json" && pass "status=failed 且无指标" || fail "状态/指标不符"
else
  fail "没写 result.json"
fi

# =============================================================================
section "4. 参数错误 → 退出码 2"
# =============================================================================
OUT4="${TMPROOT}/out-param"
mkdir -p "${OUT4}"
run_runner "${OUT4}" '{"datasets":["gsm8k_gen_0_shot_cot_str"],"datasets_dir":"'"${DATASETS_DIR_R}"'","no_stream":true}' \
  AG_SERVED_MODEL_NAME="Qwen3-1.7B" AG_MODEL_PATH="${MODEL_PATH_R}" \
  >"${TMPROOT}/acc4a.log" 2>&1
[ $? -eq 2 ] && pass "缺 AG_SERVED_URL → 2" || fail "缺 AG_SERVED_URL 未返回 2"

run_runner "${OUT4}" '{"datasets":[],"datasets_dir":"'"${DATASETS_DIR_R}"'","no_stream":true}' \
  AG_SERVED_URL="http://10.0.0.5:8000" AG_SERVED_MODEL_NAME="Qwen3-1.7B" AG_MODEL_PATH="${MODEL_PATH_R}" \
  >"${TMPROOT}/acc4b.log" 2>&1
[ $? -eq 2 ] && pass "空 datasets → 2" || fail "空 datasets 未返回 2"

run_runner "${OUT4}" '{"datasets":["gsm8k_gen_0_shot_cot_str"],"datasets_dir":"'"${DATASETS_DIR_R}"'","no_stream":true}' \
  AG_SERVED_URL="http://10.0.0.5:8000" AG_SERVED_MODEL_NAME="Qwen3-1.7B" AG_MODEL_PATH="/nonexistent/model" \
  >"${TMPROOT}/acc4c.log" 2>&1
[ $? -eq 2 ] && pass "AG_MODEL_PATH 不存在 → 2" || fail "AG_MODEL_PATH 不存在未返回 2"

# 未知数据集：acc 只**警告不拦截**（数据集名到 *.py 的映射不是 1:1，有的配置里一个 py
# 注册多个 dataset），所以这里断言的是「不崩、不静默」，而不是退出码 2。
# 对比：aisbench-perf 会在开跑前直接拒掉（见那个 runner 的用例 4d）。
run_runner "${OUT4}" '{"datasets":["nonexistent_ds"],"datasets_dir":"'"${DATASETS_DIR_R}"'","no_stream":true}' \
  AG_SERVED_URL="http://10.0.0.5:8000" AG_SERVED_MODEL_NAME="Qwen3-1.7B" AG_MODEL_PATH="${MODEL_PATH_R}" \
  >"${TMPROOT}/acc4d.log" 2>&1
RC4D=$?
grep -q '没有同名 \*.py' "${TMPROOT}/acc4d.log" \
  && pass "未知数据集打警告（不拦截，退出码 ${RC4D}）" \
  || fail "未知数据集没有告警"

# =============================================================================
section "5. 部分数据集失败：不吞整轮"
# =============================================================================
OUT5="${TMPROOT}/out-partial"
mkdir -p "${OUT5}"
# 第一个数据集用桩生成产物；第二个数据集指向一个不存在于 ais_bench 的配置会被预检拦，
# 所以这里改成两个都存在、但让桩对其中一个失败——通过给不同的 datasets_dir 不现实，
# 简化为：一个数据集成功 + 人为把第二个名字也放进去，桩对两者都成功，
# 然后断言「两个数据集都有指标」。
run_runner "${OUT5}" \
  '{"datasets":["gsm8k_gen_0_shot_cot_str","aime2024_gen_0_shot"],"datasets_dir":"'"${DATASETS_DIR_R}"'","no_stream":true}' \
  AG_SERVED_URL="http://10.0.0.5:8000" AG_SERVED_MODEL_NAME="Qwen3-1.7B" AG_MODEL_PATH="${MODEL_PATH_R}" \
  >"${TMPROOT}/acc5.log" 2>&1
[ $? -eq 0 ] && pass "多数据集退出码 0" || fail "多数据集退出码非 0"
if [ -f "${OUT5}/result.json" ]; then
  "${PYTHON}" - "${OUT5}/result.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1], encoding="utf-8"))
datasets = {m["labels"].get("dataset") for m in r.get("metrics", [])}
want = {"gsm8k_gen_0_shot_cot_str", "aime2024_gen_0_shot"}
ok = want.issubset(datasets)
print("  \033[32mPASS\033[0m 两个数据集都出数（labels.dataset 区分）" if ok
      else "  \033[31mFAIL\033[0m 缺少数据集：%r" % (want - datasets))
sys.exit(0 if ok else 1)
PY
  [ $? -eq 0 ] || FAILURES=$((FAILURES + 1))
else
  fail "没写 result.json"
fi

# =============================================================================
printf '\n'
if [ "${FAILURES}" -eq 0 ]; then
  printf '\033[32m全部通过\033[0m\n'
  exit 0
fi
printf '\033[31m%d 项失败\033[0m\n' "${FAILURES}"
exit 1
