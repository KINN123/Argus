#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""aisbench-sla 的**人看报告**：sla_summary.json → 自包含 result.html + result.csv。

产物三面（D-74 三选一，本 Runner 三个都出）::

* ``result.html``（本模块）—— 阅读顺序 = 「结论 → 阶梯 → 趋势 → 口径」：
  结论速览（实测/配置口径的最大可行并发、SLA 内最高吞吐、峰值吞吐、探测点统计）
  → SLA 判定口径 + 负载口径（**同一个网格**，不用两张表来回对照）
  → 探测阶梯（每点一行，被 SLA 约束的列在表头直接写阈值，越线单元格标红）
  → 趋势图（x = 并发，SLA 阈值画虚线，FAIL 点用红圈）→ 降级与警告。
* ``result.csv`` —— 与阶梯表同列同序的 CSV（平台 CSV 页直接渲染；全列原始值仍在
  ``sla_out/sla_points.csv``）。
* ``result.json`` —— 平台契约（附录 A 长表）。

为什么这么改（2026-12 反馈「现在的 result.html 根本看不清结果」）::

* 旧版把 SLA 阈值放在一张独立表里，阶梯表只有裸数值：要判断「这一点为什么不达标」
  得在两处之间来回查。现在阈值直接印在表头（``TTFT avg ≤ 1200``），越线单元格标红，
  原因一栏就是 ``verdict`` 旁的 FAIL 徽标 + 末尾 ``reason``。
* 旧版趋势图的 x 是「探测顺序」（预检 → 指数 → 二分），二分点会往回跳，折线呈锯齿；
  现在 x = **并发**（升序），折线才表示「并发增加时延迟/吞吐怎么走」。
* 旧版没有负载口径：看不出这轮压的是多长上下文。现在结论区旁边就是 input/output/data_num。

