#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""aisbench-prefix 的**人看报告**：sidecar 事件 → 自包含 result.html（非上游代码）。

定位（与另外两个观察面的分工）：

* `result.html`（本模块产出）——**多组实验的横向对比报告**：每组一张阶梯总表 +
  跨组趋势图（同一指标、每组一条折线，输入长度 2k/8k/16k/128k 一眼看出随长度劣化）
  + 命中率 + 负载口径；内联 SVG 零外部依赖，离线/受限网络都能开；
* `aisbench_result.csv` —— 上游列序的数据面（group 列区分实验组，复制/二次处理用）；
* `result.json` —— 平台契约（附录 A 长表），UI/报告管线吃它。

多组语义（2026-11-30）：JSONL 每行 = 一个实验组（组 = 行序号），每组独立跑完整并发
阶梯。报告按组出阶梯表，跨组出对比图；组标签自动取各组之间**有差异的口径**
（如「输入长度=2048/8192/16384」），全部相同则退化为组序号。
自包含约束：不引任何 CDN/JS/字体；工具哨兵（99999/9999）当缺失渲染成「—」，不编数。
"""
from __future__ import annotations

import html
import os

from summarize import SENTINELS, UPSTREAM_CSV_COLUMNS, hit_percent  # noqa: E402

LADDER_COLUMNS = [
    "conc", "target_cc", "measured_cc", "requests",
    "ttft_avg", "ttft_p90", "tpot_avg", "tpot_p90", "e2el_avg", "e2el_p90",
    "output_throughput", "output_throughput_per_device", "total_token_throughput",
    "input_token_throughput", "prefill_token_throughput", "qps",
    "hit_rate_hbm", "hit_rate_external",
]

_COLUMN_LABELS = {
    "conc": "并发", "target_cc": "目标并发", "measured_cc": "实测并发",
    "requests": "请求数", "ttft_avg": "TTFT avg (ms)", "ttft_p90": "TTFT P90 (ms)",
    "tpot_avg": "TPOT avg (ms)", "tpot_p90": "TPOT P90 (ms)",
    "e2el_avg": "E2EL avg (ms)", "e2el_p90": "E2EL P90 (ms)",
    "output_throughput": "输出吞吐 (tok/s)", "output_throughput_per_device": "单卡输出吞吐 (tok/s)",
    "total_token_throughput": "总吞吐 (tok/s)", "input_token_throughput": "输入吞吐 (tok/s)",
    "prefill_token_throughput": "Prefill 吞吐 (tok/s)", "qps": "QPS (req/s)",
    "hit_rate_hbm": "命中率 HBM (%)", "hit_rate_external": "命中率 External (%)",
}

# 跨组对比图：每个指标一张图，每组一条折线（full 阶段）
_CHART_KEYS = [
    ("ttft_avg", "TTFT avg (ms)"),
    ("tpot_avg", "TPOT avg (ms)"),
    ("output_throughput", "输出吞吐 (tok/s)"),
    ("hit_rate_hbm", "命中率 HBM (%)"),
]
_GROUP_COLORS = ["#2563eb", "#dc2626", "#059669", "#d97706",
                 "#7c3aed", "#db2777", "#0891b2", "#65a30d"]

_WORKLOAD_LABELS = [
    ("target", "被测服务"), ("model_name", "模型名"), ("model_path", "权重路径"),
    ("input_len", "输入长度"), ("output_len", "输出长度"), ("data_num", "数据条数"),
    ("request_rate", "请求速率"), ("dataset_type", "数据集形态"), ("repeat_rate", "前缀重复率"),
    ("prefix_num", "前缀种类"), ("dp", "dp 域"), ("prefix_test", "前缀预热"),
    ("seed", "随机种子"), ("dataset", "现成数据集"),
    ("summarizer", "汇总器"), ("test_type", "测试形态"), ("npu_num", "卡数"),
]

# 组标签候选键：各组之间**有差异**的口径才会出现在组名里。
# 不放 seed——seed_per_point=true 时 config 事件里的 seed 是按全局序号派生的
# （组 2 起始 seed = 输入 seed + 前面所有点数），把它当差异会误导（用户输入都是同一个 seed）。
_GROUP_DIMS = [
    ("input_len", "输入长度"), ("output_len", "输出长度"), ("data_num", "数据条数"),
    ("repeat_rate", "重复率"), ("prefix_num", "前缀数"), ("dp", "dp"),
    ("dataset_type", "形态"), ("dataset", "数据集"),
]


def _fmt(value):
    """表格/图例里的数值格式：缺 → —；小数保留 2 位并去尾零。"""
    if value is None:
        return "—"
    if isinstance(value, str):
        return html.escape(value) if value not in SENTINELS else "—"
    if value in SENTINELS:
        return "—"
    text = f"{value:,.2f}" if isinstance(value, float) else str(value)
    return text.rstrip("0").rstrip(".") if "." in text else text


def _cell(value):
    if value is None or (isinstance(value, str) and value in SENTINELS):
        return '<td class="missing">—</td>'
    if value in SENTINELS:
        return '<td class="missing">—</td>'
    return f"<td>{_fmt(value)}</td>"


def _group_label(group, config, configs):
    """组名：取各组之间**有差异**的口径（最多 3 个），全同则退化为组序号。

    用户跑 2k/8k/16k/128k 四组时，组名直接就是「输入长度=2048/8192/…」——
    对比图和表格的标题一眼可读，不用回查 JSONL。"""
    if len(configs) <= 1:
        return f"组 {group}"
    dims = []
    for key, label in _GROUP_DIMS:
        values = {str(configs[g].get(key)) for g in configs if g in configs}
        if len(values) > 1:
            dims.append(f"{label}={_fmt(config.get(key))}")
    if not dims:
        return f"组 {group}"
    return "组 %s（%s）" % (group, "、".join(dims[:3]))


def _rows_by_group(events, hits):
    """→ [(group, group_label, {phase: [rows]}), ...] 按 group 升序。

    row 是 LADDER_COLUMNS 的取值 dict（含命中率与 conc）。"""
    groups: dict = {}
    configs: dict = {}
    for group, conc, ev_rows in events:
        if group not in configs:
            configs[group] = next((r for r in ev_rows if r.get("kind") == "config"), {})
        for ev in ev_rows:
            if ev.get("kind") != "metrics":
                continue
            phase = ev.get("phase") or "full"
            values = ev.get("values") or {}
            hit = hits.get((group, conc, phase))
            hbm = ext = None
            if hit is not None:
                hbm, _ = hit_percent(hit, "hbm")
                ext, _ = hit_percent(hit, "external")
            target = values.get("max_cc")
            row = {
                "group": group, "conc": conc,
                "target_cc": None if target in SENTINELS else target,
                "measured_cc": values.get("cc"),
                "requests": values.get("total_req"),
                "ttft_avg": values.get("TTFT avg"), "ttft_p90": values.get("TTFT P90"),
                "tpot_avg": values.get("TPOT avg"), "tpot_p90": values.get("TPOT SLO_P90"),
                "e2el_avg": values.get("E2EL avg"), "e2el_p90": values.get("E2EL P90"),
                "output_throughput": values.get("output_throughput"),
                "output_throughput_per_device": values.get("single_output_throughput"),
                "total_token_throughput": values.get("E2E_throughput"),
                "input_token_throughput": values.get("input_token_throughput"),
                "prefill_token_throughput": values.get("prefill_token_throughput"),
                "qps": values.get("qps"),
                "hit_rate_hbm": None if hbm is None else round(hbm, 2),
                "hit_rate_external": None if ext is None else round(ext, 2),
            }
            row = {k: (None if v in SENTINELS else v) for k, v in row.items()}
            groups.setdefault(group, {}).setdefault(phase, []).append(row)
    result = []
    for group in sorted(groups):
        for phase in groups[group]:
            rows = groups[group][phase]
            rows.sort(key=lambda r: (r["conc"] if isinstance(r["conc"], (int, float)) else 0))
        result.append((group, _group_label(group, configs.get(group, {}), configs),
                       groups[group]))
    return result


def _svg_chart(title, unit, key, groups_rows):
    """单指标折线图：**每组一条折线**（多组对比的核心视图）。

    x = 组内点序（1..P），刻度取第一组的并发序列（各组阶梯不同时按序号对齐，
    悬停里带各点自己的并发值）；y 自适应。单组时退化为原单线图。

    退化规则（#159）：`max_points` 是**单组**最大点数，分母 `max_points - 1` 在每组各
    只有 1 个并发点时为 0（跨组展平后的点数 ≥ 2 挡不住这种情况）——此时不画折线，
    每组以居中散点呈现，图表失败绝不冒泡（summary 层另有兜底）。"""
    full_by_group = [(label, phases.get("full", [])) for _g, label, phases in groups_rows]
    flat = [(label, r) for label, rows in full_by_group for r in rows
            if isinstance(r.get(key), (int, float))]
    if len(flat) < 2:
        return ""
    # 先定 max_points（必须在 xy() 之前：闭包按调用时取值，定义在后是靠运气）
    max_points = max(len(rows) for _label, rows in full_by_group if rows) or 1
    width, height, margin = 720, 240, 56
    plot_w, plot_h = width - margin * 2, height - margin * 2
    values = [r[key] for _label, r in flat]
    ymax, ymin = max(values), min(values)
    span = (ymax - ymin) or (ymax or 1.0)
    ymax_p = ymax + span * 0.08
    ymin_p = max(0.0, ymin - span * 0.08) if ymin >= 0 else ymin - span * 0.08
    yspan = (ymax_p - ymin_p) or 1.0

    def x_at(idx):
        # 每组各只有 1 点（max_points == 1）：全部落在绘图区中线上（用户裁决：x = margin + plot_w/2）
        if max_points <= 1:
            return margin + plot_w / 2
        return margin + (plot_w * idx / (max_points - 1))

    def xy(idx, value):
        x = x_at(idx)
        y = margin + plot_h * (1 - (value - ymin_p) / yspan)
        return f"{x:.1f},{y:.1f}"

    parts = [f'<div class="chart"><h3>{html.escape(title)}'
             f'<span class="unit">（{html.escape(unit)}，full 阶段）</span></h3>']
    parts.append(f'<svg viewBox="0 0 {width} {height}" role="img" aria-label="{html.escape(title)}">')
    for i in range(5):
        gy = margin + plot_h * i / 4
        val = ymax_p - yspan * i / 4
        parts.append(f'<line x1="{margin}" y1="{gy:.1f}" x2="{width - margin}" y2="{gy:.1f}" class="grid"/>')
        parts.append(f'<text x="{margin - 8}" y="{gy + 4:.1f}" class="tick" text-anchor="end">{_fmt(round(val, 2))}</text>')
    # x 刻度：取第一组（或点最多的组）的并发序列；单点退化时不画刻度（全部同 x）
    tick_rows = max(full_by_group, key=lambda p: len(p[1]))[1] if full_by_group else []
    if max_points > 1:
        for idx, r in enumerate(tick_rows):
            cx = x_at(idx)
            parts.append(f'<text x="{cx:.1f}" y="{height - margin + 18}" class="tick" text-anchor="middle">'
                         f'c={html.escape(str(r["target_cc"]))}</text>')
    for gi, (label, rows) in enumerate(full_by_group):
        color = _GROUP_COLORS[gi % len(_GROUP_COLORS)]
        pts = [xy(i, r[key]) for i, r in enumerate(rows) if isinstance(r.get(key), (int, float))]
        if not pts:
            continue
        # 单点组画不出折线（只有 1 个顶点）：只放散点
        if len(pts) >= 2:
            parts.append(f'<polyline points="{" ".join(pts)}" class="line" style="stroke:{color}"/>')
        for i, r in enumerate(rows):
            if isinstance(r.get(key), (int, float)):
                px, py = xy(i, r[key]).split(",")
                parts.append(f'<circle cx="{px}" cy="{py}" r="3.5" style="fill:{color}">'
                             f'<title>{html.escape(label)}：{_fmt(r[key])} {html.escape(unit)}'
                             f'（c={html.escape(str(r["target_cc"]))}）</title></circle>')
    if len(full_by_group) > 1:
        legend = " · ".join(
            f'<tspan style="fill:{_GROUP_COLORS[gi % len(_GROUP_COLORS)]}">■</tspan> {html.escape(label)}'
            for gi, (label, _rows) in enumerate(full_by_group))
    else:
        legend = ""
    if legend:
        parts.append(f'<text x="{margin}" y="18" class="legend">{legend}</text>')
    if max_points <= 1:
        parts.append(f'<text x="{width - margin}" y="{height - margin + 18}" class="tick" text-anchor="end">'
                     f'每组仅 1 个并发点：按散点呈现，趋势需每组 ≥ 2 点</text>')
    parts.append("</svg></div>")
    return "".join(parts)


def _table(rows, note):
    head = "".join(f'<th>{_COLUMN_LABELS[c]}</th>' for c in LADDER_COLUMNS)
    body = []
    for r in rows:
        cells = []
        for col in LADDER_COLUMNS:
            cells.append(_cell(r.get(col)))
        body.append("<tr>" + "".join(cells) + "</tr>")
    return (f'<p class="table-note">{html.escape(note)}</p>'
            f'<div class="tablewrap"><table><thead><tr>{head}</tr></thead>'
            f'<tbody>{"".join(body)}</tbody></table></div>')


def write_result_html(out, events, hits, config, meta):
    """→ 写出的 result.html 路径；一条 metrics 事件都没有时返回 None（不产空报告）。"""
    # 测试钩子（tests/test_summarize.py）：模拟图表层任意异常，验证 summary 层兜底。
    if os.environ.get("AGP_TEST_FAIL_HTML"):
        raise ZeroDivisionError("division by zero (simulated by AGP_TEST_FAIL_HTML)")
    has_metrics = any(ev.get("kind") == "metrics" for _g, _c, rows in events for ev in rows)
    if not has_metrics:
        return None
    groups_rows = _rows_by_group(events, hits)

    status = html.escape(str(meta.get("status") or "unknown"))
    status_cls = "ok" if status == "succeeded" else "bad"
    config = meta.get("config") or {}
    workload_rows = "".join(
        f"<tr><th>{html.escape(label)}</th><td>{_fmt(config.get(key))}</td></tr>"
        for key, label in _WORKLOAD_LABELS)

    parts = ["""<!doctype html><html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>aisbench-prefix · 前缀缓存性能报告</title>
