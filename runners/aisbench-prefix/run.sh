#!/bin/bash
# =============================================================================
# Argus Runner: aisbench-prefix —— 前缀缓存性能测量（**多组实验** / 并发阶梯）
#
# 输入文件语义（2026-11-30 重构）：**JSONL 每行 = 一个独立实验组**，各组独立跑完整
# 并发阶梯（组内点目录 g<组>-c<并发> 不再跨组碰撞），结果按组聚合进同一份
# result.json / result.html / result.csv（组标识 = 行序号，组列同时携带
# 该组的 input_len 等口径，CSV/报告可横向对比不同组）。
#
# 契约：design/ARCHITECTURE.md §5.2（entry）/§5.3（输入文件 + env + 产物）/
#       §5.4.1（公共参数）/§5.8（退出码）/§6.7（独占）/§12.4（环境变量与凭据）/
#       附录 A（result.json schema 2.0）
#
# 与上游用法的关系：上游是「编辑 config.py → 跑 python aisbench_test.py」，
#   站点信息写在 config.py 里。Runner 的根文件系统只读（§6.8），所以 tool/config.py
#   被改写成「每一项都可被 AGP_* 环境变量覆盖」——本脚本不编辑任何配置文件，只注入
#   环境变量：负载参数走命令行（上游本来就有），站点参数走 env（见 VENDORED.md）。
#
# 产物（写 $AG_OUTPUT_DIR；D-74 三选一，本 Runner 出 result.json + result.html + result.csv）：
#   result.json                 平台长表（summarize.py 从 sidecar 事件汇出）
#   result.html                 多组对比报告（自包含 HTML，浏览器直开）
#   result.csv                  多组聚合宽表（一行 = 一组的一个点的一个阶段，平台 CSV 页直读）
#   logs/prefix.log             本 Runner + 各组工具/ais_bench 的完整时间线
#   prefix_out/points/g<组>-c<并发>/
#     events.jsonl              结构化工具事件（summarize.py 的唯一数据源）
#     aisbench.log / aisbench_all.log / aisbench_result.csv / temp_api.py / work/
#   prefix_out/datasets/g<组>/(c<并发>|shared)/   生成的数据集（按组分目录）
#
# 退出码（§5.8）：0 成功（至少一个并发点出数）；1 业务失败（全部点失败）；
#   2 参数/输入错误。单点失败（数据集生成失败/超时/ais_bench 非零）**不再终止整轮**：
#   记入失败清单继续跑后续组/点，只要有一个点出数就 succeeded（失败点进 notes）。
#
# 错误码只用平台码表里有的（domain/codes.go + openapi ErrorCode）：自造的码会被
#   静默降级成 RUNNER_NONZERO_EXIT，丢掉区分信息（评审 #62 就这么发现过 SLA_* 缺码）。
# =============================================================================
set -uo pipefail   # 不用 -e：任何一步失败也要把 result.json 写出来（§5.9）

VERSION="0.3.0"
# 自身位置：镜像里是 /runner，仓库里直接跑就是 runners/aisbench-prefix——两种情况同构。
SELF="${BASH_SOURCE[0]}"
command -v readlink >/dev/null 2>&1 && SELF="$(readlink -f "${SELF}" 2>/dev/null || printf '%s' "${SELF}")"
RUNNER_DIR="${RUNNER_DIR:-$(cd "$(dirname "${SELF}")" && pwd)}"
OUT="${AG_OUTPUT_DIR:-/workspace/output}"
LOG_DIR="${OUT}/logs"
PREFIX_OUT="${OUT}/prefix_out"
POINTS_DIR="${PREFIX_OUT}/points"
RESULT="${OUT}/result.json"
TOOL_DIR="${RUNNER_TOOL_DIR:-${RUNNER_DIR}/tool}"
TOOL_ENTRY="${TOOL_DIR}/aisbench_test.py"
SUMMARIZE_PY="${RUNNER_DIR}/summarize.py"
# 解释器可覆盖（本地 venv 里跑时 PYTHON=/path/to/venv/bin/python；镜像里默认 python3）
PYTHON="${PYTHON:-python3}"

mkdir -p "${LOG_DIR}" "${POINTS_DIR}" 2>/dev/null || { echo "无法创建 ${LOG_DIR}" >&2; exit 2; }
LOG="${LOG_DIR}/prefix.log"
log() { printf '[%s] %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*" | tee -a "${LOG}" >&2; }

TASK_ID="${AG_TASK_ID:-local}"
ATTEMPT_NO="${AG_ATTEMPT:-1}"
RUNNER_SEQ="${AG_RUNNER_SEQ:-1}"
# 平台当前不注入 AG_RUNNER_IMAGE（executor 渲染 Job 时没设），所以 image_ref 恒为 unknown —— 预期行为。
IMAGE_REF="${AG_RUNNER_IMAGE:-unknown}"
STARTED="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
START_EPOCH="$(date +%s)"

is_uint() { case "$1" in ''|*[!0-9]*) return 1 ;; *) return 0 ;; esac; }
# 正整数（issue #233：input_len/prefix_num/dp 等口径字段声明的是正整数，0 要在开跑前
# 拒绝——prefix_num=0 会在工具里除零，0 长度口径只会跑出无意义的实验）
is_pos() { is_uint "$1" && [ "$1" -ge 1 ]; }
num_or() { if is_uint "$1"; then printf '%s' "$1"; else printf '%s' "$2"; fi; }
is_num() { case "$1" in ''|*[!0-9.]|*.*.*) return 1 ;; *) return 0 ;; esac; }
# 「一行一个值」→ JSON 数组：metrics 端点里有 : / ? = &，用 JSON 交给工具比逗号拼接稳。
json_array() {
  "${PYTHON}" -c 'import json,sys; print(json.dumps([line.strip() for line in sys.stdin if line.strip()], ensure_ascii=False))'
}

