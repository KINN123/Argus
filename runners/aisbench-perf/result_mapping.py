#!/usr/bin/env python3
"""aisbench-perf 结果归一化：工具产物 → 平台 `result.json`（附录 A schema 2.0）。

本文件只做**映射**，不做测量：数据全部来自 tool/prefix_bench.py 写出的
`prefix_bench_result.jsonl`（每行 = 轮次 × 阶段）。工具是上游 vendored 代码，
本地改动见 tool/VENDORED.md——尤其是「缺值写 null 而不是 0.0 / -1」那两条，
本文件依赖该契约：值为 None 的指标**整条不出**，原因进 notes（§5.9 / D-74：
宁可缺数不可编数）。

指标命名遵守 §5.9：`snake_case`，维度放 `labels`（不准出现 `ttft_c8` 这类名字）。
labels 三维：
  group  —— 轮次序号（多轮实验互相区分）
  point  —— `r<轮次>p<阶段>`，保证 (name,statistic,labels) 全局唯一
  phase  —— `warmup` | `full`
"""

import json
import os
from datetime import datetime, timezone

SCHEMA_VERSION = "2.0"

UNIT_MS = "ms"
UNIT_TOKENS_PER_SECOND = "tok/s"
UNIT_REQUESTS_PER_SECOND = "req/s"
UNIT_RATIO = "ratio"
UNIT_COUNT = "count"
UNIT_SECONDS = "s"

# 工具 JSONL 列名 → (平台指标名, 单位, statistic)。
# statistic 全部取 mean：工具每行已经是该阶段的一次汇总（avg 就是它自己的均值），
# 不再二次统计；p90 类单独给 statistic=p90。
_PERF_METRIC_MAP = [
    ("ttft_avg_ms", "ttft", UNIT_MS, "mean"),
    ("ttft_p90_ms", "ttft", UNIT_MS, "p90"),
    ("tpot_avg_ms", "tpot", UNIT_MS, "mean"),
    ("tpot_p90_ms", "tpot", UNIT_MS, "p90"),
    ("benchmark_duration_s", "benchmark_duration", UNIT_SECONDS, "mean"),
    ("total_requests", "request_count", UNIT_COUNT, "count"),
    ("measured_concurrency", "concurrency", UNIT_COUNT, "mean"),
    ("output_token_throughput", "output_throughput", UNIT_TOKENS_PER_SECOND, "mean"),
    ("input_token_throughput", "input_throughput", UNIT_TOKENS_PER_SECOND, "mean"),
    ("total_token_throughput", "total_throughput", UNIT_TOKENS_PER_SECOND, "mean"),
    ("single_output_throughput", "output_throughput", UNIT_TOKENS_PER_SECOND, "mean"),
    ("single_total_throughput", "total_throughput", UNIT_TOKENS_PER_SECOND, "mean"),
    ("prefill_token_throughput", "prefill_throughput", UNIT_TOKENS_PER_SECOND, "mean"),
    ("request_throughput_qps", "request_throughput", UNIT_REQUESTS_PER_SECOND, "mean"),
    ("total_input_tokens", "input_tokens", UNIT_COUNT, "sum"),
    ("total_output_tokens", "output_tokens", UNIT_COUNT, "sum"),
]

# 单卡口径的指标要额外打 labels.scope=per_device（对齐 aisbench-prefix 的约定）
_PER_DEVICE_COLUMNS = {"single_output_throughput", "single_total_throughput"}


def now_rfc3339() -> str:
    return datetime.now(timezone.utc).astimezone().isoformat(timespec="seconds")


def _as_number(value):
    """工具缺值是 None / ""；上游还会用 -1 当哨兵。

    统一成 float 或 None。**-1 也归为 None**：上游 result_writer 用 -1 表示「没解析到」，
    它是一个合法浮点数，若原样进结果就会被下游当成真实测量值参与均值/画图
    （延迟 -1ms 显然不是数据）。真正的负测量值在这些指标上不存在，所以这条是安全的。
    """
    if value is None:
        return None
    if isinstance(value, bool):
        return None
    if isinstance(value, (int, float)):
        number = float(value)
    else:
        text = str(value).strip()
        if not text or text.lower() in ("none", "null", "nan"):
            return None
        try:
            number = float(text)
        except ValueError:
            return None
    if number != number:  # NaN
        return None
    if number == -1.0:
        return None
    return number


