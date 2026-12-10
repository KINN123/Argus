"""infer_datasets_root / 默认目录必须跟随 chart 的共享挂载（#298）。

ais_bench 在根后面拼 `ais_bench/datasets/<name>`；chart 默认布局是配置在
`/data/aisbench_configs/datasets`、数据在 `/data/ais_bench/datasets`。
配置目录的上一级是 `/data/aisbench_configs`，不能直接当根。
"""
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
RUNNER_DIR = os.path.dirname(HERE)
sys.path.insert(0, RUNNER_DIR)
import run_perf  # noqa: E402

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
    got = run_perf.infer_datasets_root(src)
    flag = "PASS" if got == want else "FAIL"
    print("  %s %-32s -> %-18s (期望 %s)" % (flag, src, got, want))
    if got != want:
        fails.append("%s -> %s，期望 %s" % (src, got, want))

if run_perf.DEFAULTS["datasets_dir"] != "/data/aisbench_configs/datasets":
    fails.append("DEFAULTS['datasets_dir'] = %r，期望 /data/aisbench_configs/datasets"
                 % run_perf.DEFAULTS["datasets_dir"])

print()
if fails:
    for f in fails:
        print("  FAIL", f)
    sys.exit(1)
print("  PASS infer_datasets_root / 默认目录全部用例通过")
