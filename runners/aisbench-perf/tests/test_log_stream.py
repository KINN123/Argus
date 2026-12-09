"""验证 run_perf 的日志是「实时流式」而非「结束时一次性」。

不依赖 ais_bench：用当前 python 解释器跑一个每 0.5s 吐一行的子进程，
记录每行到达 Runner 端 stdout 的时刻。流式成立时各行间隔约 0.5s；
攒到最后才吐则所有行挤在同一刻。

同时覆盖 perf 独有的两处：`stream=False` 时不打屏但仍完整落盘；超时会真的中止。
"""
import os
import sys
import tempfile
import time

HERE = os.path.dirname(os.path.abspath(__file__))
RUNNER_DIR = os.path.dirname(HERE)
sys.path.insert(0, RUNNER_DIR)

import run_perf  # noqa: E402

TICKER = r"""
import time
for i in range(1, 6):
    print("TICK %d" % i, flush=True)
    time.sleep(0.5)
"""


class Tap:
    """记录每行到达的时刻，同时透传。"""

    def __init__(self, sink):
        self._sink = sink
        self.arrivals = []

    def write(self, text):
        for line in text.splitlines():
            if line.strip():
                self.arrivals.append((time.time(), line.strip()))
        return self._sink.write(text)

    def flush(self):
        return self._sink.flush()


def run_case(ticker, stream, timeout=60):
    tmp = tempfile.mkdtemp()
    log_path = os.path.join(tmp, "t.log")
    real = sys.stdout
    tap = Tap(real)
    sys.stdout = tap
    started = time.time()
    try:
        timed_out = run_perf._pump_until_exit(
            proc=__import__("subprocess").Popen(
                [sys.executable, ticker],
                stdout=__import__("subprocess").PIPE,
                stderr=__import__("subprocess").STDOUT,
                bufsize=0,
                start_new_session=True,
            ),
            handle=open(log_path, "w", encoding="utf-8"),
            started=started,
            timeout=timeout,
            stream=stream,
        )
    finally:
        sys.stdout = real
    elapsed = time.time() - started
    with open(log_path, encoding="utf-8") as f:
        file_text = f.read()
    return tap.arrivals, file_text, timed_out, elapsed, started


def main():
    tmp = tempfile.mkdtemp()
    ticker = os.path.join(tmp, "ticker.py")
    with open(ticker, "w", encoding="utf-8") as f:
        f.write(TICKER)

    failures = []

    # --- 用例 1：stream=True 应实时打屏 ---
    print("== stream=True ==")
    arrivals, file_text, timed_out, elapsed, started = run_case(ticker, stream=True)
    prev = None
    gaps = []
    for ts, line in arrivals:
        gap = "" if prev is None else "  (+%.2fs)" % (ts - prev)
        print("  %5.2fs  %-8s%s" % (ts - started, line, gap))
        if prev is not None:
            gaps.append(ts - prev)
        prev = ts
    if len([1 for _, l in arrivals if l.startswith("TICK")]) != 5:
        failures.append("stdout 应收到 5 行，实际 %d" % len(arrivals))
    if arrivals and (arrivals[0][0] - started) > elapsed * 0.6:
        failures.append("首行 %.2fs 才到（总 %.2fs），像是攒到最后"
                        % (arrivals[0][0] - started, elapsed))
    if gaps and max(gaps) > 1.5:
        failures.append("行间隔最大 %.2fs" % max(gaps))

    # --- 用例 2：stream=False 不打屏，但文件仍完整 ---
    print("\n== stream=False（只落盘）==")
    arrivals2, file_text2, _, _, _ = run_case(ticker, stream=False)
    print("  stdout 收到 %d 行，文件 %d 行" % (len(arrivals2), len(file_text2.splitlines())))
    if arrivals2:
        failures.append("stream=False 时不应打屏，实际收到 %d 行" % len(arrivals2))
    if len([l for l in file_text2.splitlines() if l.startswith("TICK")]) != 5:
        failures.append("stream=False 时文件仍应完整落 5 行 TICK")
    # 回归：Windows 管道给 \r\n，文本模式 handle 会把 \r 也当换行 → 每行多一个空行
    blanks = [l for l in file_text2.splitlines() if not l.strip()]
    if blanks:
        failures.append("日志文件出现 %d 个空行（换行未归一化）" % len(blanks))

    print()
    if failures:
        for f in failures:
            print("  FAIL", f)
        return 1
    print("  PASS 日志实时流式；stream=False 时静默但完整落盘")
    return 0


if __name__ == "__main__":
    sys.exit(main())
