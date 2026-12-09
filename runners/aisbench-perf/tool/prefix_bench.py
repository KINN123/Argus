"""
Prefix Cache Performance Benchmark Tool.

A streamlined tool for testing vLLM prefix cache performance using AISBench.
Only supports the two-phase prefix test workflow:
  Phase 1 (warmup): Send prefix-only requests at dp concurrency to warm KV cache
  Phase 2 (full):   Send full dataset requests at target concurrency

Configuration priority: CLI arguments > config.py > hardcoded defaults
Results are written to CSV and JSONL with per-DP and aggregated hit rates.

Multi-round support: --rounds accepts JSON file path or inline JSON string,
each round overriding test-specific fields while sharing service/global config.
"""

import argparse
import copy
import errno
import json
import logging
import os
import re
import shlex
import shutil
import subprocess
import sys

from config import *  # Load default configuration
from dataset_generator import create_prefix_dataset, parse_prefix_ratio
from hit_rate_collector import HitRateCollector
from result_writer import (
    archive_log,
    build_result_row,
    parse_aisbench_log,
    write_csv,
    write_jsonl,
)

logging.basicConfig(
    level=logging.INFO,
    format="[%(levelname)s] %(message)s",
)
logger = logging.getLogger(__name__)

# ---------------------------------------------------------------------------
# Round-overridable fields — these can differ per round in multi-round mode
# ---------------------------------------------------------------------------
ROUND_OVERRIDABLE_KEYS = [
    "input_len", "output_len", "data_num", "concurrency",
    "request_rate", "prefix_num", "repeat_rate", "dp", "seed",
    "test_name",  # Optional name label for this round (written to result CSV)
]


# ---------------------------------------------------------------------------
# CLI argument parser — defaults from config.py, CLI overrides
# ---------------------------------------------------------------------------