usage() {
  cat >&2 <<'EOF'
用法: /runner/run.sh [--params-file <jsonl>] [--url=<OpenAI base URL>]
                    [--model_name=<服务端模型名>] [--model_path=<容器内权重路径>]

输入文件（JSONL，**每行 = 一个独立实验组**；平台内由 AG_PARAMS_FILE /
/workspace/input/params.jsonl 提供）:
  公共参数不进文件（§5.4.1）：url / model_name / model_path 走
  AG_SERVED_URL / AG_SERVED_MODEL_NAME / AG_MODEL_PATH。

每组必填（0.2.6 起**无默认值**，缺了直接拒绝——默认值会把「忘了填」掩盖成口径错误的实验）:
  concurrency input_len output_len data_num request_rate repeat_rate prefix_num prefix_test
  （repeat_rate 形如 "90%"、"90"——裸百分数——或 0.9；超界/写错在开跑前就拒绝，带行号）
其余有默认：seed 缺省 0（纯随机，不可复现）；work_path 缺省 /tmp/prefix-ws；
  dataset_type 缺省 prefix_cache；dp 缺省 1；seed_per_point 缺省 true。
例（4 组不同输入长度的对比实验）:
  {"concurrency":[8,16,32],"input_len":2048,"output_len":512,"data_num":128,
   "request_rate":0,"dataset_type":"prefix_cache","repeat_rate":"90%",
   "prefix_num":1,"dp":1,"prefix_test":true,"seed":1,"seed_per_point":true}
  {"concurrency":[8,16,32],"input_len":8192,...同上...}
  {"concurrency":[8,16,32],"input_len":16384,...同上...}
  {"concurrency":[8,16,32],"input_len":131072,...同上...}
→ 每组独立生成数据集、独立跑完整阶梯，全部结果聚进同一份
  result.html（多组对比报告）/ result.csv（group 列聚合宽表）/ result.json。

数据与工具（负载口径必填项仍要给全——现成数据集跳过的是生成，口径要写明）:
  {"concurrency":[4],"dataset":"/data/medium2.jsonl","input_len":64,"output_len":8,
   "data_num":4,"request_rate":0,"repeat_rate":"0%","prefix_num":1,"prefix_test":false}
                                      现成 gsm8k 格式数据集（跳过生成，不需要 tokenizer；
                                      output_len 仍进模型配置，input_len/data_num 只进口径记录）
  {"dataset_path":"/data/datasets"}   生成数据集的落盘目录（默认 <output>/prefix_out/datasets）
  {"work_path":"/tmp/prefix-ws"}      ais_bench 影子源码根（必须可写；勿写 /benchmark；缺省即此值）
  {"summarizer":"default_perf"|"stable_stage"}
  {"aisbench_cmd":"ais_bench","aisbench_extra_args":"","num_warmups":"0","run_timeout":0}
  {"pods":["10.0.0.11:8000"]}         命中率快照节点（旧参数，host:port；缺省用被测服务 host:port）
  {"metrics_info":["http://10.3.4.1:8090/metrics","http://10.3.4.2:8090/metrics"]}
                                      命中率快照端点（完整 URL，PD 分离时每行一个 P 节点；
                                      给了就按这些端点采集，逐端点 + 合计都进结果）
  {"keep_pick_state":false,"no_stream":false}

其它上游开关: {"test_type":"stream"|"text","enable_think":false,"test_accuracy":false,
              "repeat":1,"npu_num":1,"length_mean":32768,"length_std":4915,
              "length_min":8192,"length_max":131072}

独立运行（§5.10）示例（离线冒烟，用镜像内的桩 ais_bench 与夹具数据集）:
  echo '{"concurrency":[4],"dataset":"/runner/fixtures/smoke_prefix.jsonl",
         "dataset_type":"normal","input_len":64,"output_len":8,"data_num":4,
         "request_rate":0,"repeat_rate":"0%","prefix_num":1,"prefix_test":false,
         "aisbench_cmd":"python3 /runner/tests/stub_aisbench.py",
         "work_path":"/tmp/prefix-ws"}' > /tmp/p.jsonl
  /runner/run.sh --params-file /tmp/p.jsonl \
    --url=http://127.0.0.1:18080/v1 --model_name=mock-llm --model_path=/models/mock
EOF
}

# --- 写 result.json：把结论交给 summarize.py（附录 A schema 2.0）-----------------
write_result() {
  # 注意：这一串必须是**一条命令的前缀赋值**（中间不能有空行）——断成两条的话
  # AG_STARTED/AG_START_EPOCH 只是本 shell 的局部变量，子进程读不到，
  # result.json 的 duration_ms 就会恒为 0（kind 真跑时踩过）。
  AG_OUTPUT_DIR="${OUT}" \
  AG_TASK_ID="${TASK_ID}" \
  AG_ATTEMPT="$(num_or "${ATTEMPT_NO}" 1)" \
  AG_RUNNER_SEQ="$(num_or "${RUNNER_SEQ}" 1)" \
  AG_RUNNER_IMAGE="${IMAGE_REF}" \
  AG_RUNNER_VERSION="${VERSION}" \
  AG_STARTED="${STARTED}" AG_START_EPOCH="${START_EPOCH}" \
  AG_AISBENCH_VERSION="${AISBENCH_VERSION:-unknown}" AG_TOOL_VERSION="${VERSION}" \
  "${PYTHON}" "${SUMMARIZE_PY}" --out "${OUT}" || return 1
}

# 参数错误（本脚本自己的校验）：exit 2 + VALIDATION_ERROR（§5.8）
param_error() {
  local message="$1"
  log "参数错误：${message}"
  usage
  AG_STATUS=failed AG_CODE=VALIDATION_ERROR AG_REASON="${message}" \
  AG_RETRYABLE=false AG_RC="" AG_EXTRA_NOTE="本脚本参数校验未通过，未执行任何压测" \
    write_result || log "result.json 写入失败"
  exit 2
}

# 运行期硬失败（不可写、目标不可达、全部点失败等）：exit 1 + 码表里的码
# 形参约定 (message, code, note, retryable)——issue #237：此前函数体声明的是
# (message, note, code, retryable)，带码调用点全按新约定传参，code/note 互换导致
# result.json 的 error.code 落成中文提示语（ENDPOINT_UNREACHABLE/VALIDATION_ERROR
# 被平台 KnownCode 拒收后吞成 RUNNER_NONZERO_EXIT）。
hard_fail() {
  local message="$1"
  local code="${2:-RUNNER_NONZERO_EXIT}"
  local note="${3:-}"
  local retryable="${4:-false}"
  log "失败：${message}"
  AG_STATUS=failed AG_CODE="${code}" AG_REASON="${message}" \
  AG_RETRYABLE="${retryable}" AG_RC="${TOOL_RC:-}" AG_EXTRA_NOTE="${note}" \
    write_result || log "result.json 写入失败"
  exit 1
}