自包含约束同 aisbench-prefix 的 report.py：不引任何 CDN/JS/字体；工具的 -1/None 哨兵
（= 没解析到）渲染成「—」，不编数。数据源是 tool 的 sla_summary.json（run.sh 已校验过
其存在与结构），本脚本**只读不改**它。
"""
from __future__ import annotations

import csv
import html
import json
import os

# 工具的哨兵：-1 / None = 该统计量没解析到（parse.py 的 METRIC_DEFAULTS）
_MISSING = {-1, -1.0, None, ""}

_METRIC_LABELS = {"ttft": "TTFT", "tpot": "TPOT", "e2el": "E2EL",
                  "output_token_throughput": "输出吞吐"}

# 阶梯表的基础列（顺序即展示顺序）：判定只需要这些；被 SLA 约束的其它统计量
# （如 ttft_p99_ms）会自动插到同一指标组里，见 _columns()。
_BASE_COLUMNS = [
    ("concurrency", "并发"), ("verdict", "判定"), ("measured_concurrency", "实测并发"),
    ("ttft_avg_ms", "TTFT avg"), ("ttft_p90_ms", "TTFT P90"),
    ("tpot_avg_ms", "TPOT avg"), ("tpot_p90_ms", "TPOT P90"),
    ("e2el_avg_ms", "E2EL avg"),
    ("output_token_throughput", "输出吞吐"), ("request_throughput_qps", "QPS"),
    ("hbm_hit_rate", "命中率 HBM"), ("ext_hit_rate", "命中率 Ext"), ("elapsed_s", "耗时"),
]

_KIND_LABELS = {"preflight": "预检", "probe": "阶梯", "bisect": "二分", "warmup": "预热"}

# 趋势图：(标题, 单位, [(行键, 图例, 颜色)])。命中率图单独拼（外部命中率没采集时
# 只画 HBM，见 _hit_rate_chart()）。
_CHARTS = [
    ("TTFT 延迟", "ms", [("ttft_avg_ms", "avg", "#2563eb"), ("ttft_p90_ms", "P90", "#dc2626")]),
    ("TPOT 延迟", "ms", [("tpot_avg_ms", "avg", "#2563eb"), ("tpot_p90_ms", "P90", "#dc2626")]),
    ("E2EL 延迟", "ms", [("e2el_avg_ms", "avg", "#2563eb"), ("e2el_p90_ms", "P90", "#dc2626")]),
    ("输出吞吐", "tok/s", [("output_token_throughput", "输出吞吐", "#059669")]),
]


def _num(value):
    """→ float 或 None：工具的 -1/None 哨兵一律当「没测到」。"""
    if value is None or isinstance(value, bool):
        return None
    if isinstance(value, str):
        if value.strip() == "":
            return None
        try:
            value = float(value)
        except ValueError:
            return None
    if value in _MISSING:
        return None
    return float(value)


def _fmt(value):
    if value is None:
        return "—"
    if isinstance(value, str):
        return html.escape(value)
    text = f"{value:,.2f}" if isinstance(value, float) else str(value)
    return text.rstrip("0").rstrip(".") if "." in text else text


def _unit_of(key):
    if key in ("hbm_hit_rate", "ext_hit_rate"):
        return "%"
    if key.endswith("_ms"):
        return "ms"
    if key.startswith("output_token_throughput"):
        return "tok/s"
    if key.startswith("request_throughput_qps"):
        return "req/s"
    if key.startswith("elapsed_s") or key.endswith("_s"):
        return "s"
    return ""


def _display_value(row, key):
    """行值 → 报告里的数（命中率比例换算成百分数；哨兵 → None）。"""
    value = _num(row.get(key))
    if value is None:
        return None
    if key in ("hbm_hit_rate", "ext_hit_rate"):
        return round(value * 100.0, 2)
    return value


def _probe_rows(summary):
    return [p for p in (summary.get("points") or [])
            if isinstance(p, dict) and str(p.get("kind")) != "warmup"]


def _sla_thresholds(summary, rows):
    """→ {行键: (阈值, 是否下限语义)}：只保留行里真出现过的键。"""
    sla = summary.get("sla") or {}
    present = {key for row in rows for key in row}
    picked = {}
    for key, limit in sla.items():
        value = _num(limit)
        if value is None:
            continue
        if key not in present:
            # 行里没有这个统计量（老版本工具 / 空表）：也照样展示口径，但不上色
            picked.setdefault(key, (value, key.startswith("output_token_throughput")))
            continue
        picked[key] = (value, key.startswith("output_token_throughput"))
    return picked


def _columns(summary, rows):
    """→ [(key, label)]：基础列 + SLA 约束引入的额外统计量（插到同一指标组后面）。"""
    columns = list(_BASE_COLUMNS)
    known = {key for key, _label in columns}
    thresholds = _sla_thresholds(summary, rows)
    for key in thresholds:
        if key in known:
            continue
        metric, _sep, agg = key.rpartition("_")
        label = f"{_METRIC_LABELS.get(metric, metric)} {agg.upper()}"
        # 插到同指标组的最后一个基础列后面；找不到就放到最后一列指标之前
        anchor = None
        for index, (existing, _lab) in enumerate(columns):
            if existing == metric or existing.startswith(metric + "_"):
                anchor = index
        columns.insert((anchor + 1) if anchor is not None else len(columns) - 1,
                       (key, label))
    return columns


def _threshold_text(value, unit, lower_bound):
    return f'{"≥" if lower_bound else "≤"} {_fmt(value)}{unit}'


def _verdict_cell(row):
    verdict = str(row.get("verdict") or "")
    cls = {"PASS": "v-pass", "FAIL": "v-fail"}.get(verdict, "v-unknown")
    mark = ' <span class="degraded" title="%s">降级</span>' % html.escape(
        str(row.get("degraded_reason") or "")) if row.get("degraded") else ""
    return f'<td><span class="{cls}">{html.escape(verdict)}</span>{mark}</td>'


def _cell(row, key, thresholds):
    """→ 单元格：越线的值标红（这是「一眼看出哪条约束破了」的关键）。"""
    value = _display_value(row, key)
    if value is None:
        return '<td class="missing">—</td>'
    cls = "n"
    title = ""
    threshold = thresholds.get(key)
    if threshold is not None:
        limit, lower_bound = threshold
        broken = value < limit if lower_bound else value > limit
        if broken:
            cls = "n over"
            title = ' title="超出 SLA 阈值 %s"' % html.escape(
                _threshold_text(limit, _unit_of(key), lower_bound))
    return f'<td class="{cls}"{title}>{_fmt(value)}</td>'


class _Table:
    """阶梯表的行模型：HTML 与 CSV 共用，保证两个观察面列一致。"""

    def __init__(self, summary):
        self.rows = _probe_rows(summary)
        self.columns = _columns(summary, self.rows)
        self.thresholds = _sla_thresholds(summary, self.rows)


def _endpoint_rows(summary):
    """→ (端点标签列表, {并发: {端点: {"hbm","ext"}}})：逐端点命中率（metrics_info）。

    数据来自 sla_summary.json 的 points[].hit_rate_by_endpoint（工具按 pod×engine 差分，
    per_pod 里每端点一行 ALL）。老摘要没有该字段 → 返回空，报告不画这张表。
    """
    labels = []
    data = {}
    for point in _probe_rows(summary):
        by_endpoint = point.get("hit_rate_by_endpoint") or {}
        if not isinstance(by_endpoint, dict) or not by_endpoint:
            continue
        conc = _num(point.get("concurrency"))
        if conc is None:
            continue
        bucket = data.setdefault(conc, {})
        for endpoint, rates in by_endpoint.items():
            if not isinstance(rates, dict):
                continue
            label = str(endpoint)
            if label not in labels:
                labels.append(label)
            hbm = _num(rates.get("hbm_hit_rate"))
            ext = _num(rates.get("ext_hit_rate"))
            if hbm is not None:
                bucket.setdefault(label, {})["hbm"] = round(hbm * 100, 2)
            if ext is not None:
                bucket.setdefault(label, {})["ext"] = round(ext * 100, 2)
    labels.sort()
    return labels, data


def _endpoint_table(summary, labels, data, scope, title):
    head = ('<tr><th class="rowhead">并发</th>'
            + "".join(f"<th>{html.escape(label)}</th>" for label in labels)
            + '<th class="sum">合计</th></tr>')
    body = []
    for point in sorted(_probe_rows(summary), key=lambda p: _num(p.get("concurrency")) or 0):
        conc = _num(point.get("concurrency"))
        if conc is None or conc not in data:
            continue
        cells = [f'<th class="rowhead">c={_fmt(conc)}</th>']
        for label in labels:
            value = data.get(conc, {}).get(label, {}).get(scope)
            cells.append('<td class="missing">—</td>' if value is None
                         else f"<td>{_fmt(value)}</td>")
        total = _display_value(point, "hbm_hit_rate" if scope == "hbm" else "ext_hit_rate")
        cells.append('<td class="missing">—</td>' if total is None
                     else f'<td class="sum">{_fmt(total)}</td>')
        body.append("<tr>" + "".join(cells) + "</tr>")
    if not body:
        return ""
    return (f"<h3>{html.escape(title)}</h3>"
            '<div class="tablewrap tight"><table class="pivot"><thead>'
            f"{head}</thead><tbody>{''.join(body)}</tbody></table></div>")


def _ladder_table(table, chosen_conc, ratio_min):
    head = ['<th class="rowhead">并发</th>']
    for key, label in table.columns:
        if key == "concurrency":
            continue
        unit = _unit_of(key)
        unit_html = f'<span class="sub">{unit}</span>' if unit else ""
        threshold = table.thresholds.get(key)
        if threshold is not None and key != "verdict":
            limit, lower_bound = threshold
            mark = f'<span class="thr">{"≥" if lower_bound else "≤"} {_fmt(limit)}</span>'
        else:
            mark = ""
        head.append(f"<th>{html.escape(label)}{mark}{unit_html}</th>")
    body = []
    for row in sorted(table.rows, key=lambda p: _num(p.get("concurrency")) or 0):
        kind = str(row.get("kind") or "")
        cells = [f'<td class="n">{_fmt(_num(row.get("concurrency")))}'
                 + (f'<span class="sub">{html.escape(_KIND_LABELS.get(kind, kind))}</span>'
                    if kind else "")
                 + "</td>"]
        for key, _label in table.columns:
            if key == "concurrency":
                continue
            if key == "verdict":
                cells.append(_verdict_cell(row))
            else:
                cells.append(_cell(row, key, table.thresholds))
        chosen = (chosen_conc is not None
                  and _num(row.get("concurrency")) == chosen_conc
                  and str(row.get("verdict")) == "PASS"
                  and not row.get("degraded"))
        cls = ' class="chosen"' if chosen else ""
        body.append(f"<tr{cls}>" + "".join(cells) + "</tr>")
    note = ("一行 = 一个探测点（按并发升序）；判定列旁「降级」= 实测并发未达目标的 %s%%，"
            "不参与最大可行并发。表头里的 ≤ / ≥ 是 SLA 阈值，越线的数值标红；"
            "— = 工具没解析到（-1 哨兵），不是 0。")
    return (f'<p class="table-note">{note % _fmt(round(ratio_min * 100, 1))}</p>'
            '<div class="tablewrap"><table class="ladder"><thead><tr>'
            f'{"".join(head)}</tr></thead><tbody>{"".join(body)}</tbody></table></div>')


def _ratio_min(summary):
    value = _num(summary.get("measured_concurrency_min_ratio"))
    return value if value is not None and value > 0 else 0.8


def _threshold_of(key, thresholds):
    """图表行键 → 阈值。输出吞吐的图表行键是 `output_token_throughput`，而 SLA 约束
    通常写成 `<...>_avg`（规范键），两者要能对上，否则吞吐图不会画阈值虚线。"""
    if key in thresholds:
        return thresholds[key]
    if key == "output_token_throughput":
        return thresholds.get("output_token_throughput_avg")
    return None


def _threshold_lines(thresholds, series_keys):
    out = []
    for key in series_keys:
        threshold = _threshold_of(key, thresholds)
        if threshold is not None:
            out.append((key, threshold[0]))
    return out


def _svg_chart(title, unit, series, rows, thresholds, axis):
    """单指标折线图：x = **并发**（升序），SLA 阈值画虚线，FAIL 点用红圈。

    旧实现的 x 是探测顺序（预检 → 指数 → 二分），二分阶段会往回跳，折线呈锯齿，
    读者会误以为「并发升上去延迟又掉下来」。
    """
    points_by_key = {}
    for key, _label, _color in series:
        pairs = []
        for x, row in rows:
            value = _display_value(row, key)
            if value is not None:
                pairs.append((x, value))
        points_by_key[key] = pairs
    values = [v for key, _l, _c in series for _x, v in points_by_key[key]]
    if len(values) < 2 or len(axis) < 2:
        return ""
    threshold_values = [t[0] for t in (_threshold_of(key, thresholds)
                                       for key, _l, _c in series) if t is not None]
    width, height, margin = 400, 205, 46
    plot_w, plot_h = width - margin - 12, height - margin - 22
    low = min(values + threshold_values)
    high = max(values + threshold_values)
    span = (high - low) or (abs(high) or 1.0)
    ymax_p = high + span * 0.12
    ymin_p = max(0.0, low - span * 0.12)
    yspan = (ymax_p - ymin_p) or 1.0

    def x_at(value):
        if len(axis) <= 1:
            return margin + plot_w / 2
        return margin + plot_w * axis.index(value) / (len(axis) - 1)

    def y_at(value):
        return margin + plot_h * (1 - (value - ymin_p) / yspan)

    chips = "".join(f'<span class="chip"><i class="dot" style="background:{color}"></i>'
                    f'{html.escape(label)}</span>' for _key, label, color in series)
    if any(_threshold_of(key, thresholds) is not None for key, _l, _c in series):
        chips += ('<span class="chip"><svg class="dash" viewBox="0 0 22 4" width="22" '
                  'height="4"><line x1="0" y1="2" x2="22" y2="2" class="threshold"/>'
                  '</svg>SLA 阈值</span>')
    parts = [f'<div class="chart"><h3>{html.escape(title)}'
             f'<span class="unit">（{html.escape(unit)}）</span></h3>'
             f'<div class="chips">{chips}</div>'
             f'<svg viewBox="0 0 {width} {height}" role="img" aria-label="{html.escape(title)}">']
    for i in range(4):
        gy = margin + plot_h * i / 3
        val = ymax_p - yspan * i / 3
        parts.append(f'<line x1="{margin}" y1="{gy:.1f}" x2="{margin + plot_w}" y2="{gy:.1f}" class="grid"/>')
        parts.append(f'<text x="{margin - 6}" y="{gy + 3:.1f}" class="tick" text-anchor="end">'
                     f'{_fmt(round(val, 2))}</text>')
    for value in axis:
        parts.append(f'<text x="{x_at(value):.1f}" y="{height - 8}" class="tick" '
                     f'text-anchor="middle">c={_fmt(value)}</text>')
    for key, limit in _threshold_lines(thresholds, [k for k, _l, _c in series]):
        gy = y_at(limit)
        if margin - 2 <= gy <= margin + plot_h + 2:
            parts.append(f'<line x1="{margin}" y1="{gy:.1f}" x2="{margin + plot_w}" y2="{gy:.1f}" class="threshold"/>')
            parts.append(f'<text x="{margin + plot_w}" y="{gy - 4:.1f}" class="tick threshold-text" '
                         f'text-anchor="end">阈值 {_fmt(limit)}</text>')
    for key, label, color in series:
        pts = points_by_key[key]
        if len(pts) >= 2:
            path = " ".join(f"{x_at(x):.1f},{y_at(v):.1f}" for x, v in pts)
            parts.append(f'<polyline points="{path}" class="line" style="stroke:{color}"/>')
        for x, value in pts:
            row = dict(rows)[x]
            failed = str(row.get("verdict") or "") == "FAIL"
            reason = str(row.get("reason") or "")
            if failed:
                parts.append(f'<circle cx="{x_at(x):.1f}" cy="{y_at(value):.1f}" r="4" class="fail-ring">'
                             f'<title>{label} · c={_fmt(x)}：{_fmt(value)} {html.escape(unit)} '
                             f'（FAIL：{html.escape(reason)}）</title></circle>')
            else:
                parts.append(f'<circle cx="{x_at(x):.1f}" cy="{y_at(value):.1f}" r="3.2" '
                             f'style="fill:{color}"><title>{label} · c={_fmt(x)}：'
                             f'{_fmt(value)} {html.escape(unit)}</title></circle>')
    parts.append("</svg></div>")
    return "".join(parts)


def _kpis(summary, table):
    rows = table.rows
    throughput = summary.get("throughput") or {}
    peak = throughput.get("peak") or {}
    best_ok = throughput.get("best_within_sla") or {}
    passing = [r for r in rows if str(r.get("verdict")) == "PASS"]
    judged = [r for r in rows if str(r.get("verdict")) in ("PASS", "FAIL")]
    measured = _num(summary.get("max_ok_concurrency_measured"))
    configured = _num(summary.get("max_ok_concurrency"))
    tiles = [
        ("最大可行并发（实测口径）", _fmt(measured) if measured is not None else "—",
         "PASS 且实测并发达标的最大并发，" + ("已复核" if measured is not None else "没有达标点")),
        ("最大可行并发（配置口径）", _fmt(configured) if configured is not None else "—",
         "工具 max_ok_concurrency（可能含没压满的点）"),
        ("SLA 内最高吞吐", (f"{_fmt(best_ok.get('value'))} tok/s"
                       if best_ok.get("value") is not None else "—"),
         (f"c={_fmt(best_ok.get('concurrency'))}" if best_ok.get("concurrency") is not None
          else "没有达标点")),
        ("输出吞吐峰值", (f"{_fmt(peak.get('value'))} tok/s"
                     if peak.get("value") is not None else "—"),
         (f"c={_fmt(peak.get('concurrency'))}"
          + ("（超出 SLA）" if peak.get("ok") is False else "（达标）"))
         if peak.get("concurrency") is not None else "—"),
        ("探测点", f"{len(judged)} 点 · PASS {len(passing)}",
         f"FAIL {len(judged) - len(passing)} · 降级 {sum(1 for r in rows if r.get('degraded'))}"),
    ]
    parts = ['<div class="kpis">']
    for label, value, hint in tiles:
        parts.append(f'<div class="kpi"><span class="kpi-label">{html.escape(label)}</span>'
                     f'<span class="kpi-value">{html.escape(value)}</span>'
                     f'<span class="kpi-hint">{html.escape(hint)}</span></div>')
    parts.append("</div>")
    return "".join(parts)


def _endpoints_text(pods):
    """上下文网格里的 metrics 端点摘要（URL 太长，超过 2 个只给前两个 + 数量）。"""
    items = [str(item) for item in pods if str(item).strip()]
    if not items:
        return "—（默认被测服务 host:port）"
    shown = "、".join(html.escape(item) for item in items[:2])
    if len(items) > 2:
        shown += f" 等 {len(items)} 个"
    return shown


def _context_grid(summary):
    """判定口径 + 搜索范围 + 负载形态，同一个网格里（不用三张表来回查）。"""
    sla = summary.get("sla") or {}
    sla_labels = summary.get("sla_labels") or []
    workload = summary.get("workload") or {}
    search = summary.get("search") or {}
    target = summary.get("target") or {}
    pairs = []
    for index, key in enumerate(sla):
        label = sla_labels[index] if index < len(sla_labels) else key
        pairs.append((f"约束 {index + 1}", str(label)))
    if not sla:
        if sla_labels:
            pairs.extend(("约束", str(label)) for label in sla_labels)
        else:
            pairs.append(("约束", "—"))
    pairs += [
        ("搜索范围", f"{_fmt(_num(search.get('start')))} → {_fmt(_num(search.get('max')))}"
                    f"（预算 {_fmt(_num(search.get('max_probes')))} 点，容差 {_fmt(_num(search.get('tolerance')))}）"),
        ("输入 / 输出长度", f"{_fmt(_num(workload.get('input_len')))} / "
                            f"{_fmt(_num(workload.get('output_len')))} tokens"),
        ("数据条数 / 请求速率", f"{_fmt(_num(workload.get('data_num')))} / "
                               f"{_fmt(_num(workload.get('request_rate')))}"
                               + ("（不限速）" if _num(workload.get("request_rate")) == 0 else "")),
        ("前缀形态", f"{html.escape(str(workload.get('dataset_type') or '—'))}"
                    f" · prefix_num={_fmt(_num(workload.get('prefix_num')))}"
                    f" · repeat={html.escape(str(workload.get('repeat_rate') or '—'))}"
                    f" · dp={_fmt(_num(workload.get('dp')))}"),
        ("目标服务", html.escape(str(target.get("base_url") or "—"))
                    + (f" · {html.escape(str(target.get('model')))}" if target.get("model") else "")),
        ("metrics 端点", _endpoints_text(target.get("pods") or [])),
        ("前缀预热", html.escape(str(search.get("prefix_warmup") or "—"))
                    + " · " + ("每点换 seed" if search.get("seed_per_point") else "复用同一份数据集")),
    ]
    return ('<div class="grid2">'
            + "".join(f"<div><span>{html.escape(str(k))}</span><span>{v}</span></div>"
                      for k, v in pairs)
            + "</div>")


_STYLE = """
:root{--ink:#0f172a;--muted:#64748b;--line:#e2e8f0;--bg:#f8fafc;--accent:#2563eb;
--good:#047857;--bad:#b91c1c}
*{box-sizing:border-box}
body{font:13px/1.5 system-ui,"Segoe UI","Microsoft YaHei",sans-serif;color:var(--ink);
margin:0;background:var(--bg)}
main{max-width:1180px;margin:0 auto;padding:20px}
h1{font-size:19px;margin:0 0 6px}
h2{font-size:15px;margin:22px 0 8px;padding-bottom:5px;border-bottom:1px solid var(--line)}
h3{font-size:13px;margin:14px 0 5px;font-weight:600}
.badge{display:inline-block;padding:1px 9px;border-radius:999px;font-weight:600;font-size:11px}
.badge.ok{background:#dcfce7;color:#166534}.badge.bad{background:#fee2e2;color:#991b1b}
.muted{color:var(--muted)}
.bad-text{color:#991b1b;font-size:12px}
.kpis{display:grid;grid-template-columns:repeat(auto-fit,minmax(180px,1fr));gap:10px;margin:14px 0}
.kpi{background:#fff;border:1px solid var(--line);border-radius:8px;padding:10px 12px;
display:flex;flex-direction:column;gap:2px}
.kpi-label{font-size:11px;color:var(--muted)}
.kpi-value{font-size:18px;font-weight:650;font-variant-numeric:tabular-nums}
.kpi-hint{font-size:11px;color:var(--muted);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
table{border-collapse:collapse;width:100%;background:#fff;font-size:12.5px}
th,td{border:1px solid var(--line);padding:5px 9px;text-align:right;white-space:nowrap}
th{background:#f1f5f9;text-align:center;font-weight:600;white-space:normal;line-height:1.3}
th.rowhead{text-align:left;background:#f8fafc}
tbody tr:hover{background:#f0f9ff}
td.n{font-variant-numeric:tabular-nums}
td.missing{color:#cbd5e1;text-align:center}
td.over{background:#fef2f2;color:var(--bad);font-weight:650}
tr.chosen{background:#ecfdf5;outline:2px solid #059669;outline-offset:-2px}
.sub{display:block;font-weight:400;color:var(--muted);font-size:10px;line-height:1.2}
.thr{display:block;font-weight:400;color:#b91c1c;font-size:10px}
.v-pass{background:#dcfce7;color:#166534;padding:1px 8px;border-radius:999px;font-weight:600}
.v-fail{background:#fee2e2;color:#991b1b;padding:1px 8px;border-radius:999px;font-weight:600}
.v-unknown{color:var(--muted)}
.degraded{color:#b45309;font-weight:600;cursor:help;font-size:11px}
.tablewrap{overflow:auto;border:1px solid var(--line);background:#fff}
.tablewrap.tight{max-height:none}
.tablewrap thead th{position:sticky;top:0;z-index:1}
td.sum,th.sum{background:#f8fafc;font-weight:650}
.table-note{color:var(--muted);font-size:11.5px;margin:6px 0}
.charts{display:grid;grid-template-columns:repeat(auto-fit,minmax(360px,1fr));gap:12px}
.chart{background:#fff;border:1px solid var(--line);border-radius:8px;padding:10px 12px}
.chart svg{width:100%;height:auto;display:block}
.grid{stroke:#eef2f7;stroke-width:1}
.line{fill:none;stroke-width:2;stroke-linejoin:round}
.threshold{stroke:#b91c1c;stroke-width:1.4;stroke-dasharray:6 4}
.threshold-text{fill:#b91c1c}
.fail-ring{fill:#fff;stroke:#b91c1c;stroke-width:2.2}
.tick{font-size:10px;fill:var(--muted)}
.chips{display:flex;flex-wrap:wrap;gap:2px 12px;margin:2px 0 6px}
.chip{font-size:10.5px;color:var(--muted);display:inline-flex;align-items:center;gap:3px}
.dash{vertical-align:middle}
.dot{display:inline-block;width:8px;height:8px;border-radius:2px;vertical-align:middle}
.unit{color:var(--muted);font-weight:400;font-size:11px;margin-left:4px}
.grid2{display:grid;grid-template-columns:repeat(auto-fit,minmax(280px,1fr));
gap:0 22px;margin:6px 0 12px}
.grid2 div{display:flex;justify-content:space-between;gap:12px;border-bottom:1px dashed #eef2f7;
padding:4px 0;font-size:12px}
.grid2 span:first-child{color:var(--muted);white-space:nowrap}
.grid2 span:last-child{font-variant-numeric:tabular-nums;text-align:right}
ul.notes{margin:6px 0;padding-left:20px}
ul.notes li{margin:3px 0;font-size:12px}
code{background:#f1f5f9;padding:1px 5px;border-radius:4px;font-size:12px}
footer{margin-top:26px;color:var(--muted);font-size:11.5px;border-top:1px solid var(--line);
padding-top:10px}
"""


def write_result_html(out, summary, meta):
    """→ 写出的 result.html 路径。summary 是已校验的 sla_summary.json dict。"""
    status = str(meta.get("status") or "").strip()
    if status in ("", "unknown"):
        # 独立运行（不带 AG_STATUS）时退回工具摘要自己的 status（completed / failed / …）
        status = str(summary.get("status") or "unknown")
    status_cls = "ok" if status in ("succeeded", "completed") else "bad"
    table = _Table(summary)
    axes = sorted({_num(row.get("concurrency")) for row in table.rows
                   if _num(row.get("concurrency")) is not None})
    row_by_conc = {_num(row.get("concurrency")): row for row in table.rows}
    measured = _num(summary.get("max_ok_concurrency_measured"))
    if measured is None:
        verified = [row for row in table.rows
                    if str(row.get("verdict")) == "PASS" and not row.get("degraded")]
        measured = max((_num(row.get("concurrency")) for row in verified), default=None)

    parts = [f"""<!doctype html><html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>aisbench-sla · SLA 搜索报告</title>
<style>{_STYLE}</style></head><body><main>"""]
    parts.append("<h1>aisbench-sla · SLA 搜索报告</h1>")
    parts.append(f'<p><span class="badge {status_cls}">{html.escape(status)}</span> '
                 f'<span class="muted">task={html.escape(str(meta.get("task_id") or "local"))} · '
                 f'runner v{html.escape(str(meta.get("runner_version") or "?"))} · '
                 f'tool {html.escape(str(summary.get("tool") or "?"))} · '
                 f'耗时 {_fmt(_num(summary.get("duration_s")))} s · '
                 f'{len(table.rows)} 个探测点</span></p>')
    note = str(summary.get("note") or "").strip()
    if note:
        parts.append(f'<p class="muted">结论：{html.escape(note)}</p>')
    if str(summary.get("error") or "").strip():
        parts.append(f'<p class="bad-text">工具报错：{html.escape(str(summary.get("error")))}</p>')

    parts.append(_kpis(summary, table))
    parts.append("<h2>判定口径与负载形态</h2>")
    parts.append(_context_grid(summary))
    parts.append("<h2>探测阶梯</h2>")
    parts.append(_ladder_table(table, measured, _ratio_min(summary)))
    parts.append('<p class="table-note">同一张表也以 CSV 形态给出：'
                 '<a href="result.csv">result.csv</a>（全列原始值在 '
                 '<code>sla_out/sla_points.csv</code>）。命中率两列都来自 /metrics 快照差分，'
                 '只作证据、不参与判定；External 没有 <code>external_prefix_cache_*</code> '
                 '计数器时显示 —（不是 0%）。</p>')

    # 逐端点命中率（metrics_info）：PD 分离时看「每个 P 节点各吃到多少」
    endpoint_labels, endpoint_data = _endpoint_rows(summary)
    if len(endpoint_labels) > 1:
        parts.append("<h2>命中率（按 metrics 端点）</h2>")
        parts.append('<p class="table-note">metrics_info 里每个端点各算一份（快照差分），'
                     '「合计」= 上表的命中率列；— = 该端点没拿到对应计数器（不是 0%）。</p>')
        parts.append(_endpoint_table(summary, endpoint_labels, endpoint_data, "hbm",
                                     "HBM 命中率（%）"))
        if any("ext" in values for bucket in endpoint_data.values() for values in bucket.values()):
            parts.append(_endpoint_table(summary, endpoint_labels, endpoint_data, "ext",
                                         "External 命中率（%）"))

    parts.append("<h2>趋势（x = 并发）</h2>")
    charts = []
    hit_series = [("hbm_hit_rate", "HBM", "#d97706")]
    if any(_display_value(row, "ext_hit_rate") is not None for row in table.rows):
        hit_series.append(("ext_hit_rate", "Ext", "#7c3aed"))
    for title, unit, series in _CHARTS + [("命中率（HBM / Ext）", "%", hit_series)]:
        chart = _svg_chart(title, unit, series,
                           [(conc, row_by_conc[conc]) for conc in axes if conc in row_by_conc],
                           table.thresholds, axes)
        if chart:
            charts.append(chart)
    if charts:
        parts.append('<p class="table-note">横轴是并发（升序）；虚线是 SLA 阈值，'
                     '红圈 = 该点判定 FAIL。</p><div class="charts">' + "".join(charts) + "</div>")
    else:
        parts.append('<p class="table-note">探测点不足 2 个，画不出趋势图。</p>')

    degraded = summary.get("degraded_points") or []
    warnings = summary.get("warnings") or []
    if degraded or warnings:
        parts.append("<h2>降级与警告</h2><ul class=notes>")
        for item in degraded:
            parts.append(f'<li>降级点 c={html.escape(str(item.get("concurrency")))}：实测 '
                         f'{html.escape(str(item.get("measured_concurrency")))}'
                         f'（{html.escape(str(item.get("measured_concurrency_ratio")))}）——'
                         f'{html.escape(str(item.get("reason") or ""))}</li>')
        for item in warnings:
            parts.append(f"<li>警告：{html.escape(str(item))}</li>")
        parts.append("</ul>")

    parts.append('<footer>数据来源：tool 的 sla_summary.json（run.sh 已校验），由 report.py 渲染；'
                 '本报告为自包含 HTML（无外部依赖），可直接归档或分享。</footer>')
    parts.append("</main></body></html>")

    path = os.path.join(out, "result.html")
    with open(path, "w", encoding="utf-8") as handle:
        handle.write("".join(parts))
    return path


def _csv_columns(table):
    """→ [(key, 表头)]：与阶梯表同序，命中率列名带 _pct 以免和 sla_points.csv（0~1）混淆。"""
    columns = []
    for key, _label in table.columns:
        if key == "concurrency":
            columns.append(("concurrency", "concurrency"))
            columns.append(("kind", "kind"))
        elif key == "verdict":
            columns.append(("verdict", "verdict"))
            columns.append(("degraded", "degraded"))
            columns.append(("measured_concurrency_ratio", "measured_concurrency_ratio"))
        elif key in ("hbm_hit_rate", "ext_hit_rate"):
            columns.append((key, key + "_pct"))
        else:
            columns.append((key, key))
    columns.append(("reason", "reason"))
    return columns


def _csv_number(value):
    """CSV 里的数：整数值不带 .0（并发点是 1 而不是 1.0），其余保留三位小数。"""
    if isinstance(value, float) and value.is_integer():
        return int(value)
    return round(value, 3)


def write_result_csv(out, summary):
    """→ 写出的 result.csv 路径；没有探测点时返回 None。

    阶梯表的机器可读形态：列与 result.html 的阶梯表一一对应（同样的单位、同样的顺序），
    一行 = 一个探测点、按并发升序。平台 CSV 页直接渲染它；工具的全列原始数据仍在
    `sla_out/sla_points.csv`（含 warmup 点与全部统计量）。"""
    table = _Table(summary)
    if not table.rows:
        return None
    columns = _csv_columns(table)
    path = os.path.join(out, "result.csv")
    with open(path, "w", newline="", encoding="utf-8") as handle:
        writer = csv.writer(handle)
        writer.writerow([header for _key, header in columns])
        for row in sorted(table.rows, key=lambda p: _num(p.get("concurrency")) or 0):
            line = []
            for key, _header in columns:
                if key == "degraded":
                    line.append("true" if row.get("degraded") else "false")
                elif key == "reason":
                    line.append(str(row.get("reason") or ""))
                elif key == "verdict":
                    line.append(str(row.get("verdict") or ""))
                elif key == "kind":
                    line.append(str(row.get("kind") or ""))
                elif key == "measured_concurrency_ratio":
                    ratio = _num(row.get("measured_concurrency_ratio"))
                    line.append("" if ratio is None else round(ratio, 3))
                else:
                    value = _display_value(row, key)
                    line.append("" if value is None else _csv_number(value))
            writer.writerow(line)
    return path


def _main(argv=None):
    """CLI：report.py --summary sla_summary.json --out <AG_OUTPUT_DIR>。

    元信息走环境变量（AG_STATUS/AG_CODE/AG_REASON/AG_TASK_ID/AG_ATTEMPT/
    AG_RUNNER_SEQ/AG_RUNNER_VERSION/AG_DURATION_MS），由 run.sh 注入。
    """
    import argparse

    parser = argparse.ArgumentParser(description="sla_summary.json → result.html + result.csv")
    parser.add_argument("--summary", required=True)
    parser.add_argument("--out", required=True)
    args = parser.parse_args(argv)
    with open(args.summary, "r", encoding="utf-8") as handle:
        summary = json.load(handle)
    meta = {
        "status": os.environ.get("AG_STATUS", "unknown"),
        "task_id": os.environ.get("AG_TASK_ID", "local"),
        "runner_version": os.environ.get("AG_RUNNER_VERSION", "unknown"),
    }
    path = write_result_html(args.out, summary, meta)
    csv_path = write_result_csv(args.out, summary)
    print(f"[runner] result.html: {path}")
    print(f"[runner] result.csv: {csv_path or '（没有探测点，未产出）'}")
    return 0


if __name__ == "__main__":
    import sys

    sys.exit(_main())