def parse_arguments() -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="AISBench Prefix Cache Performance Test",
        formatter_class=argparse.RawDescriptionHelpFormatter,
        epilog="""
Configuration priority: CLI arguments > config.py > hardcoded defaults.
Edit config.py for convenience when running tests manually.

Examples:
  # Basic prefix test with dp=2 (using config.py defaults where not specified)
  python prefix_bench.py --model_path /home/weights/model --work_path /home/benchmark \
      --host_ip 10.0.0.1 --host_port 8004 --input_len 8192 --output_len 1 \
      --data_num 32 --concurrency 8 --repeat_rate 0.5 --dp 2 --seed 1

  # Multi-round testing via --rounds (JSON file or inline)
  python prefix_bench.py --model_path /home/weights/model --work_path /home/benchmark \
      --host_ip 10.0.0.1 --host_port 8004 \
      --rounds '[{"input_len":3500,"seed":1},{"input_len":8500,"seed":2}]'

  # Multi-round testing via JSON file
  python prefix_bench.py --model_path /home/weights/model --work_path /home/benchmark \
      --host_ip 10.0.0.1 --host_port 8004 --rounds rounds_config.json

  # Legacy: shell script multi-round (results accumulate in same CSV)
  for cc in 8 16 32; do
      python prefix_bench.py --model_path /home/weights/model --work_path /home/benchmark \
          --host_ip 10.0.0.1 --host_port 8004 --concurrency $cc --data_num $(($cc*4)) \
          --repeat_rate 0.5 --dp 2 --seed $cc
  done
        """,
    )

    # ===== Service configuration =====
    parser.add_argument("--host_ip", type=str, default=HOST_IP,
                        help=f"Target server IP (default from config: {HOST_IP})")
    parser.add_argument("--host_port", type=int, default=HOST_PORT,
                        help=f"Target server port (default from config: {HOST_PORT})")
    parser.add_argument("--url", type=str, default=URL,
                        help=f"Full URL overriding host_ip/host_port (default from config: {URL}). "
                             "Useful for Docker: http://host.docker.internal:8080")
    parser.add_argument("--model_name", type=str, default=MODEL_NAME,
                        help=f"Model name for API (default from config: {MODEL_NAME}, empty=auto-detect)")
    parser.add_argument("--model_path", type=str, default=MODEL_PATH,
                        help=f"Tokenizer/model weights path (default from config: {MODEL_PATH})")
    parser.add_argument("--npu_num", type=int, default=NPU_NUM,
                        help=f"NPU card count (default from config: {NPU_NUM})")

    # ===== Test configuration =====
    parser.add_argument("--test_name", type=str, default=TEST_NAME,
                        help=f"Optional name label for this test (default from config: {TEST_NAME})")
    parser.add_argument("--input_len", type=int, default=INPUT_LEN,
                        help=f"Input token length (default from config: {INPUT_LEN})")
    parser.add_argument("--output_len", type=int, default=OUTPUT_LEN,
                        help=f"Output token length (default from config: {OUTPUT_LEN})")
    parser.add_argument("--data_num", type=int, default=DATA_NUM,
                        help=f"Number of dataset entries (default from config: {DATA_NUM})")
    parser.add_argument("--concurrency", type=int, default=CONCURRENCY,
                        help=f"Max concurrency for full test (default from config: {CONCURRENCY})")
    parser.add_argument("--request_rate", type=int, default=REQUEST_RATE,
                        help=f"Request rate (default from config: {REQUEST_RATE}, 0=burst)")
    parser.add_argument("--test_type", type=str, default=TEST_TYPE,
                        choices=["stream", "text"],
                        help=f"API test type (default from config: {TEST_TYPE})")

    # ===== Prefix configuration =====
    parser.add_argument("--prefix_num", type=int, default=PREFIX_NUM,
                        help=f"Number of distinct prefixes (default from config: {PREFIX_NUM})")
    parser.add_argument("--repeat_rate", type=float, default=REPEAT_RATE,
                        help=f"Prefix repeat rate (default from config: {REPEAT_RATE}, "
                             "supports 0.5 or percentage string via --rounds)")
    parser.add_argument("--dp", type=int, default=DP,
                        help=f"Data-parallelism degree (default from config: {DP})")
    parser.add_argument("--seed", type=int, default=SEED,
                        help=f"Random seed (default from config: {SEED}; 0=pure random)")

    # ===== Variable-length configuration =====
    parser.add_argument("--length_mean", type=int, default=LENGTH_MEAN,
                        help=f"Gaussian mean for variable length (default from config: {LENGTH_MEAN})")
    parser.add_argument("--length_std", type=float, default=LENGTH_STD,
                        help=f"Gaussian std for variable length (default from config: {LENGTH_STD})")
    parser.add_argument("--length_min", type=int, default=LENGTH_MIN,
                        help=f"Min length (default from config: {LENGTH_MIN})")
    parser.add_argument("--length_max", type=int, default=LENGTH_MAX,
                        help=f"Max length (default from config: {LENGTH_MAX})")

    # ===== AISBench configuration =====
    parser.add_argument("--work_path", type=str, default=WORK_PATH,
                        help=f"AISBench installation directory (default from config: {WORK_PATH})")
    parser.add_argument("--dataset_path", type=str, default=DATASET_PATH,
                        help=f"Dataset storage directory (default from config: {DATASET_PATH})")
    parser.add_argument("--output_dir", type=str, default=OUTPUT_DIR,
                        help=f"AISBench output directory (default from config: {OUTPUT_DIR})")
    parser.add_argument("--summarizer", type=str, default=SUMMARIZER,
                        help=f"AISBench summarizer (default from config: {SUMMARIZER})")
    parser.add_argument("--enable_think", action="store_true", default=ENABLE_THINK,
                        help="Enable thinking mode for DeepSeek V3.1")

    # [argus-local] 以下三个开关上游没有，是 Argus Runner 契约所需的接线：
    parser.add_argument("--aisbench_cmd", type=str, default="ais_bench",
                        help="ais_bench executable (may include interpreter). "
                             "Used to swap in a stub for offline smoke tests.")
    parser.add_argument("--aisbench_extra_args", type=str, default="",
                        help="Extra raw args appended to the ais_bench command "
                             "(e.g. '--config-dir /tmp/ws/ais_bench/benchmark/configs').")
    parser.add_argument("--num_warmups", type=str, default="0",
                        help="Value for ais_bench --num-warmups. Empty string = omit the flag "
                             "entirely (upstream FAQ #2: old ais_bench rejects it). Default '0'.")

    # ===== Results configuration =====
    parser.add_argument("--result_csv", type=str, default=RESULT_CSV,
                        help=f"Result CSV path (default from config: {RESULT_CSV})")
    parser.add_argument("--result_jsonl", type=str, default=RESULT_JSONL,
                        help=f"Result JSONL path (default from config: {RESULT_JSONL})")

    # ===== Hit rate collection =====
    parser.add_argument("--pod_info", type=str, nargs="+", default=None,
                        help="Pod addresses for hit rate (ip:port pairs). "
                             "If not specified, uses POD_INFO from config or host_ip:host_port")

    # ===== Dataset override =====
    parser.add_argument("--dataset", type=str, default=None,
                        help="Use existing dataset JSONL file (skip generation)")

    # ===== Multi-round configuration =====
    parser.add_argument("--rounds", type=str, default=None,
                        help="Multi-round test config: JSON file path or inline JSON string. "
                             "Each round is a dict overriding test-specific fields "
                             "(input_len, output_len, data_num, concurrency, "
                             "request_rate, prefix_num, repeat_rate, dp, seed, test_name). "
                             "Missing fields inherit from CLI/config defaults. "
                             "seed=0 means pure random. "
                             "E.g.: '[{\"input_len\":8500,\"seed\":2}]' or 'rounds_config.json'. "
                             "Also supports AISBENCH_TEST_CASE env var when --rounds not specified.")

    return parser.parse_args()