# --- 输入文件解析（§5.3）：单组 JSONL（每行必须完整）→ shell 变量 ----------------
# 白名单与 runner.yaml.parameters 一一对应（多了就报「未声明字段」，从严拒绝）。
# 多组输入由调用方先按行拆成单行文件，再逐组调用本函数（见下方组循环）。
parse_params_file() {
  local file="$1"
  [ -r "${file}" ] || { param_error "输入文件不存在或不可读：${file}"; }
  local parsed
  parsed="$(mktemp "${TMPDIR:-/tmp}/aisbench-prefix-params.XXXXXX")" || { hard_fail "无法创建临时文件"; }
  PARSED_TMP="${parsed}"
  if ! "${PYTHON}" - "${file}" >"${parsed}" <<'PYPARSE'
import json
import sys

KNOWN = set("""input_len output_len data_num concurrency request_rate dataset_type
prefix_num repeat_rate prefix_test seed seed_per_point dp dataset dataset_path work_path
summarizer aisbench_cmd aisbench_extra_args num_warmups run_timeout pods keep_pick_state
no_stream test_type enable_think test_accuracy repeat npu_num metrics_info
length_mean length_std length_min length_max""".split())

# 负载口径必填（0.2.6 起，无默认值）。在拆组时就把关：缺参的错误**不该等** 3 分钟
# 可达性预检跑完才暴露。缺省值只保留给非口径参数（seed=0 纯随机、work_path=/tmp/prefix-ws）。
REQUIRED = {"concurrency", "input_len", "output_len", "data_num", "request_rate",
            "repeat_rate", "prefix_num", "prefix_test"}


def scalar(value):
    return isinstance(value, (str, int, float, bool))


path = sys.argv[1]
with open(path, "r", encoding="utf-8") as handle:
    for lineno, line in enumerate(handle, 1):
        text = line.strip()
        if not text:
            continue
        try:
            obj = json.loads(text)
        except ValueError as exc:
            print("输入第 %d 行不是合法 JSON：%s" % (lineno, exc), file=sys.stderr)
            raise SystemExit(2)
        if not isinstance(obj, dict):
            print("输入第 %d 行不是 JSON 对象：%s" % (lineno, text[:80]), file=sys.stderr)
            raise SystemExit(2)
        missing = REQUIRED - set(obj)
        if missing:
            print("输入第 %d 行缺少必填参数：%s（0.2.6 起负载口径必填、无默认值；"
                  "seed 缺省 0=纯随机，work_path 缺省 /tmp/prefix-ws）"
                  % (lineno, " ".join(sorted(missing))), file=sys.stderr)
            raise SystemExit(2)
        for key, value in obj.items():
            if key not in KNOWN:
                print("输入第 %d 行含未声明字段：%s" % (lineno, key), file=sys.stderr)
                raise SystemExit(2)
            if key in ("concurrency", "pods", "metrics_info"):
                items = value if isinstance(value, list) else [value]
                for item in items:
                    if not scalar(item):
                        print("输入第 %d 行：%s 的每一项必须是标量" % (lineno, key), file=sys.stderr)
                        raise SystemExit(2)
                    print("%s\t%s" % (key.upper(), item))
            elif isinstance(value, bool):
                print("%s\t%s" % (key.upper(), "true" if value else "false"))
            elif isinstance(value, (int, float, str)):
                print("%s\t%s" % (key.upper(), value))
            else:
                print("输入第 %d 行：%s 必须是标量或标量数组" % (lineno, key), file=sys.stderr)
                raise SystemExit(2)
PYPARSE
  then
    rm -f "${PARSED_TMP}" 2>/dev/null || true
    param_error "输入文件解析失败（见上一行报错，带行号）"
  fi
  local key val
  while IFS=$'\t' read -r key val; do
    [ -n "${key}" ] || continue
    val="${val%$'\r'}"   # 防御：Windows 自测时 python 可能写出 CRLF
    case "${key}" in
      CONCURRENCY) CONCURRENCY_LIST+=("${val}") ;;
      METRICS_INFO) METRICS_INFO_LIST+=("${val}") ;;
      PODS)        PODS_LIST+=("${val}") ;;
      # 输入字段名与 shell 变量名不一致的两处（漏了就会静默丢掉用户参数——评审 #62 同类坑）：
      # aisbench_extra_args 在脚本里叫 AISBENCH_EXTRA；summarizer 与工具名 summarize.py 撞名。
      AISBENCH_EXTRA_ARGS) AISBENCH_EXTRA="${val}" ;;
      SUMMARIZER)  SUMMARIZER_NAME="${val}" ;;
      *)           printf -v "${key}" '%s' "${val}" ;;
    esac
  done < "${PARSED_TMP}"
  rm -f "${PARSED_TMP}" 2>/dev/null || true
}

# --- CLI（独立运行通道 §5.10）：只有输入文件指针与公共参数 ------------------------
URL=""; MODEL_NAME=""; MODEL_PATH=""
INPUT_LEN=""; OUTPUT_LEN=""; DATA_NUM=""; REQUEST_RATE=""
DATASET_TYPE=""; PREFIX_NUM=""; REPEAT_RATE=""; PREFIX_TEST=""; SEED=""
SEED_PER_POINT=""; DP=""; DATASET=""; DATASET_PATH=""; WORK_PATH=""
SUMMARIZER_NAME=""; AISBENCH_CMD=""; AISBENCH_EXTRA=""; NUM_WARMUPS=""; RUN_TIMEOUT=""
KEEP_PICK_STATE=""; NO_STREAM="false"; TEST_TYPE=""; ENABLE_THINK="false"
TEST_ACCURACY="false"; REPEAT=""; NPU_NUM=""; LENGTH_MEAN=""; LENGTH_STD=""
LENGTH_MIN=""; LENGTH_MAX=""
CONCURRENCY_LIST=(); PODS_LIST=(); METRICS_INFO_LIST=()
HELP_REQUESTED="false"; UNKNOWN=(); PARSED_FILE=""

while [ $# -gt 0 ]; do
  arg="$1"; shift
  case "${arg}" in
    --help|-h)       HELP_REQUESTED="true"; continue ;;
    --params-file)   [ $# -ge 1 ] && { PARSED_FILE="$1"; shift; continue; } || { echo "--params-file 缺少路径" >&2; exit 2; } ;;
    --params-file=*) PARSED_FILE="${arg#*=}"; continue ;;
    --url)           [ $# -ge 1 ] && { URL="$1"; shift; continue; } || { echo "--url 缺少值" >&2; exit 2; } ;;
    --url=*)         URL="${arg#*=}"; continue ;;
    --model_name)    [ $# -ge 1 ] && { MODEL_NAME="$1"; shift; continue; } || { echo "--model_name 缺少值" >&2; exit 2; } ;;
    --model_name=*)  MODEL_NAME="${arg#*=}"; continue ;;
    --model_path)    [ $# -ge 1 ] && { MODEL_PATH="$1"; shift; continue; } || { echo "--model_path 缺少值" >&2; exit 2; } ;;
    --model_path=*)  MODEL_PATH="${arg#*=}"; continue ;;
    *)               UNKNOWN+=("${arg}") ;;   # 业务参数不走 argv（§5.3）
  esac
done

if [ "${HELP_REQUESTED}" = "true" ]; then
  param_error "收到 --help，未执行任何压测（用法见上方）"
fi

# --- 输入文件 = **每行一个实验组**（2026-11-30 重构）------------------------------
# 旧行为把整个 JSONL 当成"一份参数"（数组累加、标量后行覆盖），多组输入会被错误地
# 合并成一组：并发被去重、点目录跨组碰撞（point-8 被后一组覆盖）→ 只剩最后一组的结论。
# 新语义：**每行 = 一个独立实验组**，各自跑完整并发阶梯，结果按组聚合进同一份
# result.json / result.html / result.csv（组标识 = 行序号）。
# 第一遍：整体验证（JSON 合法 + 白名单 + concurrency 必填 + 每行一个对象），
# 并按行拆成组参数文件；组内校验在 prepare_group() 里做。
PARAMS_SOURCE=""
if [ -n "${PARSED_FILE}" ]; then PARAMS_SOURCE="${PARSED_FILE}";
elif [ -n "${AG_PARAMS_FILE:-}" ]; then PARAMS_SOURCE="${AG_PARAMS_FILE}";
elif [ -f /workspace/input/params.jsonl ]; then PARAMS_SOURCE=/workspace/input/params.jsonl; fi
[ -n "${PARAMS_SOURCE}" ] || param_error "缺少输入文件（每行一个实验组；业务参数只走输入文件，§5.3）"