def load_rows(jsonl_path: str) -> tuple:
    """读工具 JSONL。返回 (rows, notes)。坏行跳过但记进 notes，不静默丢。"""
    rows, notes = [], []
    if not os.path.exists(jsonl_path):
        return rows, [f"工具未产出结果文件：{os.path.basename(jsonl_path)}"]
    with open(jsonl_path, "r", encoding="utf-8") as handle:
        for lineno, line in enumerate(handle, 1):
            line = line.strip()
            if not line:
                continue
            try:
                row = json.loads(line)
            except json.JSONDecodeError as exc:
                notes.append(f"结果第 {lineno} 行不是合法 JSON（{exc}），已跳过")
                continue
            if not isinstance(row, dict):
                notes.append(f"结果第 {lineno} 行不是对象，已跳过")
                continue
            rows.append(row)
    if not rows and not notes:
        notes.append(f"结果文件为空：{os.path.basename(jsonl_path)}")
    return rows, notes


def _label_point(row: dict) -> tuple:
    """(group, point) —— 保证 labels 组合唯一（附录 A 硬约束）。"""
    round_no = row.get("round")
    round_no = str(round_no) if round_no not in (None, "") else "1"
    phase = str(row.get("phase") or "full")
    # test_name 是可选的轮次标签；同一轮内不参与 point（point 已含轮次）
    return round_no, f"r{round_no}p{phase}"