<style>
:root{--ink:#111827;--muted:#6b7280;--line:#e5e7eb;--bg:#f8fafc;--accent:#2563eb}
*{box-sizing:border-box}
body{font:14px/1.55 system-ui,"Segoe UI","Microsoft YaHei",sans-serif;color:var(--ink);margin:0;background:var(--bg)}
main{max-width:1080px;margin:0 auto;padding:24px}
h1{font-size:20px;margin:0 0 4px}
h2{font-size:16px;margin:26px 0 8px;padding-bottom:6px;border-bottom:1px solid var(--line)}
h3{font-size:14px;margin:14px 0 4px}
.badge{display:inline-block;padding:2px 10px;border-radius:999px;font-weight:600;font-size:12px}
.badge.ok{background:#dcfce7;color:#166534}.badge.bad{background:#fee2e2;color:#991b1b}
.muted{color:var(--muted)}
table{border-collapse:collapse;width:100%;background:#fff;font-size:13px}
th,td{border:1px solid var(--line);padding:6px 10px;text-align:right;white-space:nowrap}
th{background:#f1f5f9;text-align:center;font-weight:600}
tbody tr:hover{background:#eff6ff}
td.missing{color:#cbd5e1;text-align:center}
.workload td{text-align:left}
.tablewrap{overflow-x:auto;border:1px solid var(--line);background:#fff}
.table-note{color:var(--muted);font-size:12px;margin:8px 0 6px}
.chart{background:#fff;border:1px solid var(--line);padding:12px;margin:12px 0}
.chart svg{width:100%;height:auto}
.grid{stroke:#f1f5f9;stroke-width:1}
.line{fill:none;stroke-width:2;stroke-linejoin:round}
.tick{font-size:11px;fill:var(--muted)}
.legend{font-size:12px}
.unit{color:var(--muted);font-weight:400;font-size:12px}
ul.notes{margin:6px 0;padding-left:20px}
ul.notes li{margin:3px 0}
code{background:#f1f5f9;padding:1px 6px;border-radius:4px}
footer{margin-top:30px;color:var(--muted);font-size:12px;border-top:1px solid var(--line);padding-top:10px}
</style></head><body><main>"""]
    parts.append(f"<h1>aisbench-prefix · 前缀缓存性能报告</h1>"
                 f'<p><span class="badge {status_cls}">{status}</span> '
                 f'<span class="muted">task={html.escape(str(meta.get("task_id") or "local"))} · '
                 f'runner v{html.escape(str(meta.get("runner_version") or "?"))} · '
                 f'tool {html.escape(str(meta.get("tool_version") or "?"))} · '
                 f'ais_bench {html.escape(str(meta.get("aisbench_version") or "?"))} · '
                 f'耗时 {_fmt(meta.get("duration_ms"))} ms · '
                 f'{len(groups_rows)} 组实验</span></p>')

    parts.append('<h2>负载口径（各组共有部分）</h2><div class="tablewrap"><table class="workload">'
                 f"<tbody>{workload_rows}</tbody></table></div>")
    if len(groups_rows) > 1:
        parts.append('<p class="table-note">组间差异见各阶梯表标题（自动取有差异的口径）；'
                     '每组的完整口径在 <code>result.json</code> 与 '
                     '<a href="aisbench_result.csv">aisbench_result.csv</a> 的行里。</p>')

    parts.append('<h2>各实验组阶梯（全量数据集 · full）</h2>')
    any_full = False
    for _group, label, phases in groups_rows:
        full_rows = phases.get("full", [])
        if not full_rows:
            continue
        any_full = True
        parts.append(f"<h3>{html.escape(label)}</h3>")
        parts.append(_table(full_rows, "一行 = 一个并发点的全量数据集测量；— = 工具没解析到（哨兵值），不是 0。"))
    if not any_full:
        parts.append('<p class="table-note">没有 full 阶段数据（压测未执行或失败）。</p>')

    prefix_any = [(label, phases.get("prefix", [])) for _g, label, phases in groups_rows
                  if phases.get("prefix")]
    if prefix_any:
        parts.append('<h2>前缀预热（prefix 阶段，仅作证据）</h2>')
        for label, rows in prefix_any:
            parts.append(f"<h3>{html.escape(label)}</h3>")
            parts.append(_table(rows, "预热阶段的统计：并发 = dp（dp=1 时 = prefix_num）；TPOT 对纯 prefill 无意义，缺失属预期。"))

    parts.append("<h2>跨组趋势对比</h2>")
    chart_any = False
    for key, title in _CHART_KEYS:
        chart = _svg_chart(title, title.split("(")[-1].rstrip(")"), key, groups_rows)
        if chart:
            chart_any = True
            parts.append(chart)
    if not chart_any:
        parts.append('<p class="table-note">full 数据点不足 2 个，画不出趋势图（每组阶梯至少给两个并发值）。</p>')
    if any_full:
        parts.append('<p class="table-note">同一份明细的数据面：<a href="aisbench_result.csv">aisbench_result.csv</a>'
                     '（上游列序，group 列区分实验组）；平台消费面：<code>result.json</code>。</p>')

    notes = meta.get("notes") or []
    missing = meta.get("missing") or []
    if notes or missing:
        parts.append("<h2>说明与缺失项</h2><ul class=notes>")
        for item in notes:
            parts.append(f"<li>{html.escape(str(item))}</li>")
        for item in missing:
            parts.append(f'<li class="muted">未写入的指标：{html.escape(str(item))}</li>')
        parts.append("</ul>")

    parts.append('<footer>数据来源：工具 sidecar 事件（prefix_out/points/g<组>-c<并发>/events.jsonl），'
                 '由 summarize.py 汇出；本报告为自包含 HTML（无外部依赖），可直接归档或分享。</footer>')
    parts.append("</main></body></html>")

    path = os.path.join(out, "result.html")
    with open(path, "w", encoding="utf-8") as handle:
        handle.write("".join(parts))
    return path