# ---------------------------------------------------------------------------
# Load and parse rounds config
# ---------------------------------------------------------------------------

def load_rounds(rounds_arg) -> list:
    """Load multi-round config from inline JSON, JSON file, or environment variable.

    Args:
        rounds_arg: Either an inline JSON string (starting with '[' or '{'),
                    or a path to a JSON file, or None.
                    If None, falls back to AISBENCH_TEST_CASE environment variable.

    Returns:
        List of dicts, each representing a round's overrides.
        A single dict is wrapped into a list of one element.
        None if no config is available (single-round mode).
    """
    # Resolve source: CLI --rounds > env AISBENCH_TEST_CASE
    source = rounds_arg
    if source is None:
        env_val = os.getenv("AISBENCH_TEST_CASE")
        if env_val:
            source = env_val
            logger.info("Using test config from AISBENCH_TEST_CASE env var")

    if source is None:
        return None

    stripped = source.strip()

    if stripped.startswith("[") or stripped.startswith("{"):
        # Inline JSON string
        try:
            rounds = json.loads(stripped)
        except json.JSONDecodeError as e:
            logger.error(f"Failed to parse inline JSON: {e}")
            sys.exit(1)
    else:
        # JSON file path
        try:
            with open(stripped, "r", encoding="utf-8") as f:
                rounds = json.load(f)
        except (FileNotFoundError, json.JSONDecodeError) as e:
            logger.error(f"Failed to load JSON from file '{stripped}': {e}")
            sys.exit(1)

    # Wrap single dict into list
    if isinstance(rounds, dict):
        rounds = [rounds]

    if not isinstance(rounds, list):
        logger.error(f"--rounds must be a JSON list or dict, got {type(rounds).__name__}")
        sys.exit(1)

    # Validate each round dict
    for i, round_cfg in enumerate(rounds):
        if not isinstance(round_cfg, dict):
            logger.error(f"Round {i+1} must be a dict, got {type(round_cfg).__name__}")
            sys.exit(1)
        for key in round_cfg:
            if key not in ROUND_OVERRIDABLE_KEYS:
                logger.warning(f"Round {i+1}: unknown override key '{key}' "
                               f"(allowed: {ROUND_OVERRIDABLE_KEYS})")

    return rounds


# ---------------------------------------------------------------------------
# Merge round overrides into base args
# ---------------------------------------------------------------------------

def merge_round_args(base_args: argparse.Namespace, overrides: dict) -> argparse.Namespace:
    """Create a new Namespace from base_args, overridden by round-specific values.

    Only ROUND_OVERRIDABLE_KEYS are allowed to be overridden.
    Global config (host, model, AISBench, etc.) is shared across all rounds.
    """
    round_args = copy.deepcopy(base_args)

    for key, value in overrides.items():
        if key in ROUND_OVERRIDABLE_KEYS:
            setattr(round_args, key, value)
        else:
            logger.warning(f"Skipping non-overridable key '{key}' in round config")

    # Handle repeat_rate that may come as percentage string "50%"
    # parse_prefix_ratio handles both "0.5" and "50%"
    # If overrides provided a string, convert it properly
    if isinstance(round_args.repeat_rate, str):
        round_args.repeat_rate = parse_prefix_ratio(round_args.repeat_rate)

    return round_args