def build_metrics(rows: list) -> tuple:
    """JSONL 行 → 平台 metrics 列表 + notes。

    去重规则：`(name, statistic, labels)` 必须唯一。工具对同一轮同一阶段只写一行，
    所以正常不会撞；撞了说明输入被重复执行，保留第一条并记账。
    """
    metrics, notes = [], []
    seen = set()

    for row in rows:
        group, point = _label_point(row)
        phase = str(row.get("phase") or "full")
        # label 是**维度**，不是元数据：结果页每个不同的 label 键占一列
        # （web/components/app/MetricsTable.tsx 按 labels 分组、逐键成列）。
        # 早先这里把整行轮次配置都塞进 base_labels（10 个键），单轮 prefix 就渲染出
        # 13 列 / 约 940px 的表格、必须横向滚动，而其中 dp / repeat_rate / seed /
        # dataset 在同一轮内是常量，纯粹是重复的列；point/phase 已经把轮次与阶段编进
        # 去了。已投产的 aisbench-prefix 只用 concurrency/phase/point/group 4 个键。
        #
        # 保留的键及理由（design/ARCHITECTURE.md §8.3 第 898 行：性能测试的
        # input_len / output_len / concurrency 必须进 workload 或 labels，不得丢失）：
        #   - 结果页**不渲染 workload**（RunnerResultPanel 只画 MetricsTable + notes），
        #     所以这三项必须留在 labels 里，否则页面上彻底看不见；
        #   - group / point 是多轮多阶段的唯一区分维度，少了会撞键（§附录 A 唯一性）。
        base_labels = {
            "group": group,
            "point": point,
            "phase": phase,
            "input_len": str(row.get("input_len", "")),
            "output_len": str(row.get("output_len", "")),
            "concurrency": str(row.get("concurrency", "")),
        }
        # 轮次自带的 test_name 只在非空时进 labels，避免空串污染唯一性判断
        if str(row.get("test_name") or "").strip():
            base_labels["test_name"] = str(row["test_name"]).strip()

        # ---- 性能指标 ----
        # dp（数据并行度）决定「总量」与「单卡」是否真是两个数：
        # dp=1 时二者恒等，同时输出就是同一数字在页面出现两次（结果页按 labels 分行）。
        # 真正有信息量的是单卡吞吐（「这张卡能打多少」），所以单卡优先；
        # 只有 dp>1 时总量才是另一个数，才额外输出。
        try:
            dp_num = int(str(row.get("dp") or "1").strip() or "1")
        except ValueError:
            dp_num = 1
        # 只有当「单卡」那条确实有数时才压制「总量」；否则保留总量，
        # 避免某个版本只上报 output_token_throughput 时指标整条消失。
        have_per_device = any(_as_number(row.get(c)) is not None for c in _PER_DEVICE_COLUMNS)

        for column, name, unit, statistic in _PERF_METRIC_MAP:
            value = _as_number(row.get(column))
            if value is None:
                continue
            # 吞吐两个口径（总量 / 单卡）共用指标名，靠 labels.scope 区分（§5.9）
            if column in _PER_DEVICE_COLUMNS:
                scope = "per_device"
            elif column in ("output_token_throughput", "total_token_throughput"):
                if dp_num <= 1 and have_per_device:
                    # dp=1：总量≡单卡且单卡那条有数，跳过这条，避免重复数字
                    continue
                scope = "total"
            else:
                scope = None
            labels = dict(base_labels)
            if scope:
                labels["scope"] = scope
            key = (name, statistic, tuple(sorted(labels.items())))
            if key in seen:
                continue
            seen.add(key)
            metrics.append({
                "name": name,
                "value": value,
                "unit": unit,
                "statistic": statistic,
                "labels": labels,
            })

        # ---- 命中率（HBM / External）----
        hit_available = bool(row.get("hit_rate_available"))
        hit_reason = str(row.get("hit_rate_reason") or "")
        if hit_available:
            for column, name in (
                ("hbm_hit_rate_total", "prefix_cache_hit_rate"),
                ("ext_hit_rate_total", "external_prefix_cache_hit_rate"),
            ):
                value = _as_number(row.get(column))
                if value is None:
                    continue
                labels = dict(base_labels, cache="hbm" if name.startswith("prefix") else "external")
                key = (name, "mean", tuple(sorted(labels.items())))
                if key in seen:
                    continue
                seen.add(key)
                metrics.append({
                    "name": name,
                    "value": value,
                    "unit": UNIT_RATIO,
                    "statistic": "mean",
                    "sample_size": int(_as_number(row.get("hbm_queries_total")) or 0) or None,
                    "labels": labels,
                })
            # 每 DP 的命中率：维度放 labels.dp_id，名字不变。
            # 只在 dp>1 时展开。两个理由：
            #   - dp=1 只有一张卡，「每 DP」与上面的总量是同一次测量，再输出就是
            #     结果页上的重复行（实测 total/dp0/dp1 三个值完全相同）；
            #   - 上游 result_writer 在 dp=1 时也会写出 dp0/dp1 两项（per_dp 多算一格），
            #     所以「数有几个 dp 分项」判断不出要不要展开，只能看 dp 本身。
            dp_keys = ([k for k in row if k.startswith("hbm_hit_rate_dp")]
                       if dp_num > 1 else [])
            for key_name in dp_keys:
                value = _as_number(row.get(key_name))
                if value is None:
                    continue
                dp_id = key_name.rsplit("_", 1)[-1]
                labels = dict(base_labels, cache="hbm", dp_id=dp_id)
                dedup_key = ("prefix_cache_hit_rate", "mean", tuple(sorted(labels.items())))
                if dedup_key in seen:
                    continue
                seen.add(dedup_key)
                metrics.append({
                    "name": "prefix_cache_hit_rate",
                    "value": value,
                    "unit": UNIT_RATIO,
                    "statistic": "mean",
                    "labels": labels,
                })
        elif hit_reason:
            notes.append(f"{point} 命中率未采集（{hit_reason}）")

        # ---- ais_bench 执行状态 ----
        if row.get("aisbench_ok") is False:
            notes.append(f"{point} ais_bench 未成功：{row.get('aisbench_reason') or 'unknown'}")

    return metrics, notes


