#!/usr/bin/env bash
# 镜像自验：在**真实镜像**里按平台调用方式跑一遍，验证约定层是否成立。
#
# 为什么需要它：`tests/smoke.sh` 跑在宿主机上，验的是 Python 逻辑；
# 它证明不了镜像本身——路径、UID、可执行位、ais_bench 是否真装上、
# 只读根文件系统下能不能写，全都只有进容器才知道。
#
# 用法（在仓库根执行）：
#   ./runners/<name>/tests/verify_image.sh <镜像>
#
# 例：
#   ./runners/aisbench-acc/tests/verify_image.sh \
#       registry.dev.huawei.com/flash_stor/argus-runner-aisbench-acc:0.1.0
#
# 退出码：0 全过 / 1 有失败项
set -uo pipefail
# 有些调用环境（容器内、CI 的裸 shell）不带标准 PATH，dirname/basename 会 "command not found"。
# 只补到 PATH 尾部，不覆盖调用方已有的优先级。
case ":$PATH:" in
  *":/usr/bin:"*) ;;
  *) PATH="$PATH:/usr/local/bin:/usr/bin:/bin" ;;
esac
export PATH

IMG="${1:-}"
RUNNER="$(basename "$(cd "$(dirname "$0")/.." && pwd)")"
if [ -z "$IMG" ]; then
  echo "用法: $0 <镜像引用>" >&2
  exit 2
fi

PASS=0
FAIL=0
ok()   { PASS=$((PASS + 1)); printf '  \033[32mPASS\033[0m %s\n' "$1"; }
bad()  { FAIL=$((FAIL + 1)); printf '  \033[31mFAIL\033[0m %s\n' "$1"; }
head2() { printf '\n== %s ==\n' "$1"; }

# 平台给 Runner 的不是 root，且根文件系统只读（PSA restricted）。
# 这里完整复刻：非 root + readOnlyRootFilesystem + 只给 /workspace/output 与 /tmp 可写。
DOCKER_ARGS=(
  --rm
  --user 10001:10001
  --read-only
  --tmpfs /tmp:rw,size=512m
  -v "$(mktemp -d)":/workspace/output
  -e AG_OUTPUT_DIR=/workspace/output
  -e AG_SERVED_URL=http://127.0.0.1:18080/v1
  -e AG_SERVED_MODEL_NAME=verify-model
  -e AG_MODEL_PATH=/models
  -e HOME=/tmp
)

run_in() { docker run "${DOCKER_ARGS[@]}" "$@"; }

head2 "镜像基础"
docker image inspect "$IMG" >/dev/null 2>&1 \
  && ok "镜像存在：$IMG" \
  || { bad "镜像不存在：$IMG（先 docker tag / docker pull）"; echo; echo "共 $PASS 通过 / $FAIL 失败"; exit 1; }

# 架构：看清是哪一种，避免在 arm64 机器上验 amd64 镜像时误判
arch="$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$IMG")"
echo "  INFO 架构 $arch"

# ---- 1. 身份与非 root ------------------------------------------------
head2 "身份（§13.2 非 root）"
uid="$(docker run --rm --entrypoint id "$IMG" -u 2>/dev/null | tr -d '\r')"
[ "$uid" = "10001" ] && ok "默认用户 UID=10001" || bad "默认用户应为 10001，实际 ${uid:-<空>}"

# ---- 2. entry 可执行（§5.6 步骤 3）------------------------------------
head2 "entry 契约（§5.2 / §5.6）"
entry="$(docker image inspect --format '{{json .Config.Entrypoint}}' "$IMG")"
case "$entry" in
  *'"/runner/run.sh"'*) ok "ENTRYPOINT 是 exec form 的 /runner/run.sh" ;;
  *) bad "ENTRYPOINT 应含 /runner/run.sh，实际 $entry" ;;
esac
if run_in --entrypoint sh "$IMG" -c 'test -x /runner/run.sh'; then
  ok "容器内 /runner/run.sh 具备执行位"
else
  bad "容器内 /runner/run.sh 不可执行"
fi
# CRLF 会让 `#!/usr/bin/env bash` 变成 `bash\r`（Dockerfile 注释里点名的坑）。
# 注意读**整行**再判：head -c2 只拿到 "#!"，看不到行尾的 \r。
if run_in --entrypoint sh "$IMG" -c "head -n1 /runner/run.sh | od -An -c | grep -q '\\\\r'"; then
  bad "/runner/run.sh 含 CRLF 行尾（会导致 bash\\r not found）"
else
  ok "/runner/run.sh 是 LF 行尾"
fi

# ---- 3. 只读根文件系统下可写点 ---------------------------------------
head2 "可写性（PSA restricted：根只读）"
if run_in --entrypoint sh "$IMG" -c 'touch /probe 2>/dev/null'; then
  bad "根文件系统可写（不符合 restricted，实跑时平台的 readOnly 会覆盖，但镜像不该依赖它）"
else
  ok "根文件系统只读（符合 PSA restricted）"
fi
if run_in --entrypoint sh "$IMG" -c 'touch "$AG_OUTPUT_DIR/.probe" && rm -f "$AG_OUTPUT_DIR/.probe"'; then
  ok "AG_OUTPUT_DIR 可写"
else
  bad "AG_OUTPUT_DIR 不可写"