# ---------------------------------------------------------------------------
# Resolve pod_info with priority: CLI > config.py > host_ip:host_port
# ---------------------------------------------------------------------------

def resolve_pod_info(args: argparse.Namespace) -> list:
    """Resolve pod_info with priority: CLI > config.py > url > host_ip:host_port.

    When url is provided (e.g. Docker: http://host.docker.internal:8080),
    extract host:port from it for metrics collection, since the vLLM /metrics
    endpoint is typically on the same host as the API endpoint.
    """
    if args.pod_info is not None:
        # CLI explicitly provided
        return args.pod_info

    # Use config.py POD_INFO (imported via `from config import *`)
    if POD_INFO:
        return POD_INFO

    # If url is provided, extract host:port from it for metrics endpoint
    if args.url:
        url_match = re.search(r"https?://([^:/]+):(\d+)", args.url)
        if url_match:
            return [f"{url_match.group(1)}:{url_match.group(2)}"]

    # Fallback to host_ip:host_port
    return [f"{args.host_ip}:{args.host_port}"]


# ---------------------------------------------------------------------------
# Symlink helper
# ---------------------------------------------------------------------------

def symlink_force(target: str, link_name: str) -> None:
    """Create a symlink, replacing existing one if necessary.

    [argus-local] 软链失败时退化为**硬拷贝**。软链在这里只是省空间的手段
    （把生成的模型配置与数据集接进 ais_bench 的工作树），不是语义要求。
    真会失败的两类环境：
      - Windows 非管理员（WinError 1314，创建符号链接需要特权）；
      - 目标与源不在同一文件系统/有挂载策略限制的容器里。
    上游直接抛异常把整个 Runner 打挂；平台 Job 里不该因为「省几 KB」而失败。
    """
    logger.info(f"Symlink: {link_name} ==> {target}")
    try:
        if os.path.islink(link_name) or os.path.exists(link_name):
            os.remove(link_name)
        os.symlink(target, link_name)
        return
    except OSError as e:
        if isinstance(e, FileExistsError) or getattr(e, "errno", None) == errno.EEXIST:
            try:
                os.remove(link_name)
                os.symlink(target, link_name)
                return
            except OSError as e2:
                e = e2
        logger.warning(f"Symlink failed ({e}); falling back to copy")
    try:
        parent = os.path.dirname(link_name)
        if parent:
            os.makedirs(parent, exist_ok=True)
        shutil.copy2(target, link_name)
    except OSError as e:
        logger.error(f"Copy fallback also failed for {link_name}: {e}")
        raise


# ---------------------------------------------------------------------------
# AISBench command and config generation
# ---------------------------------------------------------------------------

def _run_aisbench(cmd: str) -> int:
    """Run one ais_bench invocation, returning its real exit code.

    [argus-local] 上游用 `os.system(cmd)`：
      - Windows 下 `os.system` 返回值是 cmd.exe 的退出码，语义与 POSIX 不同；
      - 命令尾部是 `| tee`，POSIX 下取到的是 **tee** 的退出码——ais_bench 崩了也返回 0。
      - `os.system` 内部是阻塞 `waitpid`，**父进程收到 SIGTERM 也会被挂起直到子进程退出**：
        超时把整个进程组杀掉时，本进程要等 ais_bench 自己跑完才肯死，超时形同虚设。
    `generate_aisbench_command()` 已经用 `bash -o pipefail` 包了一层，这里再统一
    归一化 shell 返回码，让上层拿到的是「ais_bench 是否成功」。

    改用 subprocess 后 SIGTERM 能立即生效（run_perf.py 会把整组杀掉）。
    """
    proc = subprocess.Popen(cmd, shell=True, start_new_session=True)
    try:
        return proc.wait()
    except KeyboardInterrupt:
        proc.terminate()
        raise
    finally:
        if proc.poll() is None:
            proc.terminate()


