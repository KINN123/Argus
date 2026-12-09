#!/usr/bin/env bash
# 容器内自验（aisbench-acc）：在**正在运行的容器里**直接执行，不需要集群权限。
#
# 用法（容器内）：
#   bash /tmp/selfcheck.sh
#   bash /tmp/selfcheck.sh --url http://10.0.0.5:8000/v1 --model qwen3-32b
#
# 只读根文件系统下也能跑：全部临时文件写 /tmp，产物写 $AG_OUTPUT_DIR。
set -uo pipefail
case ":$PATH:" in *":/usr/bin:"*) ;; *) PATH="$PATH:/usr/local/bin:/usr/bin:/bin";; esac
export PATH

PASS=0; FAIL=0
ok()  { PASS=$((PASS+1)); printf '  \033[32mPASS\033[0m %s\n' "$1"; }
bad() { FAIL=$((FAIL+1)); printf '  \033[31mFAIL\033[0m %s\n' "$1"; }
info(){ printf '  \033[36mINFO\033[0m %s\n' "$1"; }
head2(){ printf '\n== %s ==\n' "$1"; }

# --- 可选：临时覆盖被测服务（只影响本次自验，不改容器 env）
while [ $# -gt 0 ]; do
  case "$1" in
    --url)   AG_SERVED_URL="$2"; shift 2 ;;
    --model) AG_SERVED_MODEL_NAME="$2"; shift 2 ;;
    --key)   ENDPOINT_API_KEY="$2"; shift 2 ;;
    *) echo "未知参数 $1" >&2; exit 2 ;;
  esac
done
export AG_SERVED_URL="${AG_SERVED_URL:-}" AG_SERVED_MODEL_NAME="${AG_SERVED_MODEL_NAME:-}"

echo "==================== aisbench-acc 容器内自验 ===================="
info "主机名 $(hostname)  用户 uid=$(id -u) gid=$(id -g)"
info "AG_OUTPUT_DIR=${AG_OUTPUT_DIR:-<未设置>}"
info "AG_SERVED_URL=${AG_SERVED_URL:-<未设置>}"
info "AG_SERVED_MODEL_NAME=${AG_SERVED_MODEL_NAME:-<未设置>}"
info "AG_MODEL_PATH=${AG_MODEL_PATH:-<未设置>}"

# ---------------------------------------------------------------- 1 身份
head2 "1. 运行身份与 entry（§13.2 / §5.6）"
[ "$(id -u)" = "10001" ] && ok "uid=10001（非 root）" || bad "uid=$(id -u)，期望 10001"
[ -x /runner/run.sh ] && ok "/runner/run.sh 可执行" || bad "/runner/run.sh 不可执行"
# 注意：文件不存在时 head 会失败、管道输出为空，grep -q '\r' 也失败——
# 不加 -f 判断就会把"读不到"误报成"是 LF"。所以先确认存在再判行尾。
if [ ! -f /runner/run.sh ]; then
  bad "/runner/run.sh 不存在，无法判断行尾"
elif head -n1 /runner/run.sh | od -An -c | grep -q '\\r'; then
  bad "/runner/run.sh 含 CRLF"
else
  ok "/runner/run.sh 是 LF 行尾"
fi
[ -f /runner/run_acc.py ] && ok "/runner/run_acc.py 存在" || bad "/runner/run_acc.py 缺失"

# ---------------------------------------------------------------- 2 可写性
head2 "2. 可写性（PSA restricted）"
for d in "${AG_OUTPUT_DIR:-/workspace/output}" /tmp; do
  if [ -w "$d" ] && touch "$d/.probe" 2>/dev/null; then
    ok "$d 可写"; rm -f "$d/.probe"
  else
    bad "$d 不可写"
  fi
done
if touch /probe 2>/dev/null; then
  rm -f /probe; info "根文件系统可写（实跑时平台会强制只读，但镜像不该依赖它）"
else
  ok "根文件系统只读"
fi

# ---------------------------------------------------------------- 3 依赖
head2 "3. 依赖"
if command -v ais_bench >/dev/null 2>&1; then
  ok "ais_bench 在 PATH：$(command -v ais_bench)"
  if ais_bench --help >/dev/null 2>&1; then
    ok "ais_bench --help 可执行"
  else
    bad "ais_bench --help 失败（装了但跑不起来）"
  fi
else
  bad "找不到 ais_bench"
fi
python3 -c 'import ais_bench.benchmark' 2>/dev/null \
  && ok "import ais_bench.benchmark 成功" || bad "import ais_bench.benchmark 失败"
python3 -c 'import sys; print("      python", sys.version.split()[0])'

# ---------------------------------------------------------------- 4 前置
head2 "4. 前置参数"
if [ -n "${AG_SERVED_URL:-}" ]; then
  ok "AG_SERVED_URL 已设置"
else
  bad "AG_SERVED_URL 未设置（平台应注入 §5.4.1）"
fi
if [ -n "${AG_SERVED_MODEL_NAME:-}" ]; then
  ok "AG_SERVED_MODEL_NAME 已设置"