fi
if run_in --entrypoint sh "$IMG" -c 'touch /tmp/.probe && rm -f /tmp/.probe'; then
  ok "/tmp 可写"
else
  bad "/tmp 不可写"
fi

# ---- 4. 依赖齐备 ------------------------------------------------------
head2 "运行时依赖"
if run_in --entrypoint sh "$IMG" -c 'command -v ais_bench >/dev/null'; then
  ok "ais_bench 在 PATH 里"
  ver="$(run_in --entrypoint sh "$IMG" -c 'ais_bench --help 2>&1 | head -1' | tr -d '\r')"
  echo "  INFO ais_bench --help 首行：${ver:0:60}"
else
  bad "找不到 ais_bench"
fi
if run_in --entrypoint sh "$IMG" -c 'python3 -c "import ais_bench.benchmark" 2>/dev/null'; then
  ok "可 import ais_bench.benchmark"
else
  bad "import ais_bench.benchmark 失败"
fi
if run_in --entrypoint sh "$IMG" -c 'python3 -c "import sys; sys.exit(0)"'; then
  ok "python3 可用"
else
  bad "python3 不可用"
fi

# ---- 4b. perf 独有：vendor 进来的 prefix 工具链 -----------------------
head2 "prefix 工具链（本 Runner 独有）"
for f in /runner/run_perf.py /runner/result_mapping.py /runner/tool/prefix_bench.py \
         /runner/tool/hit_rate_collector.py /runner/tool/dataset_generator.py \
         /runner/tool/result_writer.py /runner/tool/config.py; do
  if run_in --entrypoint sh "$IMG" -c "test -f $f"; then
    ok "存在 $f"
  else
    bad "缺失 $f"
  fi
done
# 这些是 Python 源码，语法错误只有在容器里的 python 版本上才暴露
if run_in --entrypoint sh "$IMG" -c \
    'cd /runner && python3 -c "
import ast, sys
for p in [\"run_perf.py\",\"result_mapping.py\",\"tool/prefix_bench.py\",\"tool/hit_rate_collector.py\",\"tool/dataset_generator.py\",\"tool/result_writer.py\"]:
    ast.parse(open(p, encoding=\"utf-8\").read(), p)
"'; then
  ok "全部 .py 语法可解析"
else
  bad "有 .py 语法错误"
fi
# 工具依赖：requirements.txt 里的包必须真的装上
if run_in --entrypoint sh "$IMG" -c 'python3 -c "import requests"'; then
  ok "import requests 可用"
else
  bad "import requests 失败（tool/ 依赖）"
fi

# ---- 5. 参数错误应 exit 2（§5.8）-------------------------------------
head2 "退出码三态（§5.8）"
# 无障碍场景：什么输入都不给 → 应报参数错误而非崩溃
out="$(run_in "$IMG" 2>&1)"; rc=$?
if [ "$rc" = "2" ]; then
  ok "无输入时退出码 2（参数错误）"
else
  bad "无输入时应退出码 2，实际 $rc"
  printf '%s\n' "$out" | tail -3 | sed 's/^/      /'
fi
# 非法 JSONL → 2
tmpd="$(mktemp -d)"
printf '{not json}\n' > "$tmpd/params.jsonl"
out="$(docker run "${DOCKER_ARGS[@]}" -v "$tmpd":/workspace/input "$IMG" 2>&1)"; rc=$?
[ "$rc" = "2" ] && ok "非法 JSONL 时退出码 2" || bad "非法 JSONL 时应为 2，实际 $rc"

# ---- 5b. 模式条件必填（本 Runner 独有：跨字段约束归 Runner，§5.4）----
# `datasets` 只在 perf 必填、`rounds` 只在 prefix 必填，两项都声明 required:false，
# 所以「缺了对应模式的必填项」必须由 Runner 自己报参数错误（退出码 2）。
head2 "模式条件必填（§5.4 跨字段约束）"
tmpd2="$(mktemp -d)"
printf '{"mode":"perf"}\n' > "$tmpd2/params.jsonl"
out="$(docker run "${DOCKER_ARGS[@]}" -v "$tmpd2":/workspace/input "$IMG" 2>&1)"; rc=$?
[ "$rc" = "2" ] && ok "mode=perf 缺 datasets → 退出码 2" \
  || bad "mode=perf 缺 datasets 应为 2，实际 $rc"

printf '{"mode":"prefix"}\n' > "$tmpd2/params.jsonl"
out="$(docker run "${DOCKER_ARGS[@]}" -v "$tmpd2":/workspace/input "$IMG" 2>&1)"; rc=$?
[ "$rc" = "2" ] && ok "mode=prefix 缺 rounds → 退出码 2" \
  || bad "mode=prefix 缺 rounds 应为 2，实际 $rc"

# mode 只接受 perf/prefix；乱填应被挡下
printf '{"mode":"bogus"}\n' > "$tmpd2/params.jsonl"
out="$(docker run "${DOCKER_ARGS[@]}" -v "$tmpd2":/workspace/input "$IMG" 2>&1)"; rc=$?
[ "$rc" = "2" ] && ok "mode=bogus → 退出码 2" || bad "mode=bogus 应为 2，实际 $rc"

echo
echo "共 $PASS 通过 / $FAIL 失败"
[ "$FAIL" -eq 0 ] || exit 1