def generate_aisbench_command(summarizer: str, output_dir: str,
                              num_warmups: str = "0",
                              aisbench_cmd: str = "ais_bench",
                              extra_args: str = "") -> str:
    """Generate the AISBench CLI command string with platform-appropriate log capture.

    [argus-local] 相对上游的改动（见 tool/VENDORED.md 第 1、2 条）：
      - 命令名与 --num-warmups 可配：上游把 `ais_bench` / `--num-warmups 0` 写死，
        旧版 ais_bench 不认该开关（上游 FAQ #2），且离线冒烟没法换成桩程序；
      - `--config-dir` 由调用方经 extra_args 追加（平台根文件系统只读，源码根在 /tmp）；
      - **日志截断而不是追加**：上游 `tee aisbench.log` 追加，多轮时
        `parse_aisbench_log()` 读整个文件会串台（第 2 轮读到第 1 轮的指标）；
      - `bash -o pipefail` 包一层：上游取的是**最后一条 tee 的退出码**，
        ais_bench 崩了也返回 0，平台会把失败记成 succeeded。
    """
    parts = [
        f"{aisbench_cmd} --models vllm_api_chat_temp",
        "--datasets gsm8k_gen_0_shot_cot_str_perf",
        "--mode perf --summarizer " + shlex.quote(summarizer),
        "--work-dir " + shlex.quote(output_dir),
        "--debug",
    ]
    warmups = (num_warmups or "").strip()
    if warmups:
        parts.append("--num-warmups " + shlex.quote(warmups))
    if extra_args and extra_args.strip():
        parts.append(extra_args.strip())

    base_cmd = " ".join(parts)
    if sys.platform == "win32":
        # Windows: tee not available on cmd.exe, redirect to log file
        return f"{base_cmd} > aisbench.log 2>&1"
    # 截断（> 而非 >>）保证 parse_aisbench_log 只看到本次执行；
    # pipefail 保证退出码是 ais_bench 的而不是 tee 的。
    return f"bash -o pipefail -c {shlex.quote(base_cmd + ' 2>&1 | tee aisbench.log')}"


def modify_aisbench_api(
    model_path: str,
    model_name: str,
    host_ip: str,
    host_port: int,
    url: str,
    concurrency: int,
    output_len: int,
    request_rate: int,
    test_type: str,
    enable_think: bool,
    work_path: str,
) -> None:
    """Generate the AISBench model config file from template and symlink it.

    Uses re.sub() line-by-line substitution. Numeric parameters are
    converted to strings internally for template substitution (the template
    uses bare numeric placeholders like port_for_replace without quotes).

    The `url` parameter overrides host_ip/host_port for the actual API endpoint.
    When url is non-empty, AISBench uses it directly (bypassing host_ip validation).
    host_ip must still be a valid IPv4/IPv6 address to pass config validation.
    """
    template_path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "default_api.py")
    temp_path = os.path.join(os.getcwd(), "temp_api.py")

    # Determine API class and abbreviation
    if test_type == "text":
        api_class = "VLLMCustomAPIChat"
        api_abbr = "vllm-api-general-chat"
    else:
        api_class = "VLLMCustomAPIChatStream"
        api_abbr = "vllm-api-stream-chat"

    # Generation kwargs string (replaces the dict body inside generation_kwargs=dict(...))
    generation_kwargs = "temperature=0,\n\t\t\tignore_eos=True"
    if enable_think:
        generation_kwargs += ",\n\t\t\tchat_template_kwargs={\"enable_thinking\": True}"

    with open(template_path, "r", encoding="utf-8") as f_in:
        lines = f_in.readlines()

    with open(temp_path, "w", encoding="utf-8") as f_out:
        for line in lines:
            t = re.sub("model_path_for_replace", model_path, line)
            t = re.sub("model_name_for_replace", model_name, t)
            t = re.sub("rr_for_replace", str(request_rate), t)
            t = re.sub("test_type_for_replace", api_class, t)
            t = re.sub("test_abbr_for_replace", api_abbr, t)
            t = re.sub("ip_for_replace", host_ip, t)
            t = re.sub("port_for_replace", str(host_port), t)
            t = re.sub("url_for_replace", url, t)
            t = re.sub("outputlen_for_replace", str(output_len), t)
            t = re.sub("concurrency_for_replace", str(concurrency), t)
            t = re.sub("generation_kwargs_for_replace", generation_kwargs.expandtabs(4), t)
            f_out.write(t)

    # Symlink to AISBench config directory
    target_config_dir = os.path.join(
        work_path, "ais_bench/benchmark/configs/models/vllm_api"
    )
    # [argus-local] 上游只打一条 warning 然后照样 os.symlink 到一个不存在的目录，
    # 必然 FileNotFoundError 把整个 Runner 打挂。平台 Job 的根文件系统只读，
    # work_path 是运行期新建的空目录，这一层目录肯定还不存在 —— 直接建出来。
    if not os.path.isdir(target_config_dir):
        os.makedirs(target_config_dir, exist_ok=True)
        logger.info(f"Created AISBench model config dir: {target_config_dir}")

    symlink_force(
        temp_path,
        os.path.join(target_config_dir, "vllm_api_chat_temp.py"),
    )