GROUP_DIR="${TMPDIR:-/tmp}/prefix-groups"
rm -rf "${GROUP_DIR}" 2>/dev/null || true
mkdir -p "${GROUP_DIR}" || hard_fail "无法创建组参数目录 ${GROUP_DIR}"
GROUP_COUNT="$("${PYTHON}" - "${PARAMS_SOURCE}" "${GROUP_DIR}" <<'PYSPLIT'
import json
import os
import sys

KNOWN = set("""input_len output_len data_num concurrency request_rate dataset_type
prefix_num repeat_rate prefix_test seed seed_per_point dp dataset dataset_path work_path
summarizer aisbench_cmd aisbench_extra_args num_warmups run_timeout pods keep_pick_state
no_stream test_type enable_think test_accuracy repeat npu_num metrics_info
length_mean length_std length_min length_max""".split())

# 负载口径必填（0.2.6 起，无默认值）。在拆组时就把关：缺参的错误**不该等** 3 分钟
# 可达性预检跑完才暴露。缺省值只保留给非口径参数（seed=0 纯随机、work_path=/tmp/prefix-ws）。
# issue #233：concurrency（含空数组）与 repeat_rate 的语义校验也在这里前置——
# 本函数是所有输入的**权威预检门**（parse_params_file 只对已过本门的组文件再解析）。
REQUIRED = {"concurrency", "input_len", "output_len", "data_num", "request_rate",
            "repeat_rate", "prefix_num", "prefix_test"}


def scalar(value):
    return isinstance(value, (str, int, float, bool))


def fail(lineno, message):
    print(f"输入第 {lineno} 行：{message}", file=sys.stderr)
    raise SystemExit(2)


def check_repeat_rate(value, lineno):
    # 与 tool/generate_dataset.py 的 parse_prefix_ratio 同一口径（issue #233）：
    # "90%"、"0.9"、"90"（裸百分数）都合法；超界/写错在这里给带行号的一句话报错，
    # 而不是等预检之后每个并发点各炸一次裸 traceback。
    # 消息里含字面 %（"90%"、[0%,100%]），必须用 f-string——%-格式化会把 %、 当格式符炸掉。
    text = str(value).strip()
    try:
        if text.endswith("%"):
            v = float(text[:-1]) / 100.0
        else:
            v = float(text)
            if v > 1.0:
                v /= 100.0
    except ValueError:
        fail(lineno, f'repeat_rate 形如 "90%"、"90"（裸百分数）或 0.9，收到：{text}')
    if not (0.0 <= v <= 1.0):
        fail(lineno, f"repeat_rate 超出 [0%,100%]，收到：{text}")


src, outdir = sys.argv[1], sys.argv[2]
groups = 0
with open(src, "r", encoding="utf-8") as handle:
    for lineno, line in enumerate(handle, 1):
        text = line.strip()
        if not text:
            continue
        try:
            obj = json.loads(text)
        except ValueError as exc:
            print("输入第 %d 行不是合法 JSON：%s" % (lineno, exc), file=sys.stderr)
            raise SystemExit(2)
        if not isinstance(obj, dict):
            print("输入第 %d 行不是 JSON 对象：%s" % (lineno, text[:80]), file=sys.stderr)
            raise SystemExit(2)
        missing = REQUIRED - set(obj)
        if missing:
            print("输入第 %d 行缺少必填参数：%s（每个实验组要给全自己的负载口径，0.2.6 起无默认值）"
                  % (lineno, " ".join(sorted(missing))), file=sys.stderr)
            raise SystemExit(2)
        for key, value in obj.items():
            if key not in KNOWN:
                print("输入第 %d 行含未声明字段：%s" % (lineno, key), file=sys.stderr)
                raise SystemExit(2)
            if key == "repeat_rate":
                check_repeat_rate(value, lineno)
            if key in ("concurrency", "pods", "metrics_info"):
                items = value if isinstance(value, list) else [value]
                if key == "concurrency" and len(items) == 0:
                    fail(lineno, "concurrency 不能为空数组（至少给一个并发点，形如 [8,16,32]）")
                for item in items:
                    if not scalar(item):
                        print("输入第 %d 行：%s 的每一项必须是标量" % (lineno, key), file=sys.stderr)
                        raise SystemExit(2)
            elif not isinstance(value, (bool, int, float, str)):
                print("输入第 %d 行：%s 必须是标量或标量数组" % (lineno, key), file=sys.stderr)
                raise SystemExit(2)
        groups += 1
        # 每行 = 一组：原样落盘成组参数文件（组内再走 parse_params_file 细化校验）
        with open(os.path.join(outdir, "params-g%d.jsonl" % groups), "w",
                  encoding="utf-8", newline="\n") as out:
            out.write(text + "\n")
print(groups)
PYSPLIT
)" || param_error "输入文件校验失败（见上方 stderr，带行号）"
[ "${GROUP_COUNT}" -ge 1 ] || param_error "输入文件为空（每行一个实验组，至少一行）"
log "输入文件拆出 ${GROUP_COUNT} 个实验组（每行一组，各自跑完整并发阶梯）"

URL="${URL:-${AG_SERVED_URL:-}}"
MODEL_NAME="${MODEL_NAME:-${AG_SERVED_MODEL_NAME:-}}"
MODEL_PATH="${MODEL_PATH:-${AG_MODEL_PATH:-}}"
# 【kind 实测】tokenizer 目录是**硬要求**，不是"只有生成数据集才需要"：
# ais_bench 的 default_perf 汇总器自己会 `load_tokenizer(model_cfg["path"])` 来算
# 每条请求的 token 数（`workers.py → default_perf._load_details_perf_data`）。
# 于是路径给错/不存在时，压测会跑完、汇总阶段才报 UTILS-CFG-002 / UTILS-FILE-003，
# 白烧几分钟。这里提前判，并把该怎么做写进消息。
if [ -z "${MODEL_PATH}" ]; then
  param_error "缺少容器内 tokenizer 路径（公共参数 AG_MODEL_PATH，§5.4.1）：ais_bench 的性能汇总器要用它算 token 数。部署模式由 service-deploy 导出；外接模式（service:）目前平台不注入，可在 Task 里给 env: {AG_MODEL_PATH: /models/<模型名>}，或按 D-63 配统一共享挂载"
