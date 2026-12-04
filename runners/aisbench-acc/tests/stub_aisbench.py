#!/usr/bin/env python3
"""离线冒烟用的假 ais_bench（精度模式）。

只为验证「Runner 怎么调 ais_bench、怎么解析它的产物」，不模拟任何模型行为。
真 ais_bench 会把汇总写成 `<output_dir>/<dataset>/results/*.csv`；这里照那个结构造
一份最小产物，让 run_acc.py 的 collect_scores 走完整条解析链路。

失败模式（环境变量）：
  STUB_AISBENCH_EXIT=1    直接非零退出
  STUB_AISBENCH_EMPTY=1   退出 0 但不写任何产物（验证「没分数 = 失败」）
  STUB_AISBENCH_SLEEP=秒  执行前睡眠（验证超时）
"""

import csv
import json
import os
import sys
import time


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

    print("[stub-ais_bench acc] argv: %s" % " ".join(argv))
    if sleep_for > 0:
        time.sleep(sleep_for)
    if exit_code != 0:
        print("[stub-ais_bench acc] 模拟失败，退出码 %d" % exit_code)
        return exit_code
    if empty:
        print("[stub-ais_bench acc] 模拟「跑完了但没写产物」")
        return 0

    dataset = find(argv, "--datasets", "stub_dataset")
    model = find(argv, "--models", "stub_model")
    output_dir = find(argv, "--work-dir") or os.getcwd()
    mode = find(argv, "--mode", "all")

    # 照真 ais_bench 的布局：<work_dir>/results/<dataset>.csv
    # （Runner 的 collect_scores 在 --work-dir 下找 results/**/*.csv）
    ds_dir = os.path.join(output_dir, "results")
    os.makedirs(ds_dir, exist_ok=True)

    rows = [
        # dataset, version, metric, mode, model, score
        (dataset, "stub", "accuracy", mode, model, "0.8750"),
        (dataset, "stub", "score", mode, model, "0.8750"),
    ]
    csv_path = os.path.join(ds_dir, "%s.csv" % dataset)
    with open(csv_path, "w", encoding="utf-8", newline="") as handle:
        writer = csv.writer(handle)
        writer.writerow(["dataset", "version", "metric", "mode", "type", "model", "score"])
        for row in rows:
            writer.writerow(list(row[:5]) + [row[5]])

    # 同时写一份 results JSON（验证 JSON 兜底路径）
    json_dir = os.path.join(output_dir, "results")
    with open(os.path.join(json_dir, "%s.json" % dataset), "w", encoding="utf-8") as handle:
        json.dump({dataset: {"accuracy": 0.8750, "num": 1319}}, handle, ensure_ascii=False, indent=2)

    print("[stub-ais_bench acc] wrote %s" % csv_path)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