# ---------------------------------------------------------------------------
# AISBench workspace preparation
# ---------------------------------------------------------------------------

def prepare_aisbench_dataset_dir(work_path: str) -> str:
    """Ensure the AISBench GSM8K dataset directory exists with train.jsonl."""
    dst_dir = os.path.join(work_path, "ais_bench/datasets/gsm8k")

    if not os.path.exists(dst_dir):
        os.makedirs(dst_dir, exist_ok=True)
        logger.info(f"Created dataset dir: {dst_dir}")

    train_file = os.path.join(dst_dir, "train.jsonl")
    if not os.path.exists(train_file):
        with open(train_file, "w", encoding="utf-8") as f:
            f.write("")
        logger.info(f"Created empty train.jsonl: {train_file}")

    return dst_dir


def link_dataset_to_aisbench(src_file: str, dst_dir: str) -> None:
    """Symlink the source dataset file as test.jsonl in the AISBench dataset dir."""
    dst_file = os.path.join(dst_dir, "test.jsonl")
    logger.info(f"Linking dataset: {src_file} → {dst_file}")
    symlink_force(src_file, dst_file)


# ---------------------------------------------------------------------------
# Argument validation
# ---------------------------------------------------------------------------

def validate_args(args: argparse.Namespace) -> None:
    """Validate variable-length parameter constraints."""
    if (args.length_mean is None) ^ (args.length_std is None):
        raise ValueError("length_mean and length_std must both be provided or both omitted")
    if (args.length_min is None) ^ (args.length_max is None):
        raise ValueError("length_min and length_max must both be provided or both omitted")
    if args.length_mean is not None and args.length_mean < 1:
        raise ValueError("length_mean must be >= 1")
    if args.length_std is not None and args.length_std < 0:
        raise ValueError("length_std must be >= 0")
    if args.length_min is not None and args.length_min < 1:
        raise ValueError("length_min must be >= 1")
    if args.length_max is not None and args.length_max < 1:
        raise ValueError("length_max must be >= 1")


# ---------------------------------------------------------------------------
# Single round execution (warmup → full → write results)
# ---------------------------------------------------------------------------