fi
case "${MODEL_PATH}" in
  /*) [ -d "${MODEL_PATH}" ] || param_error "AG_MODEL_PATH 指向的目录不存在：${MODEL_PATH}（容器内绝对路径；由 D-63 统一共享挂载或 Profile 挂载提供，本 Runner 不代管权重）" ;;
esac

[ "${#UNKNOWN[@]}" -eq 0 ] || param_error "无法识别的参数：${UNKNOWN[*]}（业务参数只走输入文件；公共参数用 --url / --model_name / --model_path）"
[ -n "${URL}" ] || param_error "缺少被测服务地址（--url 或环境变量 AG_SERVED_URL，公共参数 §5.4.1）"

# --- 组参数准备：重置 → 解析 → 默认值 → 校验 → 组内去重 --------------------------
# **每行 = 一个实验组**：每组独立解析、独立校验、独立跑完整阶梯。
# 重置必须先做：上一组漏设的键不得泄漏进下一组（多组输入的独立性问题）。
prepare_group() {
  local group_file="$1"
  INPUT_LEN=""; OUTPUT_LEN=""; DATA_NUM=""; REQUEST_RATE=""
  DATASET_TYPE=""; PREFIX_NUM=""; REPEAT_RATE=""; PREFIX_TEST=""; SEED=""
  SEED_PER_POINT=""; DP=""; DATASET=""; DATASET_PATH=""; WORK_PATH=""
  SUMMARIZER_NAME=""; AISBENCH_CMD=""; AISBENCH_EXTRA=""; NUM_WARMUPS=""; RUN_TIMEOUT=""
  KEEP_PICK_STATE=""; NO_STREAM="false"; TEST_TYPE=""; ENABLE_THINK="false"
  TEST_ACCURACY="false"; REPEAT=""; NPU_NUM=""; LENGTH_MEAN=""; LENGTH_STD=""
  LENGTH_MIN=""; LENGTH_MAX=""
  CONCURRENCY_LIST=(); PODS_LIST=(); METRICS_INFO_LIST=()

  parse_params_file "${group_file}"

  # 必填项（0.2.6 起）：负载口径不设默认——默认值会把「用户忘了填」掩盖成一次口径错误的
  # 实验（input_len 静默按 2048 跑完，结果里根本看不出口径不是你想测的那个）。缺了直接拒绝，
  # 一次把缺的列全，省得逐行补跑。
  local missing=()
  local req
  for req in INPUT_LEN OUTPUT_LEN DATA_NUM REQUEST_RATE REPEAT_RATE PREFIX_NUM PREFIX_TEST; do
    [ -n "${!req}" ] || missing+=("${req}")
  done
  [ ${#missing[@]} -eq 0 ] || param_error "g=${G} 缺少必填参数：${missing[*]}。负载口径每行必填（0.2.6 起无默认值）：input_len output_len data_num request_rate repeat_rate prefix_num prefix_test（concurrency 由输入校验先行把关）；seed 缺省 0=纯随机，work_path 缺省 /tmp/prefix-ws"

  # 其余走默认（与 runner.yaml 的 default 一致）
  SEED="${SEED:-0}"
  DATASET_TYPE="${DATASET_TYPE:-prefix_cache}"
  DP="${DP:-1}"; SEED_PER_POINT="${SEED_PER_POINT:-true}"
  KEEP_PICK_STATE="${KEEP_PICK_STATE:-false}"; TEST_TYPE="${TEST_TYPE:-stream}"
  SUMMARIZER_NAME="${SUMMARIZER_NAME:-default_perf}"; REPEAT="${REPEAT:-1}"; NPU_NUM="${NPU_NUM:-1}"
  NUM_WARMUPS="${NUM_WARMUPS-0}"; RUN_TIMEOUT="${RUN_TIMEOUT:-0}"; AISBENCH_CMD="${AISBENCH_CMD:-ais_bench}"
  # work_path 缺省 /tmp/prefix-ws（0.2.6 修复：0.2.5 只在 runner.yaml 里声明了默认，这里忘了
  # 应用——缺省会带着**空路径**撞进下面的 hard_fail，报错文案里路径位置是空的，用户被迫每次手填）
  WORK_PATH="${WORK_PATH:-/tmp/prefix-ws}"

  is_pos  "${INPUT_LEN}"  || param_error "g=${G} input_len 必须是正整数（≥1）"
  is_pos  "${OUTPUT_LEN}" || param_error "g=${G} output_len 必须是正整数（≥1）"
  is_pos  "${DATA_NUM}"   || param_error "g=${G} data_num 必须是正整数（≥1）"
  is_uint "${SEED}"       || param_error "g=${G} seed 必须是非负整数（0=不固定，不可复现）"
  is_pos  "${DP}"         || param_error "g=${G} dp 必须是正整数（≥1）"
  is_pos  "${PREFIX_NUM}" || param_error "g=${G} prefix_num 必须是正整数（≥1，0 会在数据集生成时除零）"
  is_pos  "${REPEAT}"     || param_error "g=${G} repeat 必须是正整数（≥1）"
  is_pos  "${NPU_NUM}"    || param_error "g=${G} npu_num 必须是正整数（≥1）"
  is_num  "${REQUEST_RATE}" || param_error "g=${G} request_rate 必须是非负数（0=不限速）"
  is_num  "${RUN_TIMEOUT}"  || param_error "g=${G} run_timeout 必须是非负数（秒，0=不限）"
  for c in "${CONCURRENCY_LIST[@]}"; do is_pos "${c}" || param_error "g=${G} concurrency 的每一项必须是正整数（≥1），收到：${c}"; done
  # 组内去重：同组重复并发值会共用同一个点目录（g${G}-c${C}）→ 结论串台。
  # 跨组重复是**合法的**（不同组 = 不同实验），不再全局去重——那正是多组输入被
  # 吞掉的根因（2026-11-30 用户反馈）。
  local deduped=()
  local c d already
  for c in "${CONCURRENCY_LIST[@]}"; do
    already="false"
    for d in ${deduped[@]+"${deduped[@]}"}; do [ "${d}" = "${c}" ] && already="true" && break; done
    [ "${already}" = "true" ] && { log "g=${G} concurrency 有重复值 ${c}，组内去重"; continue; }
    deduped+=("${c}")
  done
  CONCURRENCY_LIST=("${deduped[@]}")
  case "${DATASET_TYPE}" in prefix_cache|normal) ;; *) param_error "g=${G} dataset_type 只能是 prefix_cache 或 normal" ;; esac
  case "${TEST_TYPE}" in stream|text) ;; *) param_error "g=${G} test_type 只能是 stream 或 text" ;; esac
  case "${SUMMARIZER_NAME}" in default_perf|stable_stage) ;; *) param_error "g=${G} summarizer 只能是 default_perf 或 stable_stage" ;; esac
  for flag in PREFIX_TEST SEED_PER_POINT KEEP_PICK_STATE NO_STREAM ENABLE_THINK TEST_ACCURACY; do
    case "${!flag}" in true|false) ;; *) param_error "g=${G} ${flag} 只能是 true 或 false（收到 ${!flag}）" ;; esac
  done
  case "${REPEAT_RATE}" in
    *[!0-9.%]*|"") param_error "g=${G} repeat_rate 形如 \"90%\"、\"90\"（裸百分数）或 0.9，收到：${REPEAT_RATE}" ;;
  esac
  # metrics_info：每项要么是 http(s):// 开头的完整 URL，要么是 host:port（工具会补 /metrics）。
  # 首尾空白容忍（用户常从告警/文档里连空格一起拷），**中间**有空白直接拒。
  local cleaned=()
  for item in ${METRICS_INFO_LIST[@]+"${METRICS_INFO_LIST[@]}"}; do
    item="${item#"${item%%[![:space:]]*}"}"; item="${item%"${item##*[![:space:]]}"}"
    [ -n "${item}" ] || continue
    case "${item}" in
      *[[:space:]]*) param_error "g=${G} metrics_info 的每一项不能含空白，收到：${item}" ;;
      *@*) param_error "g=${G} metrics_info 不支持带凭据的 URL（user:pass@host）：凭据只走环境变量（§12.4），且本 Runner 暂不支持给 metrics 端点鉴权" ;;
      http://*|https://*) ;;
      *:*) ;;   # host:port 或 host:port/path
      *) param_error "g=${G} metrics_info 需要 http(s):// 开头的 URL 或 host:port，收到：${item}" ;;
    esac
    cleaned+=("${item}")
  done
  METRICS_INFO_LIST=(${cleaned[@]+"${cleaned[@]}"})
  if [ "${#METRICS_INFO_LIST[@]}" -gt 0 ] && [ "${#PODS_LIST[@]}" -gt 0 ]; then
    log "g=${G} 同时给了 metrics_info 与 pods：以 metrics_info 为准（pods 是旧参数）"
  fi
  if [ "${SEED_PER_POINT}" = "true" ] && [ "${#CONCURRENCY_LIST[@]}" -gt 1 ] && [ -n "${DATASET}" ]; then
    log "g=${G} 给了 dataset 且 seed_per_point=true：现成数据集不能被重新生成，按 false 处理（各点复用同一份数据集）"
    SEED_PER_POINT="false"
  fi
}

# --- 被测地址归一化 ------------------------------------------------------------
# 平台给的是 OpenAI base URL（形如 http://host:8000/v1）。ais_bench 用
# urljoin(base, "v1/chat/completions") 拼接口，所以**只去掉尾斜杠、不裁掉 /v1**：
# 裁掉会变成 .../chat/completions，留着尾斜杠会变成 .../v1/v1/chat/completions。
# 剩下的（host/port 拆分、IPv6、默认端口、host_ip 是否合法 IP）交给 config.py +
# prefix_env.resolve_target() 统一处理，本脚本不重复实现第二套解析。
TARGET="${URL}"
while [ "${TARGET%/}" != "${TARGET}" ]; do TARGET="${TARGET%/}"; done
export AGP_URL="${TARGET}"

# --- 跨组不变的全局注入 ---------------------------------------------------------
export AGP_MODEL_NAME="${MODEL_NAME}"
export AGP_MODEL_PATH="${MODEL_PATH}"
export AGP_SEED_GLOBAL=1
# 挑题记录放独立目录（不跟 CWD 走）：跨 attempt 不累积，同一 seed 才可复现。
# 允许外部预置 AGP_STATE_DIR（离线冒烟要用一个可控目录验证「记录被标满」的行为）。
STATE_DIR="${AGP_STATE_DIR:-${TMPDIR:-/tmp}/prefix-state}"
mkdir -p "${STATE_DIR}" || hard_fail "无法创建状态目录 ${STATE_DIR}"
export AGP_STATE_DIR="${STATE_DIR}"
# picked_ids 的清理**不在全局做**：keep_pick_state 是组参数（每行可不同），清不清
# 由工具按每点的 AGP_RESET_PICK_STATE 决定（POINT_ENV 注入）。全局清一次会把
# keep_pick_state=true 用例预填的挑题记录抹掉，回归测试就失去意义了。
export PYTHONUNBUFFERED=1
[ -n "${ENDPOINT_API_KEY:-}" ] && log "已通过环境变量注入 ENDPOINT_API_KEY（不进 argv、不落日志、不写进生成的模型配置）"

AISBENCH_VERSION="$(${PYTHON} -c 'import ais_bench.benchmark as m; print(getattr(m, "__version__", "unknown"))' 2>/dev/null || echo unknown)"
log "ais_bench：version=${AISBENCH_VERSION}（cmd 每组可不同）"
log "寻址：url=${TARGET} model_name=${MODEL_NAME} model_path=${MODEL_PATH}"
log "实验组：${GROUP_COUNT} 组（每行一组，各组独立跑完整并发阶梯）"

# --- 被测服务可达性预检（只为把错误说清楚，不替代 endpoint-probe）----------------
# 要给足耐心：kind 上新建 Pod 的头 1-2 分钟里 pod→service 的转发可能还没就绪
# （本机实测：precheck 第 7 次才 HTTP 200，而这里 3 次×10s 直接误判「不可达」，
# 白烧一个 Task）。12 次 × 10s + 5s 间隔 ≈ 3 分钟，远小于平台 watchdog。
# 精度模式同样要打服务，预检不再按 test_accuracy 跳过。
PROBE_OK="false"
for attempt in $(seq 1 12); do
  if "${PYTHON}" - "${TARGET}" <<'PYPROBE' >&2
import socket, sys
from urllib.parse import urlparse

url = sys.argv[1]
parsed = urlparse(url if "://" in url else "http://" + url)
host = parsed.hostname or ""
port = parsed.port or (443 if parsed.scheme == "https" else 80)
try:
    with socket.create_connection((host, port), timeout=10):
        sys.exit(0)
except OSError as exc:
    print(f"[probe] TCP 连不上 {host}:{port}：{exc}", file=sys.stderr)
    sys.exit(1)
PYPROBE
  then PROBE_OK="true"; [ "${attempt}" -gt 1 ] && log "可达性预检第 ${attempt} 次通过"; break; fi
  [ $(( attempt % 4 )) -eq 0 ] && log "可达性预检已重试 ${attempt} 次仍未通：${TARGET}"
  sleep 5
done
if [ "${PROBE_OK}" != "true" ]; then
  hard_fail "被测服务不可达：${TARGET}（约 3 分钟内 12 次 TCP 连接都失败）。若 precheck 是通过的，说明是集群网络还没就绪或 NetworkPolicy 没放行该端口" \
    "ENDPOINT_UNREACHABLE" "未执行任何压测" "true"
fi

# --- 清掉上次残留，保证本次产物不被复用（本地复用同一 OUT 时尤其重要）-----------
if [ -d "${POINTS_DIR}" ]; then
  rm -rf "${POINTS_DIR}" 2>/dev/null && log "已清理上次残留的 ${POINTS_DIR}"
fi
mkdir -p "${POINTS_DIR}" || hard_fail "无法创建产物目录 ${POINTS_DIR}"

# --- 逐组执行：每组 = JSONL 一行，独立跑完整并发阶梯 -----------------------------
# 组内点目录 g<组>-c<并发>（跨组不再碰撞）；数据集按组分目录（不同 input_len
# 本来就是不同数据集）。单点失败（3=数据集生成失败 / 5=超时 / 其他非零）记入失败
# 清单后**继续**跑后续组——只要有一个点出数，Task 就算 succeeded（失败进 notes）；
# 只有退出码 2（参数/配置错，会影响所有组）才立即终止。
POINT_FAILURES=()
OK_POINTS=0
TOTAL_POINTS=0
TOOL_RC=0
GLOBAL_IDX=0

for ((G=1; G<=GROUP_COUNT; G++)); do
  prepare_group "${GROUP_DIR}/params-g${G}.jsonl"

  # work_path：每行可不同——不存在就建，建不了/不可写就硬失败（组级错误，致命：
  # 工具要往 work_path 下写模型配置与数据集软链，此处失败后面全部无法进行）。
  if [ ! -d "${WORK_PATH}" ]; then
    mkdir -p "${WORK_PATH}" 2>/dev/null && log "g=${G} work_path 不存在，已创建：${WORK_PATH}"
  fi
  [ -d "${WORK_PATH}" ] || hard_fail "g=${G} work_path 不可用：${WORK_PATH}（不存在且建不出来）。容器内请用 /tmp 下的路径，例如 /tmp/prefix-ws —— 平台 Job 根文件系统只读，/benchmark 写不进去"
  if ! { : > "${WORK_PATH}/.argus-write-probe" 2>/dev/null; }; then
    hard_fail "g=${G} work_path 不可写：${WORK_PATH}。容器内请用 /tmp 下的路径，例如 /tmp/prefix-ws"
  fi
  rm -f "${WORK_PATH}/.argus-write-probe" 2>/dev/null || true

  # ais_bench 接线（每组的影子源码根）：
  #   * 数据集：AIS_BENCH_DATASETS_CACHE=<work_path>（相对数据集路径拼在这里）；
  #   * 模型配置：--config-dir <work_path>/ais_bench/benchmark/configs。
  # 都通过 POINT_ENV 注入（每组可不同，work_path 每行可设不同值）。
  GROUP_EXTRA="${AISBENCH_EXTRA:-}"
  if [ "${WORK_PATH}" != "/benchmark" ]; then
    GROUP_EXTRA="${GROUP_EXTRA:+${GROUP_EXTRA} }--config-dir ${WORK_PATH}/ais_bench/benchmark/configs"
  fi
  DATASETS_ROOT="${DATASET_PATH:-${PREFIX_OUT}/datasets}"

  log "实验组 g=${G}/${GROUP_COUNT}：input_len=${INPUT_LEN} output_len=${OUTPUT_LEN} data_num=${DATA_NUM} repeat_rate=${REPEAT_RATE} prefix_num=${PREFIX_NUM} dp=${DP} seed=${SEED} dataset_type=${DATASET_TYPE} 阶梯=${CONCURRENCY_LIST[*]}"

  if [ "${#PODS_LIST[@]}" -gt 0 ]; then
    GROUP_POD_INFO="$(printf '%s,' "${PODS_LIST[@]}" | sed 's/,$//')"
  else
    GROUP_POD_INFO=""
  fi
  # metrics_info（完整 URL，PD 分离场景）以 JSON 数组注入；为空时工具回退到 pods/默认端点。
  GROUP_METRICS_JSON="$(printf '%s\n' ${METRICS_INFO_LIST[@]+"${METRICS_INFO_LIST[@]}"} | json_array)"
  if [ "${#METRICS_INFO_LIST[@]}" -gt 0 ]; then
    log "g=${G} metrics 端点（metrics_info，${#METRICS_INFO_LIST[@]} 个）：${METRICS_INFO_LIST[*]}"
  elif [ "${#PODS_LIST[@]}" -gt 0 ]; then
    log "g=${G} metrics 端点（pods 旧参数）：${PODS_LIST[*]}"
  else
    log "g=${G} metrics 端点：未指定 → 用被测服务的 host:port（PD 分离时请填 metrics_info）"
  fi

  for C in "${CONCURRENCY_LIST[@]}"; do
    TOTAL_POINTS=$(( TOTAL_POINTS + 1 ))
    POINT_SEED="${SEED}"
    # seed=0（现在的默认）= 纯随机：不播种，各点、各轮的数据都不同；seed_per_point 只对 seed>0 有意义。
    if [ "${SEED_PER_POINT}" = "true" ] && [ "${SEED}" != "0" ]; then
      POINT_SEED=$(( SEED + GLOBAL_IDX ))
    fi
    if [ "${SEED_PER_POINT}" = "true" ]; then
      POINT_DATASET_PATH="${DATASETS_ROOT}/g${G}/c${C}"
    else
      POINT_DATASET_PATH="${DATASETS_ROOT}/g${G}/shared"
    fi
    POINT_DIR="${POINTS_DIR}/g${G}-c${C}"
    mkdir -p "${POINT_DIR}" || { hard_fail "无法创建点目录 ${POINT_DIR}"; }
    if [ ! -d "${POINT_DATASET_PATH}" ]; then
      mkdir -p "${POINT_DATASET_PATH}" 2>/dev/null || hard_fail "dataset_path 不可用：${POINT_DATASET_PATH}（建不出来，容器内请落在 /workspace/output 或 /tmp 下）"
    fi

    CMD=("${PYTHON}" "${TOOL_ENTRY}")
    add_opt() { [ -n "$2" ] && CMD+=("$1" "$2"); return 0; }
    add_opt --input_len "${INPUT_LEN}"
    add_opt --output_len "${OUTPUT_LEN}"
    add_opt --data_num "${DATA_NUM}"
    add_opt --concurrency "${C}"
    add_opt --request_rate "${REQUEST_RATE}"
    add_opt --test_type "${TEST_TYPE}"
    add_opt --dataset "${DATASET}"
    add_opt --dataset_type "${DATASET_TYPE}"
    add_opt --prefix_num "${PREFIX_NUM}"
    add_opt --repeat_rate "${REPEAT_RATE}"
    add_opt --seed "${POINT_SEED}"
    add_opt --dp "${DP}"
    add_opt --repeat "${REPEAT}"
    add_opt --npu_num "${NPU_NUM}"
    add_opt --length_mean "${LENGTH_MEAN}"
    add_opt --length_std "${LENGTH_STD}"
    add_opt --length_min "${LENGTH_MIN}"
    add_opt --length_max "${LENGTH_MAX}"
    [ "${PREFIX_TEST}" = "true" ] && CMD+=(--prefix_test)
    [ "${ENABLE_THINK}" = "true" ] && CMD+=(--enable_think)
    [ "${TEST_ACCURACY}" = "true" ] && CMD+=(--test_accuracy)

    POINT_ENV=(
      "AGP_DATASET_PATH=${POINT_DATASET_PATH}"
      "AGP_OUTPUT_DIR=${POINT_DIR}/work"
      "AGP_EVENTS=${POINT_DIR}/events.jsonl"
      "AGP_CONCURRENCY=${C}"
      "AGP_GROUP=${G}"
      "AGP_WORK_PATH=${WORK_PATH}"
      "AGP_MODEL_NAME=${MODEL_NAME}"
      "AGP_MODEL_PATH=${MODEL_PATH}"
      "AGP_SUMMARIZER=${SUMMARIZER_NAME}"
      "AGP_AISBENCH_CMD=${AISBENCH_CMD}"
      "AGP_NUM_WARMUPS=${NUM_WARMUPS}"
      "AGP_RUN_TIMEOUT=${RUN_TIMEOUT}"
      "AGP_AISBENCH_EXTRA_ARGS=${GROUP_EXTRA}"
      "AIS_BENCH_DATASETS_CACHE=${WORK_PATH}"
      "AGP_RESET_PICK_STATE=$( [ "${KEEP_PICK_STATE}" = "true" ] && echo 0 || echo 1 )"
    )
    [ -n "${GROUP_POD_INFO}" ] && POINT_ENV+=("AGP_POD_INFO=${GROUP_POD_INFO}")
    # metrics_info 永远注入（空数组时工具自己回退），保证上一组的端点不会泄漏到下一组。
    POINT_ENV+=("AGP_METRICS_INFO=${GROUP_METRICS_JSON}")
    log "g=${G} 并发点 c=${C}（全局第 ${TOTAL_POINTS} 点）：seed=${POINT_SEED} dataset_path=${POINT_DATASET_PATH} 输出=${POINT_DIR}"
    # 工具的日志（含 ais_bench 的输出）一律落进 LOG；NO_STREAM=true 时不打到 stdout
    #（长跑一屏几万行，平台日志框只装 stdout，见 §5.2）。
    if [ "${NO_STREAM}" = "true" ]; then
      ( cd "${POINT_DIR}" || exit 2; env "${POINT_ENV[@]}" "${CMD[@]}" ) >>"${LOG}" 2>&1
      RC=$?
    else
      ( cd "${POINT_DIR}" || exit 2; env "${POINT_ENV[@]}" "${CMD[@]}" ) 2>&1 | tee -a "${LOG}"
      RC="${PIPESTATUS[0]}"
    fi
    TOOL_RC="${RC}"
    log "g=${G} 并发点 c=${C} 结束：工具退出码 ${RC}"

    case "${RC}" in
      0) OK_POINTS=$(( OK_POINTS + 1 )) ;;
      2) POINT_FAILURES+=("g=${G} c=${C} 参数/配置错误（退出码 2）")
         log "参数/配置错误，影响所有组，立即终止"
         hard_fail "工具报参数/配置错误（g=${G} 并发点 c=${C}，退出码 2）：见 logs/prefix.log 与 ${POINT_DIR}/events.jsonl" \
           "VALIDATION_ERROR" "常见原因：AGP_* 环境变量给坏、dataset 指向不存在的文件" ;;
      3) POINT_FAILURES+=("g=${G} c=${C} 数据集生成失败（退出码 3）")
         log "g=${G} 数据集生成失败：本 Runner 已在跑前清理挑题记录（picked_ids），不是 FAQ 里那种跨次累积；更可能是 prefix_num/data_num 超出 GSM8K 约 1300 行的容量，或 model_path/tokenizer 不对。继续跑后续组/点" ;;
      5) POINT_FAILURES+=("g=${G} c=${C} 超时（退出码 5）")
         log "g=${G} 并发点 c=${C} 超时（run_timeout=${RUN_TIMEOUT}s），已按进程组终止。继续跑后续组/点" ;;
      *) POINT_FAILURES+=("g=${G} c=${C} 失败（退出码 ${RC}）") ;;
    esac
    GLOBAL_IDX=$(( GLOBAL_IDX + 1 ))
  done
done

# --- 结论 ----------------------------------------------------------------------
if [ "${OK_POINTS}" -gt 0 ]; then
  STATUS="succeeded"; CODE=""; EXIT_CODE=0; RETRYABLE="false"
  REASON="完成 ${OK_POINTS}/${TOTAL_POINTS} 个并发点（${GROUP_COUNT} 组）"
else
  STATUS="failed"; EXIT_CODE=1
  # 码的区分：全部失败点都是超时（退出码 5）→ RUNNER_TIMEOUT 且 retryable=true
  #（减载重跑有意义）；混有其他失败 → RUNNER_NONZERO_EXIT（§5.8，kind 实测口径）。
  CODE="RUNNER_NONZERO_EXIT"; RETRYABLE="false"
  if [ "${#POINT_FAILURES[@]}" -gt 0 ]; then
    all_timeout="true"
    for f in ${POINT_FAILURES[@]+"${POINT_FAILURES[@]}"}; do
      case "$f" in *"（退出码 5）"*) ;; *) all_timeout="false" ;; esac
    done
    [ "${all_timeout}" = "true" ] && { CODE="RUNNER_TIMEOUT"; RETRYABLE="true"; }
  fi
  REASON="${TOTAL_POINTS} 个并发点（${GROUP_COUNT} 组）全部失败：$(printf '%s; ' ${POINT_FAILURES[@]+"${POINT_FAILURES[@]}"})"
fi
NOTE="$( [ "${#POINT_FAILURES[@]}" -gt 0 ] && printf '失败的并发点：%s' "$(printf '%s; ' ${POINT_FAILURES[@]+"${POINT_FAILURES[@]}"})" )"

log "结论：status=${STATUS} code=${CODE:-<无>} 成功点=${OK_POINTS}/${TOTAL_POINTS}（${GROUP_COUNT} 组） ${REASON}"
if ! AG_STATUS="${STATUS}" AG_CODE="${CODE}" AG_REASON="${REASON}" \
     AG_RETRYABLE="${RETRYABLE}" AG_RC="${TOOL_RC}" AG_EXTRA_NOTE="${NOTE}" write_result; then
  log "result.json 写入失败（本 Runner 的产物即 result.json，D-74 三选一）"
  printf '{"schema_version":"2.0","task_id":"%s","attempt_no":%s,"runner_seq":%s,"runner":{"name":"aisbench-prefix","version":"%s","image_ref":"%s"},"status":"failed","started_at":"%s","finished_at":"%s","metrics":[],"error":{"code":"RUNNER_NONZERO_EXIT","message":"result.json 写入失败","detail":{},"retryable":false},"artifacts":[]}\n' \
    "${TASK_ID}" "$(num_or "${ATTEMPT_NO}" 1)" "$(num_or "${RUNNER_SEQ}" 1)" "${VERSION}" "${IMAGE_REF}" \
    "${STARTED}" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" > "${RESULT}" 2>/dev/null || true
  exit 2
fi
log "产物：${PREFIX_OUT}（points/g<组>-c<并发>/{events.jsonl,aisbench.log,aisbench_result.csv,work/}、datasets/g<组>/）"
exit "${EXIT_CODE}"
