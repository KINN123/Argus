#!/usr/bin/env python3
"""离线冒烟用的假 ais_bench。

只为验证「Runner 怎么调 ais_bench、怎么解析它的输出」，不模拟任何模型行为。
它做三件事：
  1. 解析命令行，把生效参数写进 `aisbench_args.<phase>.json`（供测试断言）；
  2. 在 CWD 打印一段**形如真 ais_bench perf 汇总表**的文本（供 parse_perf_table 解析）；
  3. 按环境变量控制失败模式（退出码非零 / 空输出），验证 Runner 的失败路径。

失败模式（环境变量）：
  STUB_AISBENCH_EXIT=1        直接非零退出（验证 Runner 不会把失败记成 succeeded）
  STUB_AISBENCH_EMPTY=1       不打印汇总表，只打印无关日志（验证「没指标 = 失败」）
  STUB_AISBENCH_SLEEP=秒      执行前睡眠（验证超时）
"""

import json
import os
import sys
import time

SUMMARY_TEMPLATE = """\
{sep}
                                           Performance Metrics
{sep}
Total Requests:                         512
Benchmark Duration:                   1234.56
Concurrency:                            64.00
Max Concurrency:                        64
Request Throughput:                     0.41
{sep}
|       | Average | Min | Max | P50 | P75 | P90 | P95 | P99 |
|---|---|---|---|---|---|---|---|---|
| E2EL | 2100.00 | 1800.00 | 3000.00 | 2050.00 | 2100.00 | 2300.00 | 2400.00 | 2500.00 |
| TTFT | 210.00 | 150.00 | 400.00 | 205.00 | 210.00 | 230.00 | 240.00 | 250.00 |
| TPOT | 12.50 | 10.00 | 18.00 | 12.00 | 12.50 | 13.00 | 13.50 | 14.00 |
| ITL  | 12.00 | 9.00 | 17.00 | 11.50 | 12.00 | 12.50 | 13.00 | 13.50 |
{sep}
Output Token Throughput:             1200.00 token/s
Input Token Throughput:              3600.00 token/s
Total Token Throughput:              4800.00 token/s
Prefill Token Throughput:            7200.00 token/s
{sep}
InputTokens:                          204800
OutputTokens:                         12800
{sep}
"""


def find(args, flag, default=None):
    for index, item in enumerate(args):
        if item == flag and index + 1 < len(args):
            return args[index + 1]
        if item.startswith(flag + "="):
            return item.split("=", 1)[1]
    return default


def main(argv):
    exit_code = int(os.environ.get("STUB_AISBENCH_EXIT", "0"))
    empty = os.environ.get("STUB_AISBENCH_EMPTY") == "1"
    sleep_for = float(os.environ.get("STUB_AISBENCH_SLEEP", "0"))

    print("[stub-ais_bench] argv: %s" % " ".join(argv))
    if sleep_for > 0:
        time.sleep(sleep_for)

    phase = os.environ.get("STUB_AISBENCH_PHASE", "phase")
    record = {
        "models": find(argv, "--models"),
        "datasets": find(argv, "--datasets"),
        "mode": find(argv, "--mode"),
        "summarizer": find(argv, "--summarizer"),
        "config_dir": find(argv, "--config-dir"),
        "work_dir": find(argv, "--work-dir"),
        "num_warmups": find(argv, "--num-warmups"),
        "num_prompts": find(argv, "--num-prompts"),
        "phase": phase,
    }
    # 参数记录落到 --work-dir（真 ais_bench 也往这里写产物），这样 smoke 能在
    # 输出目录里找到它；没有 --work-dir 才退回 CWD。
    target_dir = find(argv, "--work-dir") or os.getcwd()
    try:
        os.makedirs(target_dir, exist_ok=True)
    except OSError:
        target_dir = os.getcwd()
    try:
        with open(os.path.join(target_dir, "aisbench_args.%s.json" % phase),
                  "w", encoding="utf-8") as handle:
            json.dump(record, handle, ensure_ascii=False, indent=2)
    except OSError as exc:
        print("[stub-ais_bench] 写参数记录失败：%s" % exc)

    if exit_code != 0:
        print("[stub-ais_bench] 模拟失败，退出码 %d" % exit_code)
        return exit_code

    if empty:
        print("[stub-ais_bench] 模拟「跑完了但没输出指标」")
        return 0

    print(SUMMARY_TEMPLATE.format(sep="=" * 78))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