def run_single_round(args: argparse.Namespace, round_index: int) -> dict:
    """Execute a complete two-phase prefix test for one round configuration.

    Args:
        args: Merged argparse Namespace for this round.
        round_index: Round number (1-based), written into result rows.

    Returns:
        [argus-local] Dict describing the round outcome:
          {"ok": bool, "returncode": int, "reason": str}
        上游此函数返回 None 且失败只打 warning，main() 恒 return 0——
        ais_bench 崩了平台仍记 succeeded（§5.8 违规）。这里把结果回传给 main。
    """
    outcome = {"ok": True, "returncode": 0, "reason": ""}
    # Parse repeat_rate (handles both float and percentage string)
    repeat_rate = parse_prefix_ratio(args.repeat_rate)

    # Resolve pod_info
    pod_info = resolve_pod_info(args)
    collector = HitRateCollector(pod_info)

    logger.info("-" * 60)
    logger.info(f"[Round {round_index}] Configuration:")
    for key in ROUND_OVERRIDABLE_KEYS:
        logger.info(f"  {key}: {getattr(args, key)}")
    logger.info(f"  repeat_rate (parsed): {repeat_rate}")
    logger.info(f"  pod_info (resolved): {pod_info}")
    logger.info("-" * 60)

    # ---- Step 1: Generate or load dataset ----
    if args.dataset:
        if not os.path.exists(args.dataset):
            logger.error(f"Dataset file not found: {args.dataset}")
            # [argus-local] 退出码 2 = 输入/环境错误（§5.8），不是业务失败
            outcome.update(ok=False, returncode=2,
                           reason=f"dataset_not_found: {args.dataset}")
            return outcome
        src_file_data = args.dataset
        src_file_prefix = ""
        logger.info(f"Using provided dataset: {args.dataset}")
    else:
        if not os.path.exists(args.dataset_path):
            os.makedirs(args.dataset_path, exist_ok=True)
            logger.info(f"Created dataset directory: {args.dataset_path}")

        src_file_prefix, src_file_data = create_prefix_dataset(
            tokenizer_path=args.model_path,
            input_len=args.input_len,
            number=args.data_num,
            save_path=args.dataset_path,
            dp=args.dp,
            repeat_rate=repeat_rate,
            seed=args.seed,
            prefix_num=args.prefix_num,
            length_mean=args.length_mean,
            length_std=args.length_std,
            length_min=args.length_min,
            length_max=args.length_max,
        )
        logger.info(f"Prefix file: {src_file_prefix}")
        logger.info(f"Full dataset: {src_file_data}")

    # ---- Step 2: Prepare AISBench workspace ----
    dst_dir = prepare_aisbench_dataset_dir(args.work_path)

    # ---- Step 3: Generate AISBench command ----
    aisbench_cmd = generate_aisbench_command(
        args.summarizer, args.output_dir,
        num_warmups=getattr(args, "num_warmups", "0"),
        aisbench_cmd=getattr(args, "aisbench_cmd", "ais_bench"),
        extra_args=getattr(args, "aisbench_extra_args", ""),
    )
    logger.info(f"AISBench command: {aisbench_cmd}")

    # ======================================================================
    # Phase 1: Warmup prefix (concurrency=dp, output_len=1)
    # ======================================================================
    logger.info(f"[Round {round_index} Phase 1] Warmup prefix — "
                f"concurrency={args.concurrency}, output_len=1")

    modify_aisbench_api(
        model_path=args.model_path,
        model_name=args.model_name,
        host_ip=args.host_ip,
        host_port=args.host_port,
        url=args.url,
        concurrency=args.concurrency,
        output_len=1,
        request_rate=args.request_rate,
        test_type=args.test_type,
        enable_think=args.enable_think,
        work_path=args.work_path,
    )

    # Link prefix dataset
    if src_file_prefix:
        link_dataset_to_aisbench(src_file_prefix, dst_dir)

    # Snapshot before warmup
    warmup_before = collector.snapshot()

    # Execute warmup
    ret = _run_aisbench(aisbench_cmd)
    if ret != 0:
        # [argus-local] 上游只 warn 不返回，ais_bench 崩了照样 exit 0
        outcome.update(ok=False, returncode=1,
                       reason=f"aisbench_warmup_exit_{ret}")
        logger.error(f"AISBench warmup phase failed with exit code: {ret}")
    # [argus-local] 把执行结果挂到 args 上，供 build_result_row 写进产物
    args._aisbench_ok = outcome["ok"]
    args._aisbench_reason = outcome["reason"]

    # Snapshot after warmup
    warmup_after = collector.snapshot()

    # Compute warmup hit rate
    warmup_hit_rate = collector.compute_hit_rate(warmup_before, warmup_after)
    collector.print_hit_rate_table(warmup_hit_rate)

    # Parse warmup metrics and write to results
    warmup_perf, warmup_log_dir = parse_aisbench_log(
        "aisbench.log", str(args.request_rate), args.npu_num
    )
    archive_log("aisbench.log", warmup_log_dir)

    warmup_row = build_result_row(
        warmup_perf, warmup_hit_rate, args, phase="warmup", round_index=round_index
    )
    write_csv(warmup_row, args.result_csv)
    write_jsonl(warmup_row, args.result_jsonl)
    logger.info(f"[Round {round_index} Phase 1] Warmup complete")

    # ======================================================================
    # Phase 2: Full dataset test
    # ======================================================================
    logger.info(f"[Round {round_index} Phase 2] Full dataset test — "
                f"concurrency={args.concurrency}, output_len={args.output_len}")

    modify_aisbench_api(
        model_path=args.model_path,
        model_name=args.model_name,
        host_ip=args.host_ip,
        host_port=args.host_port,
        url=args.url,
        concurrency=args.concurrency,
        output_len=args.output_len,
        request_rate=args.request_rate,
        test_type=args.test_type,
        enable_think=args.enable_think,
        work_path=args.work_path,
    )

    # Link full dataset
    link_dataset_to_aisbench(src_file_data, dst_dir)

    # Snapshot before full test
    full_before = collector.snapshot()

    # Execute full test
    ret = _run_aisbench(aisbench_cmd)
    if ret != 0:
        # [argus-local] 同 warmup：失败必须回传，整轮判失败
        outcome.update(ok=False, returncode=1,
                       reason=f"aisbench_full_exit_{ret}")
        logger.error(f"AISBench full test phase failed with exit code: {ret}")
    args._aisbench_ok = outcome["ok"]
    args._aisbench_reason = outcome["reason"]

    # Snapshot after full test
    full_after = collector.snapshot()

    # Compute full test hit rate
    full_hit_rate = collector.compute_hit_rate(full_before, full_after)
    collector.print_hit_rate_table(full_hit_rate)

    # Parse full test metrics
    full_perf, full_log_dir = parse_aisbench_log(
        "aisbench.log", str(args.request_rate), args.npu_num
    )
    archive_log("aisbench.log", full_log_dir)

    # Build and write final result row
    full_row = build_result_row(
        full_perf, full_hit_rate, args, phase="full", round_index=round_index
    )
    write_csv(full_row, args.result_csv)
    write_jsonl(full_row, args.result_jsonl)

    logger.info(f"[Round {round_index} Phase 2] Full test complete")
    return outcome


