"""验证 run_acc.run_with_timeout 的输出是「实时流式」而非「结束时一次性」。

不依赖 ais_bench：用当前 python 解释器跑一个每 0.5s 吐一行的子进程，
在 Runner 这边记录每行收到的时刻。若流式成立，各行时刻应两两相隔约 0.5s；
若攒到最后才吐，所有行会挤在最后一刻。
"""
import os
import sys
import tempfile
import threading
import time

HERE = os.path.dirname(os.path.abspath(__file__))
RUNNER_DIR = os.path.dirname(HERE)
sys.path.insert(0, RUNNER_DIR)

import run_acc  # noqa: E402

TICKER = r"""
import time
for i in range(1, 6):
    print("TICK %d" % i, flush=True)
    time.sleep(0.5)
"""


def main():
    tmp = tempfile.mkdtemp()
    ticker = os.path.join(tmp, "ticker.py")
    with open(ticker, "w", encoding="utf-8") as f:
        f.write(TICKER)
    log_path = os.path.join(tmp, "out.log")

    # 用 python 解释器本身作为 aisbench_cmd：跨平台一定可执行
    cmd = [sys.executable, ticker]

    arrivals = []
    real_stdout = sys.stdout

    class Tap:
        """记录每行到达的时刻，同时透传。"""

        def write(self, text):
            for line in text.splitlines():
                if line.strip():
                    arrivals.append((time.time(), line.strip()))
            return real_stdout.write(text)

        def flush(self):
            return real_stdout.flush()

    sys.stdout = Tap()
    started = time.time()
    try:
        rc, timed_out, elapsed = run_acc.run_with_timeout(cmd, log_path, 60, stream=True)
    finally:
        sys.stdout = real_stdout

    print("\n== 到达时刻（相对启动）==")
    prev = None
    gaps = []
    for ts, line in arrivals:
        rel = ts - started
        gap = "" if prev is None else "  (+%.2fs)" % (ts - prev)
        print("  %5.2fs  %-10s%s" % (rel, line, gap))
        if prev is not None:
            gaps.append(ts - prev)
        prev = ts

    with open(log_path, encoding="utf-8") as f:
        file_lines = [l for l in f.read().splitlines() if l.strip()]
    # 日志文件里除了子进程输出，还有 Runner 自己写的 `$ <cmd>` 回显（便于回溯跑的是什么）
    file_ticks = [l for l in file_lines if l.startswith("TICK")]
    has_cmd_echo = any(l.startswith("$ ") for l in file_lines)

    failures = []
    if rc != 0:
        failures.append("退出码应为 0，实际 %d" % rc)
    if timed_out:
        failures.append("不应超时")
    ticks = [l for _, l in arrivals if l.startswith("TICK")]
    if len(ticks) != 5:
        failures.append("stdout 应收到 5 行 TICK，实际 %d" % len(ticks))
    if len(file_ticks) != 5:
        failures.append("日志文件应落 5 行 TICK，实际 %d" % len(file_ticks))
    if not has_cmd_echo:
        failures.append("日志文件缺少 `$ <cmd>` 回显")
    # 流式判据：首行应在子进程结束前就到达（总耗时约 2.5s）
    if arrivals:
        first_rel = arrivals[0][0] - started
        if first_rel > elapsed * 0.6:
            failures.append(
                "首行 %.2fs 才到，总耗时 %.2fs —— 像是攒到最后才输出" % (first_rel, elapsed))
    # 各行之间应大致均匀（不能全挤在一瞬间）
    if gaps and max(gaps) > 1.5:
        failures.append("行间隔最大 %.2fs，输出不均匀" % max(gaps))

    print()
    if failures:
        for f in failures:
            print("  FAIL", f)
        return 1
    print("  PASS 日志实时流式输出（首行 %.2fs 到达，总耗时 %.2fs）"
          % (arrivals[0][0] - started, elapsed))
    return 0


if __name__ == "__main__":
    sys.exit(main())
