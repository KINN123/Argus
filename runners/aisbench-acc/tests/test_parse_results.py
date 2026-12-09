"""解析器的真实形状回归。

两个曾经让线上出现「ais_bench 明明算出 accuracy 0.00，Runner 却说没解析到分数」的坑：

1. 汇总 CSV 写在 `<work_dir>/summary/`，而 glob 只扫 `results/` → 永远扫不到 CSV。
2. `results/<abbr>/<dataset>.json` 是**平铺**的 `{"accuracy": 0.0}`，
   解析器按 `{dataset: {metric: value}}` 去解，`0.0` 不是 dict → 被 continue 掉。

还要守住：**0.0 是合法分数**，任何 `if value:` 式的真值判断都会把它当"没数"。
"""
import json
import os
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
import run_acc  # noqa: E402

fails = []


def check(label, got, want):
    if got == want:
        print("  PASS %s" % label)
    else:
        print("  FAIL %s\n       得到 %r\n       期望 %r" % (label, got, want))
        fails.append(label)


tmp = tempfile.mkdtemp(prefix="acc_parse_")
ds = os.path.join(tmp, "ds1_gsm8k")
# 真实布局：ais_bench 在 --work-dir 下再建一层时间戳目录
ts = os.path.join(ds, "20261207_165515")
os.makedirs(os.path.join(ts, "summary"))
os.makedirs(os.path.join(ts, "results", "argus_acc"))

# 真实形状：summary CSV（模型名作值列）
csv_path = os.path.join(ts, "summary", "summary_20261207_165515.csv")
with open(csv_path, "w", encoding="utf-8", newline="") as h:
    h.write("dataset,version,metric,mode,argus_acc\n")
    h.write("gsm8k,d486ce,accuracy,gen,0.00\n")

# 真实形状：results JSON（平铺）
json_path = os.path.join(ts, "results", "argus_acc", "gsm8k.json")
with open(json_path, "w", encoding="utf-8") as h:
    json.dump({"accuracy": 0.0}, h)

print("=== 1. summary CSV ===")
rows = run_acc.parse_summary_csv(csv_path)
check("解析出 1 行", len(rows), 1)
if rows:
    check("dataset", rows[0]["dataset"], "gsm8k")
    check("metric", rows[0]["metric"], "accuracy")
    check("value 是 0.0（不是 None）", rows[0]["value"], 0.0)

print("\n=== 2. 平铺 results JSON ===")
rows2 = run_acc.parse_results_json(json_path)
check("解析出 1 行", len(rows2), 1)
if rows2:
    check("dataset 取文件名", rows2[0]["dataset"], "gsm8k")
    check("metric", rows2[0]["metric"], "accuracy")
    check("value 是 0.0", rows2[0]["value"], 0.0)

print("\n=== 3. 嵌套 results JSON（兼容旧形状）===")
nested = os.path.join(tmp, "nested.json")
with open(nested, "w", encoding="utf-8") as h:
    json.dump({"gsm8k": {"accuracy": 95.2}}, h)
rows3 = run_acc.parse_results_json(nested)
check("解析出 1 行", len(rows3), 1)
if rows3:
    check("dataset", rows3[0]["dataset"], "gsm8k")
    check("value", rows3[0]["value"], 95.2)

print("\n=== 4. 包一层 {score: x} ===")
wrapped = os.path.join(tmp, "wrapped.json")
with open(wrapped, "w", encoding="utf-8") as h:
    json.dump({"accuracy": {"score": 0.0, "num": 4}}, h)
rows4 = run_acc.parse_results_json(wrapped)
check("解析出 1 行", len(rows4), 1)
if rows4:
    check("value 取 score", rows4[0]["value"], 0.0)

print("\n=== 5. collect_scores 能扫到 summary/ ===")
rows5, sources = run_acc.collect_scores(ds)
check("rows 非空", bool(rows5), True)
check("有 0.0 的 accuracy", any(r["value"] == 0.0 and r["metric"] == "accuracy"
                                 for r in rows5), True)
print("       sources: %r" % (sources,))

print("\n=== 6. sample_size 能从 predictions 数出来 ===")
pred_dir = os.path.join(ts, "predictions", "argus_acc")
os.makedirs(pred_dir, exist_ok=True)
with open(os.path.join(pred_dir, "gsm8k.jsonl"), "w", encoding="utf-8") as h:
    for i in range(7):
        h.write(json.dumps({"gold": str(i), "prediction": "x"}) + "\n")
check("数出 7 条", run_acc._guess_sample_size(ds), 7)
# 空目录不能崩，且返回 0（表示未知）
empty = os.path.join(tmp, "empty")
os.makedirs(empty, exist_ok=True)
check("没有 predictions 时返回 0", run_acc._guess_sample_size(empty), 0)

print()
if fails:
    for f in fails:
        print("  FAIL", f)
    sys.exit(1)
print("  PASS 解析器回归全部通过（含 0.0 不再被吞）")