# ---------------------------------------------------------------------------
# Main execution
# ---------------------------------------------------------------------------

def main() -> int:
    args = parse_arguments()
    validate_args(args)

    # Load rounds config (None = single-round mode)
    rounds = load_rounds(args.rounds)

    # Build round configs list
    if rounds is None:
        # Single-round mode: use base args as-is
        rounds_config = [{}]
    else:
        rounds_config = rounds

    # Log global configuration (shared across all rounds)
    logger.info("=" * 60)
    logger.info("Prefix Cache Performance Test")
    logger.info("=" * 60)
    logger.info("  Priority: CLI arguments > config.py > hardcoded defaults")
    logger.info(f"  Rounds: {len(rounds_config)}")
    logger.info("")
    logger.info("  Global config (shared across rounds):")
    for key, value in sorted(vars(args).items()):
        if key in ROUND_OVERRIDABLE_KEYS or key == "rounds" or key == "pod_info":
            continue  # shown per-round or separately
        logger.info(f"    {key}: {value}")
    logger.info(f"  pod_info (resolved): {resolve_pod_info(args)}")
    logger.info("")

    if rounds is not None:
        logger.info("  Per-round overrides:")
        for i, rc in enumerate(rounds_config):
            logger.info(f"    Round {i+1}: {rc}")
    else:
        logger.info("  Single-round mode (no --rounds specified)")
    logger.info("=" * 60)

    # Execute each round
    # [argus-local] 汇总各轮结果决定退出码（上游恒 return 0）：
    #   任一轮出现输入/环境错误 → 2（§5.8「参数错误或资源缺失」）
    #   任一轮 ais_bench 非零      → 1（§5.8「工具执行失败」）
    #   全部成功                  → 0
    # 失败轮次不终止后续轮次（与 Runner 的 on_failure: continue 语义一致：
    # 单轮抖动不该吞掉其余轮次已出的数）。
    outcomes = []
    exit_code = 0
    for i, overrides in enumerate(rounds_config):
        round_args = merge_round_args(args, overrides)
        outcome = run_single_round(round_args, round_index=i + 1)
        outcomes.append((i + 1, outcome))
        if not outcome.get("ok", True):
            code = int(outcome.get("returncode") or 1)
            # 2 优先于 1：环境/输入错误是更强的结论
            exit_code = 2 if (code == 2 or exit_code == 2) else 1
            logger.error(f"[Round {i+1}] FAILED: {outcome.get('reason', 'unknown')}")

    failed = [r for r, o in outcomes if not o.get("ok", True)]
    logger.info("=" * 60)
    if failed:
        logger.error(f"{len(failed)}/{len(rounds_config)} rounds failed: {failed}")
        logger.error(f"Results (partial) saved to: {args.result_csv} and {args.result_jsonl}")
    else:
        logger.info(f"All {len(rounds_config)} rounds complete")
        logger.info(f"Results saved to: {args.result_csv} and {args.result_jsonl}")
    logger.info("=" * 60)

    return exit_code


if __name__ == "__main__":
    sys.exit(main())