def _target_describe(context: dict) -> dict:
    """把 Target 渲染成 workload.target 对象（附录 A：workload 是 object）。

    context["target"] 可能是 Target 实例（正常路径），也可能是 dict/字符串（降级路径）。
    无论哪种，这里都保证返回**对象**——前端按字段取值，拿到字符串会直接报错。
    空情形返回四个字段都在的空对象，而不是 '' 或 None，schema 校验才稳。
    """
    target = context.get("target")
    if target is None:
        return {"endpoint": "", "mode": "", "host": "", "port": 0}
    describe = getattr(target, "describe", None)
    if callable(describe):
        try:
            built = describe()
            if isinstance(built, dict):
                return built
            if isinstance(built, str) and built:
                # 旧版 Target.describe() 返回字符串；把它当 endpoint，
                # 绝不能让 str(Target) 变成 "<__main__.Target object at 0x...>"
                return {"endpoint": built, "mode": "url", "host": "", "port": 0}
        except Exception:
            pass
    if isinstance(target, dict):
        return target
    # 兜底：只接受字符串形式的地址；其它对象一律返回空结构，
    # 免得把 repr（<Target object at 0x...>）写进 result.json。
    if isinstance(target, str):
        return {"endpoint": target, "mode": "url" if target else "", "host": "", "port": 0}
    return {"endpoint": "", "mode": "", "host": "", "port": 0}


def build_result(context: dict, cfg: dict, rows: list, notes: list,
                 status: str, error: dict) -> dict:
    metrics, metric_notes = build_metrics(rows)
    notes = list(notes) + metric_notes

    phases = sorted({str(r.get("phase") or "full") for r in rows})
    rounds = sorted({str(r.get("round") or "1") for r in rows},
                    key=lambda x: int(x) if x.isdigit() else 0)

    if not metrics and status == "succeeded":
        # 没有指标就不该报成功：这是「跑完了但什么都没测到」
        status = "failed"
        if not error:
            error = {
                "code": "RESULT_MISSING",
                "message": "工具执行完成但没有产出任何可解析的指标",
                "retryable": False,
            }

    return {
        "schema_version": SCHEMA_VERSION,
        "task_id": context["task_id"],
        "attempt_no": context["attempt_no"],
        "runner_seq": context["runner_seq"],
        "runner": {
            "name": context["runner_name"],
            "version": context["runner_version"],
            "image_ref": context["image_ref"],
        },
        "status": status,
        "started_at": context["started_at"],
        "finished_at": now_rfc3339(),
        "duration_ms": context["duration_ms"],
        "workload": {
            "model_name": cfg.get("model_name", ""),
            # 必须是**对象**，不是字符串（附录 A 把 workload 定为 object）。
            # 实测旧实现输出 `"target": ""`，前端拿不到 endpoint/mode/host/port。
            # perf 分支会在调用后整体覆写 workload，这里保证 prefix 分支也对。
            "target": _target_describe(context),
            "mode": cfg.get("mode", "perf"),
            "rounds": len(rounds) or 1,
            "phases": phases,
            "npu_num": cfg.get("npu_num"),
            "summarizer": cfg.get("summarizer"),
            # 每轮的负载参数在这里留全量（§8.3 第 898 行允许 workload 或 labels 二选一）。
            # labels 里只保留 input_len/output_len/concurrency（结果页要显示成列），
            # dp/repeat_rate/seed/data_num 这类不参与分组的参数放在这里，
            # 既有据可查，又不给结果表加无意义的列。
            # 注意 `rounds` 是**从 rows 推出来的轮次编号**，配置在 cfg["rounds"]；
            # 逐项 isinstance 防御：rounds 由用户输入，元素不保证是对象。
            "rounds_detail": [
                {key: item[key] for key in
                 ("input_len", "output_len", "data_num", "concurrency",
                  "request_rate", "prefix_num", "repeat_rate", "seed", "dp", "test_name")
                 if item.get(key) is not None}
                for item in (cfg.get("rounds") or []) if isinstance(item, dict)
            ],
        },
        "metrics": metrics,
        "error": error,
        "artifacts": context.get("artifacts", []),
        "notes": "；".join(n for n in notes if n),
        "metadata": {
            "tool": "aisbench_auto_tools_prefix",
            "tool_version": context.get("tool_version", "unknown"),
            "runner": context["runner_name"],
        },
    }


def write_result(output_dir: str, result: dict) -> str:
    """原子写：temp + rename，平台不会读到半份 JSON。"""
    path = os.path.join(output_dir, "result.json")
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as handle:
        json.dump(result, handle, ensure_ascii=False, indent=2)
        handle.write("\n")
    os.replace(tmp, path)
    return path
