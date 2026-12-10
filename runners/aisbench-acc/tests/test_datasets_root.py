"""infer_datasets_root 的推导必须对齐 ais_bench 的 get_data_path 语义。

ais_bench 在根后面拼 `ais_bench/datasets/<name>`，根里不能再含这两段。
这里把曾经踩过的坑固化成用例：/benchmark/ais_bench/datasets 必须推出 /benchmark
（不是 /benchmark/ais_bench —— 那样会得到
 /benchmark/ais_bench/ais_bench/datasets/gsm8k 并 FileExistsError）。

#298：chart 默认布局是配置在 /data/aisbench_configs/datasets、数据在
/data/ais_bench/datasets；配置目录的上一级是 /data/aisbench_configs，不能直接当根。
"""
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
import run_acc  # noqa: E402

CASES = [
    ("/benchmark/ais_bench/datasets", "/benchmark"),
    ("/benchmark/ais_bench/datasets/", "/benchmark"),
    ("/data/ais_bench/datasets", "/data"),
    ("/ais_bench/datasets", "/"),
    ("/data/aisbench_configs/datasets", "/data"),
    ("/data/aisbench_configs/datasets/", "/data"),
    ("/data/configs/datasets", "/data/configs"),
    ("/data/mydatasets", "/data"),
]

fails = []
for src, want in CASES:
    got = run_acc.infer_datasets_root(src)
    flag = "PASS" if got == want else "FAIL"
    print("  %s %-32s -> %-18s (期望 %s)" % (flag, src, got, want))
    if got != want:
        fails.append("%s -> %s，期望 %s" % (src, got, want))

# 默认值必须跟随 chart 的 /data 挂载（#298）。
if run_acc.DEFAULT_DATASETS_DIR != "/data/aisbench_configs/datasets":
    fails.append("DEFAULT_DATASETS_DIR = %r，期望 /data/aisbench_configs/datasets"
                 % run_acc.DEFAULT_DATASETS_DIR)

print()
if fails:
    for f in fails:
        print("  FAIL", f)
    sys.exit(1)
print("  PASS infer_datasets_root 全部用例通过")