else
  bad "AG_SERVED_MODEL_NAME 未设置"
fi
if [ -n "${AG_MODEL_PATH:-}" ] && [ -d "${AG_MODEL_PATH}" ]; then
  ok "AG_MODEL_PATH 存在：${AG_MODEL_PATH}"
  # ais_bench 要 load_tokenizer，这两个文件至少有一个
  if [ -f "$AG_MODEL_PATH/tokenizer_config.json" ] || \
     [ -f "$AG_MODEL_PATH/tokenizer.json" ] || \
     [ -f "$AG_MODEL_PATH/config.json" ]; then
    ok "权重目录看起来有 tokenizer/config"
  else
    bad "权重目录里没有 tokenizer_config.json / tokenizer.json / config.json —— load_tokenizer 会失败"
  fi
else
  bad "AG_MODEL_PATH 未设置或不存在：${AG_MODEL_PATH:-<空>}（ais_bench 硬依赖）"
fi

# ---------------------------------------------------------------- 5 服务连通
head2 "5. 被测服务连通性"
if [ -n "${AG_SERVED_URL:-}" ]; then
  base="${AG_SERVED_URL%/}"
  # 平台给的是 .../v1；OpenAI 兼容的 models 端点在同一 base 下
  if curl -fsS --max-time 10 "$base/models" >/tmp/_models.json 2>/tmp/_models.err; then
    ok "GET $base/models 成功"
    head -c 300 /tmp/_models.json; echo
  else
    bad "GET $base/models 失败：$(head -1 /tmp/_models.err 2>/dev/null)"
    info "若服务没有 /models 端点（只有 /completions），这一项可忽略"
  fi
  if [ -n "${ENDPOINT_API_KEY:-}" ]; then
    info "ENDPOINT_API_KEY 已设置（不回显）"
  else
    info "ENDPOINT_API_KEY 未设置（服务不需要鉴权时可忽略）"
  fi
fi

# ---------------------------------------------------------------- 6 参数校验
head2 "6. 参数校验退出码（§5.8 应为 2）"
W=/tmp/_selfcheck; rm -rf "$W"; mkdir -p "$W/in" "$W/out"
printf '{not json}\n' > "$W/in/bad.jsonl"
AG_OUTPUT_DIR="$W/out" python3 /runner/run_acc.py --params-file "$W/in/bad.jsonl" >/dev/null 2>&1
rc=$?
[ "$rc" = "2" ] && ok "非法 JSONL → 2" || bad "非法 JSONL 应为 2，实际 $rc"

printf '{}\n' > "$W/in/nods.jsonl"
AG_OUTPUT_DIR="$W/out" python3 /runner/run_acc.py --params-file "$W/in/nods.jsonl" >/dev/null 2>&1
rc=$?
[ "$rc" = "2" ] && ok "缺 datasets → 2" || bad "缺 datasets 应为 2，实际 $rc"

printf '{"datasets":[]}\n' > "$W/in/empty.jsonl"
AG_OUTPUT_DIR="$W/out" python3 /runner/run_acc.py --params-file "$W/in/empty.jsonl" >/dev/null 2>&1
rc=$?
[ "$rc" = "2" ] && ok "datasets 空数组 → 2" || bad "空 datasets 应为 2，实际 $rc"

# ---------------------------------------------------------------- 7 通信探针
head2 "7. 单请求探针（验证真的能出 token）"
if [ -n "${AG_SERVED_URL:-}" ] && [ -n "${AG_SERVED_MODEL_NAME:-}" ]; then
  base="${AG_SERVED_URL%/}"
  auth=()
  [ -n "${ENDPOINT_API_KEY:-}" ] && auth=(-H "Authorization: Bearer ${ENDPOINT_API_KEY}")
  payload=$(printf '{"model":"%s","messages":[{"role":"user","content":"hi"}],"max_tokens":8}' "$AG_SERVED_MODEL_NAME")
  if curl -fsS --max-time 30 -H 'Content-Type: application/json' "${auth[@]}" \
       -d "$payload" "$base/chat/completions" >/tmp/_chat.json 2>/tmp/_chat.err; then
    ok "POST $base/chat/completions 成功"
    python3 - <<'PY'
import json
try:
    d = json.load(open("/tmp/_chat.json"))
    ch = d.get("choices") or []
    txt = (ch[0].get("message") or {}).get("content") if ch else None
    print("      返回:", repr(txt)[:120])
    if d.get("usage"):
        print("      usage:", d["usage"])
except Exception as e:
    print("      解析响应失败:", e)
PY
  else
    bad "POST $base/chat/completions 失败：$(head -1 /tmp/_chat.err 2>/dev/null)"
  fi
else
  info "跳过（缺 AG_SERVED_URL 或 AG_SERVED_MODEL_NAME）"
fi

echo
echo "==================== 共 $PASS 通过 / $FAIL 失败 ===================="
[ "$FAIL" -eq 0 ] || exit 1
