#!/usr/bin/env bash
# =============================================================================
# Argus Runner: aisbench-acc —— AISBench 精度评测（迁移自 Jenkins TEST_TYPE=acc）
#
# 契约：design/ARCHITECTURE.md §5.2（entry）/§5.3（输入文件 + env + 产物）/
#       §5.4.1（公共参数）/§5.8（退出码）/§12.4（环境变量与凭据）/附录 A（result.json 2.0）
#
# 本脚本只做 Argus 契约层，业务逻辑全在 run_acc.py：
#   1. 输入三通道优先级（§5.3）：--params-file > $AG_PARAMS_FILE > /workspace/input/params.jsonl
#   2. 独立运行通道（§5.10）：--url / --model_name / --model_path 覆盖 AG_SERVED_*
#   3. 退出码三态（§5.8）：0 成功 / 1 业务失败 / 2 参数或输入错误
# 参数解析、ais_bench 命令拼装、分数解析、result.json 生成都在 run_acc.py 里，
# 避免 shell 与 python 两套逻辑各写一份、彼此漂移。
#
# 产物（写 $AG_OUTPUT_DIR；D-74 三选一，本 Runner 产出 result.json + result.csv）：
#   result.json              平台长表（附录 A schema 2.0）
#   accuracy_result.csv      人看/二次处理的宽表（一行 = 数据集 × 指标）
#   logs/acc.log             本 Runner + 每个数据集的 ais_bench 完整输出
#   acc_out/ds<i>_<dataset>/ 每个数据集：model_config.py（实际使用的模型配置）+ ais_bench 产物
#   acc_out/models/          本次运行生成的全部 ais_bench 模型配置（可审计）
# =============================================================================
set -uo pipefail   # 不用 -e：任何一步失败也要让 run_acc.py 把 result.json 写出来（§5.9）

# 自身位置：镜像里是 /runner，仓库里直接跑就是 runners/aisbench-acc——两种情况同构。
SELF="${BASH_SOURCE[0]}"
command -v readlink >/dev/null 2>&1 && SELF="$(readlink -f "${SELF}" 2>/dev/null || printf '%s' "${SELF}")"
RUNNER_DIR="${RUNNER_DIR:-$(cd "$(dirname "${SELF}")" && pwd)}"

# 解释器可覆盖（本地 venv 里跑时 PYTHON=/path/to/venv/bin/python；镜像里默认 python3）
PYTHON="${PYTHON:-python3}"
DRIVER="${RUNNER_DIR}/run_acc.py"

OUT="${AG_OUTPUT_DIR:-/workspace/output}"
mkdir -p "${OUT}/logs" 2>/dev/null || {
  echo "[aisbench-acc] 无法创建产物目录 ${OUT}/logs（平台要求 AG_OUTPUT_DIR 可写）" >&2
  exit 2
}

# 版本由镜像构建期注入（AG_RUNNER_VERSION），缺省值与 runner.yaml.version 保持一致。
export AG_RUNNER_VERSION="${AG_RUNNER_VERSION:-0.1.0}"

if [ ! -f "${DRIVER}" ]; then
  echo "[aisbench-acc] 驱动脚本缺失：${DRIVER}（镜像损坏或 RUNNER_DIR 指错）" >&2
  exit 2
fi

# TZ 由平台强制覆写；这里只在独立运行时兜一个默认，保证 started_at 的时区可读。
export TZ="${TZ:-Asia/Shanghai}"
export AG_OUTPUT_DIR="${OUT}"

exec "${PYTHON}" "${DRIVER}" "$@"
