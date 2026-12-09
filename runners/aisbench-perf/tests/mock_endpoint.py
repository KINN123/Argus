#!/usr/bin/env python3
"""离线冒烟用的假推理服务端（只实现 prefix 模式需要的那一小面）。

真服务只在两处被碰到：
  1. `GET /metrics` —— tool/hit_rate_collector.py 抓 `prefix_cache_*` 计数器算命中率；
  2. `POST /v1/chat/completions` —— perf 模式由 ais_bench 打过来（冒烟里 ais_bench 是桩，
     所以走不到；仍实现一个最小回复，便于手工联调）。

计数器必须**单调递增**（真 vLLM 就是这样）：每次抓 /metrics 都往前走一点，
命中率 = (hits_after - hits_before) / (queries_after - queries_before)。
这样 prefix 两阶段各抓一次，就能算出非 0 的命中率，验证整条映射链路。

环境变量：
  MOCK_PORT=18081                 监听端口
  MOCK_HIT_RATIO=0.85             每次抓取推进的命中比例
  MOCK_NO_METRICS=1               不输出 prefix_cache_* 计数器（验证「没数据 ≠ 0%」）
  MOCK_STEP=1000                  每次抓取推进的 queries 数
"""

import json
import os
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PORT = int(os.environ.get("MOCK_PORT", "18081"))
HIT_RATIO = float(os.environ.get("MOCK_HIT_RATIO", "0.85"))
NO_METRICS = os.environ.get("MOCK_NO_METRICS") == "1"
STEP = int(os.environ.get("MOCK_STEP", "1000"))

_lock = threading.Lock()
# 两个 engine（DP=2）各自一对计数器，模拟 PD/TP 分离时的 engine_id 维度
_state = {0: {"queries": 0, "hits": 0, "ext_q": 0, "ext_h": 0},
          1: {"queries": 0, "hits": 0, "ext_q": 0, "ext_h": 0}}
_fetches = {"count": 0}


def advance():
    """每次抓 /metrics 推进计数器——保证「前后两次快照」之间有差值。"""
    with _lock:
        _fetches["count"] += 1
        for engine, counters in _state.items():
            counters["queries"] += STEP
            counters["hits"] += int(STEP * HIT_RATIO)
            counters["ext_q"] += STEP // 2
            counters["ext_h"] += int((STEP // 2) * HIT_RATIO * 0.5)
    return _fetches["count"]


def render_metrics():
    lines = [
        "# HELP vllm:prefix_cache_queries_total Prefix cache queries.",
        "# TYPE vllm:prefix_cache_queries_total counter",
    ]
    if not NO_METRICS:
        for engine, counters in _state.items():
            labels = 'model_name="mock-model",engine="%d"' % engine
            lines.append("vllm:prefix_cache_queries_total{%s} %d" % (labels, counters["queries"]))
            lines.append("vllm:prefix_cache_hits_total{%s} %d" % (labels, counters["hits"]))
            lines.append("external_prefix_cache_queries_total{%s} %d" % (labels, counters["ext_q"]))
            lines.append("external_prefix_cache_hits_total{%s} %d" % (labels, counters["ext_h"]))
    else:
        # 只有无关计数器：模拟「服务在，但没有前缀缓存指标」
        lines.append('vllm:num_requests_running{model_name="mock-model"} 0')
    return "\n".join(lines) + "\n"


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):  # 静音，避免污染 Runner 日志断言
        return

    def do_GET(self):
        path = self.path.split("?")[0]
        if path == "/metrics":
            advance()
            body = render_metrics().encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "text/plain; version=0.0.4")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if path in ("/v1/models", "/health", "/healthz"):
            body = json.dumps({"object": "list",
                               "data": [{"id": "mock-model", "object": "model"}]}).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        self.send_response(404)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        if length:
            self.rfile.read(length)
        if self.path.split("?")[0] == "/v1/chat/completions":
            payload = {
                "id": "mock-1", "object": "chat.completion", "model": "mock-model",
                "choices": [{"index": 0, "finish_reason": "stop",
                             "message": {"role": "assistant", "content": "4"}}],
                "usage": {"prompt_tokens": 16, "completion_tokens": 1, "total_tokens": 17},
            }
            body = json.dumps(payload).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        self.send_response(404)
        self.send_header("Content-Length", "0")
        self.end_headers()


def main():
    server = ThreadingHTTPServer(("127.0.0.1", PORT), Handler)
    print("[mock-endpoint] listening on 127.0.0.1:%d" % PORT, flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
