#!/usr/bin/env python3
"""aisbench-perf 驱动：Argus 契约层 + perf 路径实现。

两条路径（`mode`）：
  perf   —— 通用 AISBench 性能测试（对齐 Jenkins TEST_TYPE=perf）
            对输入给的每个数据集跑
            `ais_bench --models <临时模型配置> --datasets <ds> --mode perf --summarizer default_perf`
  prefix —— UCM 前缀缓存命中率（对齐 K8s-Prefix-AISBench-Test）
            调 vendored 的 tool/prefix_bench.py，产出 prefix_bench_result.{csv,jsonl}

契约要点（design/ARCHITECTURE.md）：
  §5.3  输入三通道：--params-file > $AG_PARAMS_FILE > /workspace/input/params.jsonl
  §5.4.1 公共参数只走 AG_SERVED_URL / AG_SERVED_MODEL_NAME / AG_MODEL_PATH，不进输入文件
  §5.8  退出码：0 成功 / 1 业务失败 / 2 参数或输入错误
  §5.9  结果归一化到附录 A schema 2.0
  §12.4 凭据只走环境变量 ENDPOINT_API_KEY，不进 argv、不落盘

与旧平台（Jenkins）的三处关键差异：
  1. **不改镜像里的文件**：旧实现 `sed -i` 就地改 vllm_api_stream_chat.py，
     平台 ReadOnlyRootFilesystem 下不可行。这里每个数据集在产物目录下生成一份
     临时模型配置，用 `--config-dir` 交给 ais_bench，跑完留档可审计。
  2. **单数据集失败不吞整轮**：旧流水线任一数据集失败即整轮红。这里按
     `on_failure: continue` 逐个跑，失败记 notes，其余继续。
  3. **不做 Mongo 推送 / --merge-ds**：那是平台侧职责（D-74 产物三选一）。
"""

import argparse
import csv
import json
import os
import re
import shlex
import shutil
import signal
import subprocess
import sys
import threading
import time
from datetime import datetime, timezone
from urllib.parse import urlparse

import result_mapping

SCHEMA_VERSION = "2.0"
RUNNER_NAME = "aisbench-perf"

# ais_bench 的 API 模型类型：与旧平台一致，走 vLLM OpenAI 兼容流式接口
API_MODEL_TYPE = "vllm_api_stream_chat"

# ais_bench 可执行文件名（探版本号时用；参数里可用 aisbench_cmd 覆盖）
DEFAULT_AISBENCH_CMD = "ais_bench"

UNIT_SCORE = "score"
UNIT_MS = "ms"
UNIT_TOKENS_PER_SECOND = "tok/s"
UNIT_REQUESTS_PER_SECOND = "req/s"

DEFAULT_PARAMS_PATH = "/workspace/input/params.jsonl"

# 平台码表（server/internal/domain/codes.go 附录 D）里存在的码。
# 自造的码会被平台静默降级成 RUNNER_NONZERO_EXIT，丢掉区分信息，所以只用这些。
# 与 aisbench-acc 保持同一组常量，便于两个 Runner 对照排查。
CODE_VALIDATION_ERROR = "VALIDATION_ERROR"
CODE_RUNNER_TIMEOUT = "RUNNER_TIMEOUT"
CODE_RUNNER_NONZERO_EXIT = "RUNNER_NONZERO_EXIT"
CODE_RUNNER_ERROR = "RUNNER_ERROR"
CODE_RESULT_MISSING = "RESULT_MISSING"


# ---------------------------------------------------------------- 通用小工具

def now_rfc3339() -> str:
    return datetime.now(timezone.utc).astimezone().isoformat(timespec="seconds")


def log(message: str) -> None:
    sys.stderr.write("[aisbench-perf] %s\n" % message)
    sys.stderr.flush()


def as_text(value, default: str = "") -> str:
    if value is None:
        return default
    return str(value).strip()


def as_int(value, default: int = 0) -> int:
    try:
        if value is None or str(value).strip() == "":
            return default
        return int(float(str(value).strip()))
    except (TypeError, ValueError):
        return default


def as_float(value, default: float = 0.0) -> float:
    try:
        if value is None or str(value).strip() == "":
            return default
        return float(str(value).strip())
    except (TypeError, ValueError):
        return default


def as_bool(value, default: bool = False) -> bool:
    if isinstance(value, bool):
        return value
    if value is None:
        return default
    return str(value).strip().lower() in ("1", "true", "yes", "on")


class ParamError(Exception):
    """输入/参数错误 → 退出码 2（§5.8）。"""

    def __init__(self, message: str, detail: str = ""):
        super().__init__(message)
        self.message = message
        self.detail = detail


# ---------------------------------------------------------------- 被测地址

class Target:
    """把 AG_SERVED_URL 归一化成两种取用形式。

    两种形式都要给，原因是硬约束不能绕：
      - ais_bench / prefix_bench 的模型配置里 url 与 host/port 是两个独立字段；
      - 上游 prefix_bench 额外要求 host_ip 是**合法 IPv4/IPv6**（Docker 里
        host.docker.internal 会被 AISBench 校验拒掉，上游 FAQ #4），所以
        「URL 直连 + 合法 host_ip 占位」这种组合必须支持。
    """

    def __init__(self, raw: str = ""):
        self.raw = as_text(raw)
        self.scheme = ""
        self.host = ""
        self.port = 0
        self.url = ""
        self._parse(self.raw)

    def _parse(self, raw: str) -> None:
        if not raw:
            return
        text = raw.strip().rstrip("/")
        if "://" not in text:
            text = "http://" + text
        parsed = urlparse(text)
        self.scheme = parsed.scheme or "http"
        self.host = parsed.hostname or ""
        self.port = parsed.port or (443 if self.scheme == "https" else 80)
        path = parsed.path or ""
        if path.endswith("/v1"):
            path = path[:-3]
        self.url = "%s://%s:%d%s" % (self.scheme, self.host, self.port, path.rstrip("/"))

    def is_usable(self) -> bool:
        return bool(self.host)

    def is_ip(self) -> bool:
        """上游 prefix_bench 要求 host_ip 是字面量 IP（合法 IPv4/IPv6）。"""
        if not self.host:
            return False
        if re.fullmatch(r"\d{1,3}(\.\d{1,3}){3}", self.host):
            return True
        return ":" in self.host

    def host_for_config(self) -> str:
        """URL 是主机名时，host_ip 字段要用回环地址占位（上游 FAQ #4）。"""
        return self.host if self.is_ip() else "127.0.0.1"

    def describe(self) -> dict:
        """渲染成 workload.target 用的对象（附录 A：workload 是 object）。

        返回 dict 而不是字符串：早先返回 self.raw（一个字符串），
        result.json 里写出来是 ``"target": ""``，前端拿不到 host/port/mode。
        与 aisbench-acc 保持同一结构。
        """
        return {
            "endpoint": self.url or self.raw or "",
            "mode": "url" if self.url else ("host_ip:host_port" if self.raw else ""),
            "host": self.host or "",
            "port": int(self.port or 0),
        }

    def text(self) -> str:
        """人读的一行描述：给日志用（describe() 已是结构化的，不能再直接拼进日志）。"""
        target = self.describe()
        if not target["endpoint"]:
            return "(未提供)"
        if target["mode"] == "url":
            return target["endpoint"]
        return "%s:%d" % (target["host"], target["port"])


# ---------------------------------------------------------------- 输入三通道

def read_params(path: str) -> list:
    """读 JSONL 参数文件，返回对象列表。空文件合法（§5.3）。"""
    rows = []
    if not path or not os.path.exists(path):
        return rows
    with open(path, "r", encoding="utf-8") as handle:
        for lineno, line in enumerate(handle, 1):
            line = line.strip()
            if not line:
                continue
            try:
                obj = json.loads(line)
            except json.JSONDecodeError as exc:
                raise ParamError("参数文件第 %d 行不是合法 JSON：%s" % (lineno, exc))
            if not isinstance(obj, dict):
                raise ParamError("参数文件第 %d 行不是 JSON 对象" % lineno)
            rows.append(obj)
    return rows


def resolve_params_file(cli_value: str) -> str:
    """§5.3 三通道优先级：--params-file > $AG_PARAMS_FILE > 约定路径。"""
    if cli_value:
        if not os.path.exists(cli_value):
            raise ParamError("--params-file 指向的文件不存在：%s" % cli_value)
        return cli_value
    env_path = as_text(os.environ.get("AG_PARAMS_FILE"))
    if env_path:
        if not os.path.exists(env_path):
            raise ParamError("AG_PARAMS_FILE 指向的文件不存在：%s" % env_path)
        return env_path
    if os.path.exists(DEFAULT_PARAMS_PATH):
        return DEFAULT_PARAMS_PATH
    return ""


DEFAULTS = {
    "mode": "perf",
    # ---- perf ----
    "datasets": [],
    # 默认跟随 chart 的统一共享挂载（dataset 卷 → /data）；#298：/benchmark 是镜像内空目录。
    "datasets_dir": "/data/aisbench_configs/datasets",
    # 空表示按 datasets_dir 推导（见 infer_datasets_root）
    "datasets_root": "",
    "max_out_len": 1024,
    "batch_size": 64,
    "num_prompts": 0,
    "num_warmups": 0,
    "request_rate": 0,
    "temperature": 0.01,
    "ignore_eos": False,
    "summarizer": "default_perf",
    # ---- prefix ----
    "rounds": [],
    "npu_num": 1,
    "pods": [],
    "work_path": "",
    "run_timeout": 0,
    # ---- 共用 ----
    "aisbench_cmd": "ais_bench",
    "aisbench_extra_args": "",
    "no_stream": False,
}


def normalize_params(rows: list, defaults: dict) -> dict:
    """取最后一行覆盖缺省值（JSONL 单行是常态；多行 = 后行覆盖，与旧平台一致）。"""
    cfg = dict(defaults)
    if rows:
        merged = {}
        for row in rows:
            merged.update(row)
        cfg.update(merged)

    datasets = cfg.get("datasets")
    if isinstance(datasets, str):
        datasets = [s for s in re.split(r"[,\s]+", datasets) if s]
    if not isinstance(datasets, list):
        raise ParamError("datasets 必须是字符串数组")
    cleaned, seen = [], set()
    for item in datasets:
        name = as_text(item)
        if not name:
            continue
        if name in seen:
            log("datasets 重复项已去重：%s" % name)
            continue
        seen.add(name)
        cleaned.append(name)
    cfg["datasets"] = cleaned

    rounds = cfg.get("rounds")
    if isinstance(rounds, str):
        try:
            rounds = json.loads(rounds)
        except json.JSONDecodeError as exc:
            raise ParamError("rounds 不是合法 JSON：%s" % exc)
    if isinstance(rounds, dict):
        rounds = [rounds]
    if not isinstance(rounds, list):
        raise ParamError("rounds 必须是对象数组")
    for index, item in enumerate(rounds, 1):
        if not isinstance(item, dict):
            raise ParamError("rounds 第 %d 项不是对象" % index)
    cfg["rounds"] = rounds

    pods = cfg.get("pods")
    if isinstance(pods, str):
        pods = [p for p in re.split(r"[,\s]+", pods) if p]
    if not isinstance(pods, list):
        raise ParamError("pods 必须是字符串数组")
    cfg["pods"] = [as_text(p) for p in pods if as_text(p)]

    mode = as_text(cfg.get("mode"), "perf").lower()
    if mode not in ("perf", "prefix"):
        raise ParamError("mode 只能是 perf 或 prefix，收到：%s" % mode)
    cfg["mode"] = mode

    cfg["max_out_len"] = as_int(cfg.get("max_out_len"), 1024)
    cfg["batch_size"] = as_int(cfg.get("batch_size"), 64)
    cfg["num_prompts"] = as_int(cfg.get("num_prompts"), 0)
    cfg["num_warmups"] = as_int(cfg.get("num_warmups"), 0)
    cfg["request_rate"] = as_float(cfg.get("request_rate"), 0.0)
    cfg["temperature"] = as_float(cfg.get("temperature"), 0.01)
    cfg["ignore_eos"] = as_bool(cfg.get("ignore_eos"), False)
    cfg["npu_num"] = as_int(cfg.get("npu_num"), 1)
    cfg["run_timeout"] = as_int(cfg.get("run_timeout"), 0)
    cfg["no_stream"] = as_bool(cfg.get("no_stream"), False)

    if cfg["max_out_len"] <= 0:
        raise ParamError("max_out_len 必须为正整数")
    if cfg["batch_size"] <= 0:
        raise ParamError("batch_size 必须为正整数")
    if cfg["npu_num"] <= 0:
        raise ParamError("npu_num 必须为正整数")

    summarizer = as_text(cfg.get("summarizer"), "default_perf")
    if summarizer not in ("default_perf", "stable_stage"):
        raise ParamError("summarizer 只能是 default_perf 或 stable_stage")
    cfg["summarizer"] = summarizer

    if mode == "perf" and not cfg["datasets"]:
        raise ParamError("mode=perf 时 datasets 不能为空（至少给一个 ais_bench 数据集配置名）")
    if mode == "prefix" and not cfg["rounds"]:
        raise ParamError(
            "mode=prefix 时 rounds 不能为空（至少给一组 "
            "{input_len,output_len,data_num,concurrency,...}）")

    return cfg


# ---------------------------------------------------------------- 目录预检

def check_writable_dir(path: str, label: str) -> None:
    try:
        os.makedirs(path, exist_ok=True)
    except OSError as exc:
        raise ParamError("%s 无法创建：%s（%s）" % (label, path, exc))
    probe = os.path.join(path, ".write-probe")
    try:
        with open(probe, "w", encoding="utf-8") as handle:
            handle.write("ok")
        os.remove(probe)
    except OSError as exc:
        raise ParamError("%s 不可写：%s（%s）" % (label, path, exc))


def check_datasets_dir(datasets_dir: str, datasets: list) -> None:
    """预检数据集配置目录：缺了要在烧掉一次权重加载之前报错。"""
    if not os.path.isdir(datasets_dir):
        raise ParamError(
            "数据集配置目录不存在：%s（chart 默认把 dataset 卷挂到 /data，配置通常在 "
            "/data/aisbench_configs/datasets；/benchmark 是镜像内空目录，仅旧平台布局才用。"
            "挂载点不同时在输入里指定 datasets_dir，见 runner.yaml）" % datasets_dir)
    available = set()
    for root, _dirs, files in os.walk(datasets_dir):
        for name in files:
            if name.endswith(".py"):
                available.add(name[:-3])
    if not available:
        raise ParamError(
            "数据集配置目录里没有任何 *.py：%s（确认挂载的是配置目录 aisbench_configs/datasets，"
            "不是数据目录 ais_bench/datasets）" % datasets_dir)
    missing = [d for d in datasets if d not in available]
    if missing:
        # 裸名（gsm8k）-> 配置名（gsm8k_gen_0_shot_cot_str）是最常见的错误。
        hints = []
        for name in missing:
            candidates = sorted(c for c in available if c.startswith(name + "_"))[:3]
            hints.append("%s（配置名可能是 %s）" % (name, ", ".join(candidates))
                         if candidates else name)
        raise ParamError(
            "以下数据集配置不存在：%s。数据集名必须写**配置名**（<datasets_dir> 下 "
            "**/<名字>.py），不是数据集目录名；裸名会报 UTILS-MATCH-001。目录里可用的有：%s …"
            % ("; ".join(hints), ", ".join(sorted(available)[:8])))


def check_datasets_root(datasets_root: str) -> None:
    """提示 datasets_root 推导可能不匹配真实数据布局（#298）。

    ais_bench 会在 root 后拼 ``ais_bench/datasets``；配置目录与数据目录不同父时，
    自动推导可能落到 ``<config-parent>/ais_bench/datasets``。这里不拦（部分配置写绝对
    路径，仍可能跑通），只把候选根目录打出来，避免用户对着 "Dataset path ... is not
    exist" 猜。
    """
    if not datasets_root:
        return
    if os.path.isdir(os.path.join(datasets_root, "ais_bench", "datasets")):
        return
    candidates = []
    for cand in ("/data", "/benchmark", os.path.dirname(datasets_root.rstrip("/"))):
        if cand and cand not in candidates and os.path.isdir(os.path.join(cand, "ais_bench", "datasets")):
            candidates.append(cand)
    suffix = "；可用的候选：%s" % ", ".join(candidates) if candidates else ""
    print("[aisbench-perf] 警告：datasets_root=%s 下没有 ais_bench/datasets，"
          "ais_bench 可能报 Dataset path is not exist%s" % (datasets_root, suffix),
          file=sys.stderr, flush=True)


def check_perf_datasets(datasets_dir: str, datasets: list) -> None:
    """perf 模式专用：提醒用 ``*_perf`` 数据集，否则会白跑到平台超时。

    实测（ais_bench 3.1.20260630）：拿 ``gsm8k_gen_0_shot_cot_str``（**精度**配置）
    配 ``default_perf`` 汇总器跑 perf 模式，进程会停在
    ``Monitoring tasks progress: 0%`` 一路不动，直到平台 RUNNER_TIMEOUT（默认 7200s）
    才被杀 —— 用户等两小时只拿到一条超时，且**没有任何 result.json**。
    精度配置里没有 max_out_len / ignore_eos 这些性能参数，default_perf 拿不到可算的
    token 数，就是这么个表现。

    所以这里提前拦。**只拦「有 _perf 同名变体」的情况**：那种一定是用错了；
    没有同名变体的（数据集本身就不带 perf 版）放行，免得误伤。
    """
    if not os.path.isdir(datasets_dir):
        return
    available = set()
    for root, _dirs, files in os.walk(datasets_dir):
        for name in files:
            if name.endswith(".py"):
                available.add(name[:-3])
    wrong = []
    for ds in datasets:
        if ds.endswith("_perf"):
            continue
        if (ds + "_perf") in available:
            wrong.append(ds)
    if wrong:
        pairs = ", ".join(d + " → " + d + "_perf" for d in wrong)
        raise ParamError(
            "perf 模式需要用性能版数据集（带 _perf 后缀）：" + pairs + "。"
            "不带 _perf 的是精度配置，缺 max_out_len/ignore_eos 等性能参数，"
            "会一直卡在 0% 直到平台超时且不产出结果。"
            "若确实要测精度请用 aisbench-acc。")


# ---------------------------------------------------------------- 模型配置生成

_TEMPLATE = '''# 由 aisbench-perf 运行期生成（Runner 只读根文件系统，不改镜像内文件）
# 注意：不要写 request_type —— VLLMCustomAPIChat 的 __init__ 没有这个形参，
# 传了会在 build_from_cfg 时抛
#   TypeError: VLLMCustomAPIChat.__init__() got an unexpected keyword argument 'request_type'
# （实测 ais_bench 3.1.20260630）。是否走 chat 由类本身决定。
from ais_bench.benchmark.models import {api_class}
from ais_bench.benchmark.utils.model_postprocessors import extract_non_reasoning_content

models = [
    dict(
        attr="service",
        type={api_class},
        abbr="{abbr}",
        path="{model_path}",
        model="{model_name}",
        host_ip="{host_ip}",
        host_port={host_port},
        url="{url}",
        max_out_len={max_out_len},
        batch_size={batch_size},
        request_rate={request_rate},
        retry=2,
        api_key=__import__("os").environ.get("ENDPOINT_API_KEY", ""),
        trust_remote_code=False,
        generation_kwargs=dict(
            temperature={temperature},
            ignore_eos={ignore_eos},
        ),
        pred_postprocessor=dict(type=extract_non_reasoning_content),
    )
]
'''


def render_model_config(cfg: dict, target: Target) -> str:
    return _TEMPLATE.format(
        api_class="VLLMCustomAPIChatStream",
        abbr="vllm-api-stream-chat",
        model_path=_py_str(cfg["model_path"]),
        model_name=_py_str(cfg["model_name"]),
        host_ip=_py_str(target.host_for_config()),
        host_port=target.port or 8000,
        url=_py_str(target.url),
        max_out_len=cfg["max_out_len"],
        batch_size=cfg["batch_size"],
        request_rate=cfg["request_rate"],
        temperature=cfg["temperature"],
        ignore_eos=bool(cfg["ignore_eos"]),
    )


def _py_str(value: str) -> str:
    """放进 Python 模板的字符串字面量：转义反斜杠与双引号。"""
    return str(value).replace("\\", "\\\\").replace('"', '\\"')


def write_model_config(config_dir: str, index: int, dataset: str, text: str) -> str:
    """把模型配置落到 `<config_dir>/models/<API_MODEL_TYPE>.py`。

    **文件名必须等于 `--models` 的实参**（这里就是 `vllm_api_stream_chat`）。
    ais_bench 的 `config_manager._load_models_config` 用
    `match_cfg_file([<config_dir>/models, <包内>/configs/models], [model_arg])`
    按**文件名**找配置：自定义目录里没有同名文件时，它会落到包自带的
    `vllm_api/vllm_api_stream_chat.py`，也就是 host_ip=localhost、host_port=8080
    ——压测会打到不存在的服务上。实测（集群 ais_bench 3.1.20260630）目录里只有
    `ds01_*.py` 时 match 直接抛 FileMatchError。

    这样做的副作用是**同一目录只能放一份配置**：调用方已保证每个数据集各用一个
    独立的 `config_dir`（`perf_out/ds%02d_*/models`），因此不会互相覆盖；
    若将来改成共用目录，需要先按数据集拆目录。
    """
    models_dir = os.path.join(config_dir, "models")
    os.makedirs(models_dir, exist_ok=True)
    path = os.path.join(models_dir, API_MODEL_TYPE + ".py")
    with open(path, "w", encoding="utf-8") as handle:
        handle.write(text)
    return path


# ---------------------------------------------------------------- 执行

def infer_datasets_root(datasets_dir: str) -> str:
    """从数据集**配置**目录推导 ``AIS_BENCH_DATASETS_CACHE``（与 aisbench-acc 同一套规则）。

    ais_bench 的 ``get_data_path`` 把配置里的相对路径 ``ais_bench/datasets/<名字>``
    直接拼在这个根后面，所以根里**不能**再含这两段：

    * ``/benchmark/ais_bench/datasets``         -> ``/benchmark``
    * ``/data/ais_bench/datasets``              -> ``/data``
    * ``/data/aisbench_configs/datasets``       -> ``/data``（#298：配置与数据不同父）
    * 其它布局                                  -> 上一级

    漏设的后果是 ``FileExistsError: Dataset path: .../site-packages/.../ais_bench/
    datasets/gsm8k is not exist``——perf 路径原先只有 prefix 分支设了这个变量，
    perf 分支完全没设，实测必挂。
    """
    norm = datasets_dir.rstrip("/")
    for suffix in ("/ais_bench/datasets", "ais_bench/datasets"):
        if norm.endswith(suffix):
            root = norm[: -len(suffix)]
            return root or "/"
    # chart 默认布局：配置在 <PVC>/aisbench_configs/datasets，数据在 <PVC>/ais_bench/datasets。
    if norm.endswith("/aisbench_configs/datasets"):
        root = norm[: -len("/aisbench_configs/datasets")]
        return root or "/"
    parent = os.path.dirname(norm)
    return parent or "/"


# 数据集配置里相对路径的固定前缀：``path='ais_bench/datasets/<名字>'``。
# ais_bench 的 get_data_path 会把它整个拼在 AIS_BENCH_DATASETS_CACHE 后面，Runner 改不了。
_DATA_PATH_PREFIX = "ais_bench/datasets"


def _has_payload(path: str) -> bool:
    """路径处是否**真有数据集内容**。

    区分「目录存在」和「有数据」很关键：某些部署里
    ``<root>/ais_bench/datasets/<名字>`` 只有配置文件（或干脆是空目录），
    真实数据在旁边 ``<root>/<名字>``。只看 ``os.path.exists`` 会误判成已就绪，
    然后 ais_bench 在读数据时抛 ``FileNotFoundError: .../train.jsonl``。
    """
    if os.path.isfile(path):
        return not path.endswith((".py", ".md", ".txt"))
    if not os.path.isdir(path):
        return False
    try:
        for name in os.listdir(path):
            full = os.path.join(path, name)
            if os.path.isfile(full) and not name.endswith((".py", ".md", ".txt")):
                return True
            if os.path.isdir(full) and name != "__pycache__":
                return True
    except OSError:
        return False
    return False


def data_subpath_for(datasets_dir: str, dataset: str) -> str:
    """读出数据集配置里声明的相对数据路径（如 ``ais_bench/datasets/gsm8k``）。

    **配置名不等于数据目录名**：``gsm8k_gen_0_shot_cot_str_perf`` 对应的数据目录是
    ``gsm8k``，靠名字推不出来，只能读配置里的 ``path=``。读不到时退回
    ``<前缀>/<配置名>``，与 ais_bench 自身默认行为一致。
    """
    target = dataset + ".py"
    for root, _dirs, files in os.walk(datasets_dir):
        if target not in files:
            continue
        try:
            with open(os.path.join(root, target), "r", encoding="utf-8", errors="replace") as fh:
                text = fh.read()
        except OSError:
            break
        hit = re.search(r"path\s*=\s*['\"]([^'\"]+)['\"]", text)
        if hit:
            return hit.group(1)
        break
    return os.path.join(_DATA_PATH_PREFIX, dataset)


def _payload_candidates(root: str, rel: str) -> list:
    """给定 cache 根与配置声明的相对路径，列出该数据集真实数据可能出现的位置。"""
    out = [os.path.join(root, rel)]
    tail = rel
    for prefix in (_DATA_PATH_PREFIX + "/", _DATA_PATH_PREFIX):
        if tail.startswith(prefix):
            tail = tail[len(prefix):]
            break
    for cand in (os.path.join(root, tail), os.path.join(root, os.path.basename(tail))):
        if cand not in out:
            out.append(cand)
    return out


def resolve_datasets_root(datasets_dir: str, datasets: list, explicit: str = "") -> str:
    """确定 ``AIS_BENCH_DATASETS_CACHE``：先按推导值，数据不在位时再找平铺布局。

    正常情况下 ``infer_datasets_root`` 的推导就是对的（含 #298 的 chart 布局），
    这里**优先尊重它**。只有推导根下确实没有数据、而别的候选根能找到时，才重新挑根。
    都找不到就返回推导值，让 ais_bench 报出可解释的路径。
    """
    if explicit:
        return explicit

    inferred = infer_datasets_root(datasets_dir)
    if not datasets:
        return inferred

    subpaths = [data_subpath_for(datasets_dir, ds) for ds in datasets]

    def covered(root: str) -> bool:
        return all(
            any(_has_payload(c) for c in _payload_candidates(root, sp))
            for sp in subpaths
        )

    if covered(inferred):
        return inferred

    candidates = []
    for cand in (os.path.dirname(inferred.rstrip("/")) or "/", "/data", "/benchmark"):
        if cand and cand not in candidates and cand != inferred:
            candidates.append(cand)
    for cand in candidates:
        if covered(cand):
            return cand
    return inferred


def build_dataset_cache(output_dir: str, datasets_root: str, datasets: list,
                        config_datasets_dir: str = "") -> str:
    """让 ``<root>/ais_bench/datasets/<path>`` 指向真实数据，返回最终 cache 根。

    只为「平铺布局」补一层：数据在 ``<root>/gsm8k``，配置要 ``ais_bench/datasets/gsm8k``。
    源目录通常对容器只读，所以映射建在可写输出目录 ``<output_dir>/.datasets`` 下。
    已经对得上的布局原样返回，不产生任何链接、不写任何东西。
    """
    if not datasets:
        return datasets_root

    plan = []
    for ds in datasets:
        rel = data_subpath_for(config_datasets_dir, ds)
        if _has_payload(os.path.join(datasets_root, rel)):
            continue
        real = ""
        for cand in _payload_candidates(datasets_root, rel):
            if _has_payload(cand):
                real = cand
                break
        if not real:
            continue
        plan.append((rel, real))
    if not plan:
        return datasets_root

    staging = os.path.join(output_dir, ".datasets")
    try:
        for rel, real in plan:
            dest = os.path.join(staging, rel)
            parent = os.path.dirname(dest)
            if parent:
                os.makedirs(parent, exist_ok=True)
            if os.path.islink(dest) or (os.path.exists(dest) and not os.path.isdir(dest)):
                os.unlink(dest)
            elif os.path.isdir(dest):
                continue
            os.symlink(real, dest)
            print("[aisbench-perf] 数据集映射：%s -> %s" % (rel, real))
    except OSError as exc:
        # 映射只是让 ais_bench 找到平铺数据，失败不该让整次任务失败；但要留痕，
        # 否则用户只看到 Dataset path is not exist 而不知道根因。
        print("[aisbench-perf] 警告：数据集路径映射失败（%s）；退回 datasets_root=%s"
              % (exc, datasets_root), file=sys.stderr)
        return datasets_root
    return staging


def aisbench_env(cfg: dict) -> dict:
    """给 ais_bench 子进程的环境：数据集根 + 绕过宿主机代理。

    代理必须清干净：实测（flash-cluster 2026-12）宿主机注入
    ``http_proxy=http://...@172.19.152.237:8080``，而 ``no_proxy`` 只含 localhost，
    不含被测服务 IP——请求会被代理劫持成登录页（返回 HTML，而不是 /v1/models 的 JSON）。
    所以既要 unset 全部代理变量（含容易漏掉的 ``all_proxy``），
    也要把目标主机追加进 ``no_proxy`` 兜底。
    """
    env = dict(os.environ)
    root = cfg.get("datasets_root") or infer_datasets_root(cfg["datasets_dir"])
    if root:
        env["AIS_BENCH_DATASETS_CACHE"] = root
    for key in ("http_proxy", "https_proxy", "all_proxy",
                "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"):
        env.pop(key, None)
    host = str(cfg.get("_target_host") or "")
    if host:
        for key in ("no_proxy", "NO_PROXY"):
            existing = env.get(key, "")
            if host not in [h.strip() for h in existing.split(",")]:
                env[key] = (existing + "," + host).lstrip(",")
    return env


def run_with_timeout(cmd: list, log_path: str, timeout: int, stream: bool,
                     env: dict = None) -> tuple:
    """跑一条命令，返回 (returncode, timed_out)。日志同时落盘（始终）与打屏（stream）。"""
    started = time.time()
    try:
        proc = subprocess.Popen(
            cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
            bufsize=0,
            start_new_session=True,
            env=env,
        )
    except FileNotFoundError as exc:
        with open(log_path, "a", encoding="utf-8") as handle:
            handle.write("命令不存在：%s（%s）\n" % (cmd[0], exc))
        return 127, False
    except OSError as exc:
        with open(log_path, "a", encoding="utf-8") as handle:
            handle.write("命令无法启动：%s（%s）\n" % (cmd[0], exc))
        return 126, False

    timed_out = False
    with open(log_path, "a", encoding="utf-8") as handle:
        handle.write("\n$ %s\n" % " ".join(shlex.quote(c) for c in cmd))
        handle.flush()
        try:
            timed_out = _pump_until_exit(proc, handle, started, timeout, stream)
        except KeyboardInterrupt:
            _terminate_group(proc)
            raise
        finally:
            if proc.stdout:
                proc.stdout.close()
            proc.wait()
        if timed_out:
            handle.write("\n[aisbench-perf] 超时 %ss，已终止进程组\n" % timeout)
    return proc.returncode, timed_out


def _pump_until_exit(proc, handle, started: float, timeout: float, stream: bool) -> bool:
    """把子进程输出搬到日志里，直到它退出或超时。返回是否超时。

    **不要用 ``for line in proc.stdout``** —— 这个写法会阻塞在 readline 上直到子进程
    产出一行，期间循环体里的超时判断根本不执行。ais_bench 在长压测里可以几分钟一行都
    不输出，于是 `run_timeout` 形同虚设（实测 run_timeout=2、桩睡 30s 时整跑 32s 才结束）。

    实现：后台线程按块读管道，主线程只按 deadline 等；无论子进程静默多久，到点即终止
    整个进程组。用线程而不是 select，是因为 **Windows 的 select 不支持管道**
    （WinError 10093），而本地冒烟就跑在 Windows 上——那种写法在 Linux 容器里没事，
    本地却会静默走错分支。线程方案在两边一致。
    """
    deadline = started + timeout if timeout > 0 else None

    def _emit(text: str) -> None:
        # 统一换行：Windows 上子进程管道给出的是 \r\n，而 handle 是文本模式
        # （newline=None 会把 \r 也当换行）——直接写会每行多出一个空行，
        # 日志体积翻倍、可读性也差。Linux 容器里本来是 \n，归一化对它是恒等变换。
        if os.linesep != "\n":
            text = text.replace("\r\n", "\n")
        handle.write(text)
        handle.flush()
        if stream:
            # 打屏要清理控制字符：ais_bench/tqdm 用 \r 原地刷新进度条，
            # 平台日志框按行渲染，\r 会让 `0%|…\r…100%|…` 糊成一长串乱码。
            # 日志文件仍保留原文（上面已写）。
            text = re.sub(r"\x1b\[[0-9;]*[A-Za-z]", "", text)  # ANSI 颜色
            for piece in text.split("\r"):
                if piece.strip():
                    sys.stdout.write(piece.rstrip() + "\n")
            sys.stdout.flush()

    fd = proc.stdout.fileno()

    def _reader() -> None:
        try:
            while True:
                chunk = os.read(fd, 65536)
                if not chunk:
                    break
                _emit(chunk.decode("utf-8", errors="replace"))
        except (OSError, ValueError):
            # 管道被关闭（进程已被杀）：正常退出
            pass

    reader = threading.Thread(target=_reader, name="pump-reader", daemon=True)
    reader.start()

    timed_out = False
    try:
        # 主线程只等：进程退出 或 deadline 到点
        remaining = None if deadline is None else max(0.0, deadline - time.time())
        try:
            proc.wait(timeout=remaining)
        except subprocess.TimeoutExpired:
            timed_out = True
            _terminate_group(proc)
    finally:
        # 给读线程一点时间把残留输出刷完；进程已退出/已杀，管道会 EOF
        reader.join(timeout=5)
    return timed_out


def _terminate_group(proc) -> None:
    """尽力终止**整棵进程树**（ais_bench 会再起子进程，只杀父进程会留孤儿）。

    POSIX：进程组是 start_new_session=True 建的，killpg 一刀切。
    Windows：没有 killpg / 进程组，用 taskkill /T 递归杀树。

    上一版写成 `except Exception: proc.terminate()`，Windows 上 `os.killpg` 直接
    AttributeError 被吞掉，退化成只杀父进程——孙进程（真正的 ais_bench）继续睡满
    30s，表现为「超时打了日志、进程却还在跑」。
    """
    if os.name == "posix":
        try:
            os.killpg(os.getpgid(proc.pid), signal.SIGTERM)
        except OSError:
            proc.terminate()
    else:
        # Windows: /T 连子孙一起杀，/F 强制；进程已退出时 taskkill 会报错，忽略即可
        subprocess.call(["taskkill", "/F", "/T", "/PID", str(proc.pid)],
                        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        if proc.poll() is None:
            proc.terminate()
    try:
        proc.wait(timeout=10)
        return
    except subprocess.TimeoutExpired:
        pass
    # 兜底：强杀
    if os.name == "posix":
        try:
            os.killpg(os.getpgid(proc.pid), signal.SIGKILL)
        except OSError:
            proc.kill()
    else:
        proc.kill()
    try:
        proc.wait(timeout=5)
    except subprocess.TimeoutExpired:
        log("警告：进程 %s 强杀后仍未退出" % proc.pid)


def build_command(cfg: dict, dataset: str, config_dir: str, work_dir: str) -> list:
    """拼 ais_bench 命令（对齐旧平台 perf 分支）。"""
    cmd = shlex.split(cfg["aisbench_cmd"])
    cmd += ["--models", API_MODEL_TYPE, "--datasets", dataset]
    cmd += ["--summarizer", cfg["summarizer"], "--mode", "perf"]
    # 旧平台固定传 --num-warmups 0；给负数即可完全不传（上游 FAQ #3）
    if cfg["num_warmups"] >= 0:
        cmd += ["--num-warmups", str(cfg["num_warmups"])]
    if cfg["num_prompts"] > 0:
        cmd += ["--num-prompts", str(cfg["num_prompts"])]
    cmd += ["--config-dir", config_dir]
    cmd += ["--work-dir", work_dir]
    if cfg["aisbench_extra_args"]:
        cmd += shlex.split(cfg["aisbench_extra_args"])
    return cmd


# ---------------------------------------------------------------- 指标解析

def normalize_row_label(text: str) -> str:
    """表格行名归一化：只留字母与数字。

    注意**不能只留字母**：`E2EL` 里的 `2` 是名字的一部分，剥掉后变成 `EEL`，
    与映射表里的 `e2el` 永远对不上——真 ais_bench 的 E2E 延迟会静默丢失
    （本仓库踩过，见 tests/test_mapping.py::test_parses_e2el）。
    """
    return re.sub(r"[^a-z0-9]", "", (text or "").lower())


# ais_bench perf 汇总表行名 → (平台指标名, 单位)
_PERF_ROW_MAP = [
    ("e2el", "e2e_latency", UNIT_MS),
    ("ttft", "ttft", UNIT_MS),
    ("tpot", "tpot", UNIT_MS),
    ("itl", "inter_token_latency", UNIT_MS),
    ("outputtokenthroughput", "output_throughput", UNIT_TOKENS_PER_SECOND),
    ("inputtokenthroughput", "input_throughput", UNIT_TOKENS_PER_SECOND),
    ("totaltokenthroughput", "total_throughput", UNIT_TOKENS_PER_SECOND),
    ("requestthroughput", "request_throughput", UNIT_REQUESTS_PER_SECOND),
]

_STAT_MAP = {
    "average": "mean", "avg": "mean", "mean": "mean",
    "min": "min", "max": "max",
    "p50": "p50", "p90": "p90", "p95": "p95", "p99": "p99",
    "median": "p50",
}


def _coerce_number(text: str):
    text = (text or "").strip()
    if not text or text in ("-", "N/A", "nan", "None"):
        return None
    match = re.search(r"-?\d+(?:\.\d+)?", text.replace(",", ""))
    if not match:
        return None
    try:
        return float(match.group(0))
    except ValueError:
        return None


def _split_table_row(text: str) -> list:
    """把一行表格拆成单元格，兼容 ASCII 竖线与 Unicode box-drawing 竖线。

    ais_bench 的 perf 汇总表用 **`│`（U+2502）/ `┼` / `┌` 等画边框**，不是 ASCII 的
    `|`。早先只认 `|`，于是日志里 7 行表格全被跳过，最终报「缺少表头（没有 Average 列）」
    并退化成 results/*.json 的次要指标（丢掉 TTFT/TPOT/E2EL 这些核心数）。
    这里同时接受两种分隔符。

    **不能去掉行首的空单元格**：`│ E2EL │ …` 拆开是 ['', 'E2EL', …]，
    `|       | Average | …` 拆开是 ['', 'Average', …]——两种布局的首格都是空串，
    保住它，指标名列（0）与统计列（1..）才能对齐。只去掉尾部空串。
    """
    if "|" in text:
        parts = text.split("|")
    elif "\u2502" in text:
        parts = text.split("\u2502")
    else:
        return []
    cells = [c.strip() for c in parts]
    while cells and not cells[-1]:
        cells.pop()
    return cells


def parse_perf_table(log_path: str) -> tuple:
    """从 ais_bench 的 perf 汇总表里取指标。

    ais_bench 的 default_perf 会打印形如
        │ E2EL │ total │ 1234.5 ms │ 1000.0 ms │ ...
    的表格（行 = 指标，列 = Average / Min / Max / P50…）。
    这里按表头认列，认不出的跳过——宁可少报也不编数（§5.9）。
    """
    if not os.path.exists(log_path):
        return [], ["ais_bench 日志不存在，无法解析性能指标"]
    metrics, notes = [], []
    rows = []
    with open(log_path, "r", encoding="utf-8", errors="replace") as handle:
        for line in handle:
            cells = _split_table_row(line.rstrip("\n"))
            # 至少要有「指标名 + 一个值」，纯边框行（└───┴───┘）拆出来都是空串
            if len(cells) >= 3 and any(cells):
                rows.append(cells)
    if not rows:
        return [], ["ais_bench 日志里没有找到性能汇总表"]

    # 找表头：第一行含 Average 的行
    header, header_index = None, -1
    for index, cells in enumerate(rows):
        lowered = [c.lower() for c in cells]
        if any("average" in c or "avg" in c for c in lowered):
            header, header_index = lowered, index
            break
    if header is None:
        return [], ["性能汇总表缺少表头（没有 Average 列）"]

    # ---- 指标名列：从数据行反推，而不是按表头位置猜 ----
    # 两种真实布局的列位置并不一致：
    #   * 真 ais_bench：`│ Performance Parameters │ Stage │ Average │ …`
    #     → 表头首格是空串，指标名在 1，Stage 在 2，Average 在 3
    #   * 旧日志/测试：`|   | Average | Min | …`
    #     → 表头首格是空串，Average 在 1，指标名在 0
    # 按「Average 左边第一个非空列」去猜，在第一种布局里会猜到 Stage 列而全部解析失败。
    # 所以改成：逐个候选列，看如果把它当指标名列，能认出多少个已知行名——
    # 认出最多的那一列就是指标名列。这比位置启发式稳得多。
    body = rows[header_index + 1:]
    known = {token for token, _n, _u in _PERF_ROW_MAP}
    best_col, best_hits = 0, -1
    for column in range(len(header)):
        hits = 0
        for cells in body:
            if column < len(cells) and normalize_row_label(cells[column]) in known:
                hits += 1
        if hits > best_hits:
            best_col, best_hits = column, hits
    label_column = best_col

    stat_columns = []
    for position, name in enumerate(header):
        if position <= label_column:
            continue
        for token, statistic in _STAT_MAP.items():
            if token in name:
                stat_columns.append((position, statistic))
                break
    if not stat_columns:
        # Average 在指标名列左边（测试布局）时，上面的 `position <= label_column` 会全部过滤掉。
        # 这时退回到「所有统计列」——label 列本身不会是统计名，不会误伤。
        for position, name in enumerate(header):
            if position == label_column:
                continue
            for token, statistic in _STAT_MAP.items():
                if token in name:
                    stat_columns.append((position, statistic))
                    break

    for cells in body:
        if len(cells) <= label_column:
            continue
        label = normalize_row_label(cells[label_column])
        if not label:
            continue
        mapped = None
        for token, name, unit in _PERF_ROW_MAP:
            if label == token:
                mapped = (name, unit)
                break
        if mapped is None:
            continue
        name, unit = mapped
        for position, statistic in stat_columns:
            if position >= len(cells):
                continue
            value = _coerce_number(cells[position])
            if value is None:
                continue
            metrics.append({"name": name, "value": value, "unit": unit,
                            "statistic": statistic})
    if not metrics:
        notes.append("性能汇总表里没有可识别的指标行")

    # ---- 吞吐 / 计数类是 "Key: value unit" 的单行，不在表格里 ----
    # 真 ais_bench 的 perf 输出两种形态并存：延迟在表格里（带分位数），
    # 吞吐与 token 数在表格外面的 `Output Token Throughput: 1200.00 token/s` 这种行。
    # 只解析表格会把吞吐全丢掉。
    line_metrics, line_notes = parse_perf_lines(log_path)
    metrics.extend(line_metrics)
    notes.extend(line_notes)
    return metrics, notes


# 单行指标：`<标签>: <数值> [单位]` → (平台指标名, 单位)
# 标签用小写去空格后的 key 匹配，避免被 TTFT/TPOT 那些表格行干扰（它们以 | 开头）。
_PERF_LINE_MAP = [
    ("outputtokenthroughput", "output_throughput", UNIT_TOKENS_PER_SECOND),
    ("inputtokenthroughput", "input_throughput", UNIT_TOKENS_PER_SECOND),
    ("totaltokenthroughput", "total_throughput", UNIT_TOKENS_PER_SECOND),
    ("prefilltokenthroughput", "prefill_throughput", UNIT_TOKENS_PER_SECOND),
    ("requestthroughput", "request_throughput", UNIT_REQUESTS_PER_SECOND),
    ("benchmarkduration", "benchmark_duration", "s"),
    ("totalrequests", "request_count", "count"),
    ("inputtokens", "input_tokens", "count"),
    ("outputtokens", "output_tokens", "count"),
]


def parse_perf_lines(log_path: str) -> tuple:
    """解析 `标签: 数值 单位` 形式的单行指标（吞吐、耗时、token 数）。"""
    if not os.path.exists(log_path):
        return [], []
    metrics = []
    seen = set()
    try:
        with open(log_path, "r", encoding="utf-8", errors="replace") as handle:
            for line in handle:
                text = line.strip()
                if not text or "|" in text or ":" not in text:
                    continue
                head, _, tail = text.partition(":")
                key = re.sub(r"[^a-z0-9]", "", head.lower())
                if not key:
                    continue
                mapped = None
                for token, name, unit in _PERF_LINE_MAP:
                    if key == token:
                        mapped = (name, unit)
                        break
                if mapped is None:
                    continue
                name, unit = mapped
                value = _coerce_number(tail)
                if value is None:
                    continue
                # Benchmark Duration 上游单位是毫秒
                if name == "benchmark_duration":
                    value = value / 1000.0
                if name in seen:
                    continue
                seen.add(name)
                metrics.append({"name": name, "value": value,
                                "unit": unit, "statistic": "mean"})
    except OSError:
        return [], []
    return metrics, []


def collect_dataset_json(dataset_dir: str) -> list:
    """兜底：从 ais_bench 的 results/<ds>/summary 里取结构化指标。"""
    metrics = []
    for root, _dirs, files in os.walk(dataset_dir):
        for name in files:
            if not name.endswith(".json"):
                continue
            path = os.path.join(root, name)
            try:
                with open(path, "r", encoding="utf-8") as handle:
                    payload = json.load(handle)
            except (OSError, json.JSONDecodeError):
                continue
            metrics.extend(_walk_json_metrics(payload, []))
    return metrics


def _walk_json_metrics(node, path: list) -> list:
    found = []
    if isinstance(node, dict):
        for key, value in node.items():
            if isinstance(value, (int, float)) and not isinstance(value, bool):
                label = "/".join(path + [str(key)])
                found.append({"name": "aisbench/" + label.lower(),
                              "value": float(value), "unit": "", "statistic": "mean"})
            elif isinstance(value, (dict, list)):
                found.extend(_walk_json_metrics(value, path + [str(key)]))
    elif isinstance(node, list):
        for index, value in enumerate(node):
            found.extend(_walk_json_metrics(value, path + [str(index)]))
    return found


# ---------------------------------------------------------------- perf 路径

def run_perf_mode(cfg: dict, context: dict, output_dir: str, log_dir: str) -> tuple:
    """通用性能测试。返回 (outcomes, notes, fatal_error)。"""
    outcomes, notes = [], []
    perf_out = os.path.join(output_dir, "perf_out")
    config_dir = os.path.join(perf_out, "models")
    check_writable_dir(perf_out, "perf 产物目录")
    check_writable_dir(config_dir, "模型配置目录")
    check_datasets_dir(cfg["datasets_dir"], cfg["datasets"])
    check_datasets_root(cfg.get("datasets_root") or infer_datasets_root(cfg["datasets_dir"]))
    # 精度配置混进 perf 模式会白跑到平台超时，这里提前拦（见 check_perf_datasets）
    check_perf_datasets(cfg["datasets_dir"], cfg["datasets"])

    # 定下 cache 根：优先尊重推导值，数据不在位时退到能覆盖全部数据集的根；
    # 再为「平铺布局」在可写输出目录补一层映射（源目录只读，不做任何写入）。
    cfg["datasets_root"] = resolve_datasets_root(
        cfg["datasets_dir"], cfg["datasets"], cfg.get("datasets_root") or "")
    cache_root = build_dataset_cache(
        output_dir, cfg["datasets_root"], cfg["datasets"], cfg["datasets_dir"])
    if cache_root != cfg["datasets_root"]:
        print("[aisbench-perf] 数据集路径映射：%s 下缺数据，改用 %s"
              "（源目录只读，映射建在输出目录内）" % (cfg["datasets_root"], cache_root))
        cfg["datasets_root"] = cache_root

    target = context["target"]
    config_text = render_model_config(cfg, target)
    unit_conf = write_model_config(config_dir, 0, "all", config_text)
    shutil.copy2(unit_conf, os.path.join(config_dir, "model_config.py"))

    for index, dataset in enumerate(cfg["datasets"], 1):
        ds_dir = os.path.join(perf_out, "ds%02d_%s" % (index, re.sub(r"[^A-Za-z0-9_.-]+", "_", dataset)))
        os.makedirs(ds_dir, exist_ok=True)
        cmd_cfg = os.path.join(ds_dir, "models")
        os.makedirs(cmd_cfg, exist_ok=True)
        model_conf = write_model_config(cmd_cfg, index, dataset, config_text)

        ds_log = os.path.join(log_dir, "perf_ds%02d_%s.log" % (index, re.sub(r"[^A-Za-z0-9_.-]+", "_", dataset)))
        log("数据集 %s：开始（模型配置 %s）" % (dataset, model_conf))
        cmd = build_command(cfg, dataset, cmd_cfg, ds_dir)
        returncode, timed_out = run_with_timeout(
            cmd, ds_log, cfg["run_timeout"], stream=not cfg["no_stream"],
            env=aisbench_env(cfg))

        outcome = {"dataset": dataset, "dir": ds_dir, "returncode": returncode,
                   "timed_out": timed_out, "metrics": [], "status": "succeeded"}
        table_metrics, table_notes = parse_perf_table(ds_log)
        if table_metrics:
            outcome["metrics"] = table_metrics
            notes.extend("%s：%s" % (dataset, n) for n in table_notes)
        else:
            fallback = collect_dataset_json(ds_dir)
            outcome["metrics"] = fallback
            notes.extend("%s：%s" % (dataset, n) for n in table_notes)
            if fallback:
                notes.append("%s：性能汇总表解析失败，指标取自 results/*.json" % dataset)

        if timed_out:
            outcome["status"] = "failed"
            notes.append("%s：超时 %ss 被终止" % (dataset, cfg["run_timeout"]))
        elif returncode != 0:
            outcome["status"] = "failed"
            notes.append("%s：ais_bench 退出码 %d" % (dataset, returncode))
        elif not outcome["metrics"]:
            outcome["status"] = "failed"
            notes.append("%s：ais_bench 退出码 0 但没有解析到任何指标" % dataset)
        log("数据集 %s：%s（%d 个指标）" % (dataset, outcome["status"], len(outcome["metrics"])))
        outcomes.append(outcome)

    return outcomes, notes, None


# ---------------------------------------------------------------- prefix 路径

def run_prefix_mode(cfg: dict, context: dict, output_dir: str, log_dir: str) -> tuple:
    """UCM 前缀缓存命中率：调 vendored tool/prefix_bench.py。"""
    prefix_out = os.path.join(output_dir, "prefix_out")
    dataset_dir = os.path.join(prefix_out, "datasets")
    ais_out = os.path.join(prefix_out, "ais_bench_outputs")
    work_path = cfg["work_path"] or os.path.join(prefix_out, "work")
    result_csv = os.path.join(output_dir, "prefix_bench_result.csv")
    result_jsonl = os.path.join(output_dir, "prefix_bench_result.jsonl")

    for path, label in ((prefix_out, "prefix 产物目录"), (dataset_dir, "数据集目录"),
                        (ais_out, "ais_bench 输出目录"), (work_path, "work_path")):
        check_writable_dir(path, label)

    # perf / prefix 两条路径都不能写 /benchmark：平台根文件系统只读。
    # prefix_bench 往 <work_path>/ais_bench/... 写模型配置与数据集软链，
    # 再靠 AIS_BENCH_DATASETS_CACHE + --config-dir 接给 ais_bench。
    config_root = os.path.join(work_path, "ais_bench", "benchmark", "configs")
    os.makedirs(config_root, exist_ok=True)

    target = context["target"]
    script = os.path.join(context["runner_dir"], "tool", "prefix_bench.py")
    if not os.path.exists(script):
        raise ParamError("prefix 工具缺失：%s" % script)

    env = dict(os.environ)
    env["AIS_BENCH_DATASETS_CACHE"] = work_path
    env["PYTHONUNBUFFERED"] = "1"
    # 与 perf 分支一致：清代理 + 目标主机进 no_proxy，否则 prefix_bench 打服务时
    # 会被宿主机代理劫持（实测代理会返回 HTML 登录页）。
    for key in ("http_proxy", "https_proxy", "all_proxy",
                "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"):
        env.pop(key, None)
    _host = target.host or ""
    if _host:
        for key in ("no_proxy", "NO_PROXY"):
            existing = env.get(key, "")
            if _host not in [h.strip() for h in existing.split(",")]:
                env[key] = (existing + "," + _host).lstrip(",")

    cmd = [sys.executable, script]
    cmd += ["--url", target.url or target.raw]
    cmd += ["--host_ip", target.host_for_config()]
    cmd += ["--host_port", str(target.port or 8000)]
    cmd += ["--model_name", cfg["model_name"]]
    cmd += ["--model_path", cfg["model_path"]]
    cmd += ["--npu_num", str(cfg["npu_num"])]
    cmd += ["--summarizer", cfg["summarizer"]]
    cmd += ["--work_path", work_path]
    cmd += ["--dataset_path", dataset_dir]
    cmd += ["--output_dir", ais_out]
    cmd += ["--result_csv", result_csv]
    cmd += ["--result_jsonl", result_jsonl]
    cmd += ["--rounds", json.dumps(cfg["rounds"], ensure_ascii=False)]
    cmd += ["--aisbench_cmd", cfg["aisbench_cmd"]]
    cmd += ["--num_warmups", str(cfg["num_warmups"])]
    extra = ["--config-dir", config_root]
    if cfg["aisbench_extra_args"]:
        extra += shlex.split(cfg["aisbench_extra_args"])
    cmd += ["--aisbench_extra_args", " ".join(shlex.quote(a) for a in extra)]
    if cfg["pods"]:
        cmd += ["--pod_info"] + cfg["pods"]

    prefix_log = os.path.join(log_dir, "prefix.log")
    log("prefix 模式：%d 轮，被测 %s" % (len(cfg["rounds"]), target.text()))
    returncode, timed_out = _run_prefix(cmd, prefix_log, cfg["run_timeout"],
                                        stream=not cfg["no_stream"], env=env)

    notes = []
    if timed_out:
        notes.append("prefix 工具超时 %ss 被终止" % cfg["run_timeout"])
    elif returncode != 0:
        notes.append("prefix 工具退出码 %d" % returncode)
    return [], notes, {"returncode": returncode, "timed_out": timed_out}


def _run_prefix(cmd: list, log_path: str, timeout: int, stream: bool, env: dict) -> tuple:
    """跑 prefix_bench.py，复用 run_with_timeout 的日志/超时逻辑但注入 env。"""
    started = time.time()
    try:
        proc = subprocess.Popen(
            cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
            bufsize=0,
            start_new_session=True, env=env,
        )
    except OSError as exc:
        with open(log_path, "a", encoding="utf-8") as handle:
            handle.write("prefix 工具无法启动：%s\n" % exc)
        return 126, False

    timed_out = False
    with open(log_path, "a", encoding="utf-8") as handle:
        handle.write("\n$ %s\n" % " ".join(shlex.quote(c) for c in cmd))
        handle.flush()
        try:
            timed_out = _pump_until_exit(proc, handle, started, timeout, stream)
        finally:
            if proc.stdout:
                proc.stdout.close()
            proc.wait()
        if timed_out:
            handle.write("\n[aisbench-perf] 超时 %ss，已终止进程组\n" % timeout)
    return proc.returncode, timed_out


# ---------------------------------------------------------------- CLI

def parse_cli(argv: list) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        prog="aisbench-perf",
        description="Argus runner: AISBench 性能 + UCM 前缀缓存命中率",
    )
    # §5.3 输入通道
    parser.add_argument("--params-file", default="", help="参数文件（JSONL）绝对路径")
    # §5.10 独立运行通道（覆盖 AG_SERVED_*）
    parser.add_argument("--url", default="", help="被测服务 base URL（覆盖 AG_SERVED_URL）")
    parser.add_argument("--model_name", default="", help="服务端模型名（覆盖 AG_SERVED_MODEL_NAME）")
    parser.add_argument("--model_path", default="", help="容器内权重路径（覆盖 AG_MODEL_PATH）")
    parser.add_argument("--mode", default="", choices=["", "perf", "prefix"],
                        help="覆盖输入文件里的 mode")
    parser.add_argument("--output-dir", default="", help="产物目录（默认 $AG_OUTPUT_DIR）")
    return parser.parse_args(argv)


def probe_aisbench_version(aisbench_cmd: str) -> str:
    """取 ais_bench 版本号写进 metadata.tool_version（失败返回 unknown，不影响评测）。

    与 aisbench-acc 同一套逻辑，实测踩过的两个坑：
    * ``ais_bench --version`` **不支持**，会打印 usage 且**退出码可能是 0**——所以不能
      只看退出码，必须校验输出里有没有版本号形状，否则会把 usage 当成版本。
    * 包名是 ``ais_bench_benchmark``，不是 ``ais_bench``；用 importlib.metadata 查
      ``ais_bench`` 会 PackageNotFoundError，metadata.tool_version 就永远是 unknown
      （实测旧实现正是如此）。
    """
    python = sys.executable or "python3"
    candidates = [
        [python, "-c",
         "from importlib.metadata import version; print(version('ais_bench_benchmark'))"],
        [python, "-c",
         "import ais_bench; print(getattr(ais_bench, '__version__', ''))"],
        [aisbench_cmd, "--version"],
    ]
    pattern = re.compile(r"\d+\.\d+(?:\.\d+)*[\w.+-]*")
    for cmd in candidates:
        try:
            proc = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                  timeout=5)
        except (OSError, subprocess.SubprocessError):
            continue
        text = (proc.stdout or b"").decode("utf-8", "replace").strip()
        match = pattern.search(text)
        if match:
            return match.group(0)
    return "unknown"


def main(argv: list) -> int:
    started_epoch = time.time()
    started_at = now_rfc3339()
    args = parse_cli(argv)

    output_dir = args.output_dir or as_text(os.environ.get("AG_OUTPUT_DIR")) or "/workspace/output"
    log_dir = os.path.join(output_dir, "logs")
    runner_dir = os.path.dirname(os.path.abspath(__file__))

    def context(duration_ms: int = 0) -> dict:
        return {
            "task_id": as_text(os.environ.get("AG_TASK_ID"), "local"),
            # 附录 A：int 类型；独立运行（§5.10）无 AG_ATTEMPT/AG_RUNNER_SEQ 时填 1
            "attempt_no": as_int(os.environ.get("AG_ATTEMPT"), 1),
            "runner_seq": as_int(os.environ.get("AG_RUNNER_SEQ"), 1),            
            "runner_name": RUNNER_NAME,
            "runner_version": as_text(os.environ.get("AG_RUNNER_VERSION"), "2.0.0"),
            "image_ref": as_text(os.environ.get("AG_RUNNER_IMAGE")),
            "started_at": started_at,
            "duration_ms": duration_ms,
            "runner_dir": runner_dir,
            "target": None,
            "artifacts": [],
            "tool_version": probe_aisbench_version(
                as_text(os.environ.get("AG_AISBENCH_CMD"), DEFAULT_AISBENCH_CMD)),
        }

    def fail(message: str, code: str, detail: str = "") -> int:
        log("失败：%s" % message)
        ctx = context(int(round((time.time() - started_epoch) * 1000)))
        result = result_mapping.build_result(
            ctx, {"mode": args.mode or "perf"}, [], [message],
            status="failed",
            error={"code": code, "message": message, "detail": detail, "retryable": False},
        )
        try:
            result_mapping.write_result(output_dir, result)
        except OSError as exc:
            log("result.json 写入失败：%s" % exc)
        return 2

    # ---- 公共参数（§5.4.1）----
    served_url = args.url or as_text(os.environ.get("AG_SERVED_URL"))
    model_name = args.model_name or as_text(os.environ.get("AG_SERVED_MODEL_NAME"))
    model_path = args.model_path or as_text(os.environ.get("AG_MODEL_PATH"))

    target = Target(served_url)
    if not target.is_usable():
        return fail("缺少被测服务地址（公共参数 AG_SERVED_URL，独立运行用 --url）",
                    CODE_VALIDATION_ERROR, "§5.4.1: AG_SERVED_URL 是必填公共参数")
    if not model_name:
        return fail("缺少服务端模型名（公共参数 AG_SERVED_MODEL_NAME，独立运行用 --model_name）",
                    CODE_VALIDATION_ERROR, "§5.4.1: AG_SERVED_MODEL_NAME 是必填公共参数")
    if not model_path:
        return fail("缺少模型权重路径（公共参数 AG_MODEL_PATH，独立运行用 --model_path）",
                    CODE_VALIDATION_ERROR,
                    "ais_bench 的 perf 汇总器要用它 load_tokenizer 算 token 数；"
                    "外接模式可在 Task 里给 env: {AG_MODEL_PATH: /models/<模型名>}")
    if not os.path.isdir(model_path):
        return fail("AG_MODEL_PATH 指向的目录不存在：%s" % model_path, CODE_VALIDATION_ERROR,
                    "容器内绝对路径；由 D-63 统一共享挂载或 Execution Profile 提供")

    # ---- 输入三通道（§5.3）----
    try:
        params_file = resolve_params_file(args.params_file)
        rows = read_params(params_file)
        cfg = normalize_params(rows, DEFAULTS)
    except ParamError as exc:
        return fail(exc.message, CODE_VALIDATION_ERROR, exc.detail)

    if args.mode:
        cfg["mode"] = args.mode
    cfg["model_name"] = model_name
    cfg["model_path"] = model_path
    # 给 aisbench_env / prefix env 用：目标主机要进 no_proxy（绕过宿主机代理）
    cfg["_target_host"] = target.host or ""

    os.makedirs(log_dir, exist_ok=True)
    log("模式=%s 目标=%s 模型=%s" % (cfg["mode"], target.text(), model_name))
    log("参数文件=%s" % (params_file or "(无，全部取缺省值)"))

    ctx = context()
    ctx["target"] = target

    # ---- 执行 ----
    notes = []
    status = "succeeded"
    error = {}
    try:
        if cfg["mode"] == "perf":
            outcomes, mode_notes, _ = run_perf_mode(cfg, ctx, output_dir, log_dir)
            notes.extend(mode_notes)
        else:
            _outcomes, mode_notes, fatal = run_prefix_mode(cfg, ctx, output_dir, log_dir)
            notes.extend(mode_notes)
            if fatal and (fatal["timed_out"] or fatal["returncode"] != 0):
                status = "failed"
                code = CODE_RUNNER_TIMEOUT if fatal["timed_out"] else CODE_RUNNER_NONZERO_EXIT
                error = {"code": code,
                         "message": "prefix 工具%s" % ("超时" if fatal["timed_out"] else "非零退出"),
                         "detail": "exit=%s" % fatal["returncode"],
                         "retryable": False}
            rows_out = []
            if os.path.exists(os.path.join(output_dir, "prefix_bench_result.jsonl")):
                rows_out, load_notes = result_mapping.load_rows(
                    os.path.join(output_dir, "prefix_bench_result.jsonl"))
                notes.extend(load_notes)
            _write_prefix_csv_alias(output_dir)
            ctx["_rows"] = rows_out
    except ParamError as exc:
        return fail(exc.message, CODE_VALIDATION_ERROR, exc.detail)
    except Exception as exc:  # noqa: BLE001 - 兜底：任何异常都要留产物
        log("未预期异常：%r" % exc)
        return fail("Runner 内部错误：%s" % exc, CODE_RUNNER_ERROR, repr(exc))

    # ---- 归一化（§5.9）----
    duration_ms = int(round((time.time() - started_epoch) * 1000))
    ctx["duration_ms"] = duration_ms
    ctx["artifacts"] = _list_artifacts(output_dir)

    if cfg["mode"] == "perf":
        normalized = []
        for outcome in outcomes:
            for metric in outcome["metrics"]:
                labels = {"dataset": outcome["dataset"]}
                normalized.append((metric, labels, outcome.get("sample_size")))
        metrics = []
        seen = set()
        for metric, labels, sample_size in normalized:
            key = (metric["name"], metric["statistic"], tuple(sorted(labels.items())))
            if key in seen:
                continue
            seen.add(key)
            entry = {
                "name": metric["name"],
                "value": metric["value"],
                "unit": metric["unit"],
                "statistic": metric["statistic"],
                "labels": labels,
            }
            if sample_size:
                entry["sample_size"] = sample_size
            metrics.append(entry)
        _write_perf_csv(output_dir, outcomes)

        # 部分数据集失败但仍有指标：不是整轮失败（on_failure: continue），
        # 但失败清单必须进 notes，否则读者会以为每个数据集都跑成功了。
        failed = [o for o in outcomes if o["status"] != "succeeded"]
        if failed and metrics:
            notes.append("%d/%d 个数据集未出数：%s"
                         % (len(failed), len(outcomes),
                            ", ".join(o["dataset"] for o in failed)))

        result = result_mapping.build_result(
            ctx, cfg, [], notes, status=status, error=error)
        result["metrics"] = metrics
        result["workload"] = {
            "model_name": model_name,
            "target": target.describe(),
            "mode": "perf",
            "datasets": cfg["datasets"],
            "max_out_len": cfg["max_out_len"],
            "batch_size": cfg["batch_size"],
            "request_rate": cfg["request_rate"],
            "num_warmups": cfg["num_warmups"],
            "num_prompts": cfg["num_prompts"],
            "summarizer": cfg["summarizer"],
        }
    else:
        result = result_mapping.build_result(
            ctx, cfg, ctx.get("_rows", []), notes, status=status, error=error)

    # ---- 最终状态裁定（唯一出口，避免各处 status 变量互相覆盖）----
    # 顺序即优先级：显式失败 > 无指标 > build_result 的结论。
    # 这里曾出过 bug：perf 分支先查 `not metrics and status == "succeeded"`（此时 status
    # 还是旧值），随后又被 `result["status"] = status if ...` 无条件覆盖回 succeeded，
    # 导致「37 个指标已出、status 却是 failed」。现在只在这里定一次。
    if status == "failed":
        result["status"] = "failed"
        if not result.get("error"):
            result["error"] = error or {"code": CODE_RUNNER_NONZERO_EXIT,
                                        "message": "执行失败", "retryable": False}
    elif not result.get("metrics"):
        result["status"] = "failed"
        result["error"] = {
            "code": CODE_RESULT_MISSING,
            "message": "执行完成但没有产出任何可解析的指标",
            "retryable": False,
        }
    else:
        result["status"] = "succeeded"
        result["error"] = None
    status = result["status"]

    try:
        path = result_mapping.write_result(output_dir, result)
        log("已写 %s（status=%s，%d 个指标）" % (path, result["status"], len(result["metrics"])))
    except OSError as exc:
        log("result.json 写入失败：%s" % exc)
        return 1

    # ---- 退出码（§5.8）----
    if status == "failed":
        return 1
    return 0


def _write_perf_csv(output_dir: str, outcomes: list) -> None:
    """人看/二次处理的宽表：一行 = 数据集 × 指标（statistic）。

    必须按 ``(metric, statistic)`` 去重，且规则与 result.json 完全一致（先出现的保留）。
    实测踩过：perf 汇总表里的 ``OutputTokenThroughput``（每个 request 的吞吐，均值
    20.73 tok/s）与 Common Metric 里的 ``Output Token Throughput``（全局吞吐，
    797.98 tok/s）会被映射成同一个 name=output_throughput/statistic=mean。
    result.json 的去重挡住了，但 CSV 原先直接遍历原始行，**同一个 (指标,统计量)
    写了两行且值差 38 倍**——读者无从判断哪个是真的。
    """
    path = os.path.join(output_dir, "aisbench_result.csv")
    try:
        with open(path, "w", encoding="utf-8", newline="") as handle:
            writer = csv.writer(handle)
            writer.writerow(["dataset", "metric", "statistic", "value", "unit", "status"])
            for outcome in outcomes:
                if not outcome["metrics"]:
                    writer.writerow([outcome["dataset"], "", "", "", "", outcome["status"]])
                    continue
                seen = set()
                for metric in outcome["metrics"]:
                    key = (metric["name"], metric["statistic"])
                    if key in seen:
                        continue
                    seen.add(key)
                    writer.writerow([outcome["dataset"], metric["name"], metric["statistic"],
                                     metric["value"], metric["unit"], outcome["status"]])
    except OSError as exc:
        log("aisbench_result.csv 写入失败：%s" % exc)


def _write_prefix_csv_alias(output_dir: str) -> None:
    """上游 CSV 已由工具直接写在 output_dir，这里只确认存在。"""
    path = os.path.join(output_dir, "prefix_bench_result.csv")
    if os.path.exists(path):
        log("prefix 结果 CSV：%s" % path)
    else:
        log("prefix 结果 CSV 不存在：%s（工具可能未产出任何轮次结果）" % path)


def _artifact_kind(rel: str) -> str:
    suffix = os.path.splitext(rel)[1].lower()
    if suffix == ".csv":
        return "table"
    if suffix in (".json", ".jsonl"):
        return "data"
    if suffix in (".html", ".md"):
        return "report"
    if suffix == ".log" or rel.startswith("logs/"):
        return "log"
    return "other"


def _artifact_name(rel: str) -> str:
    """给人看的短名：取末两段，去掉时间戳目录，过长截断。"""
    parts = [p for p in rel.split("/") if p and not re.fullmatch(r"\d{8}_\d{6}", p)]
    short = "/".join(parts[-2:]) if len(parts) >= 2 else (parts[0] if parts else rel)
    return short if len(short) <= 72 else "…" + short[-71:]


def _list_artifacts(output_dir: str) -> list:
    """产物清单必须是**对象数组**（附录 A：artifacts[].path / name / kind / size_bytes）。

    实测旧实现返回 ``["prefix_bench_result.csv", "logs/", ...]``：
    * 元素是字符串 → 前端按 a.path 取值直接报错；
    * 含 ``logs/`` ``prefix_out/`` 这种目录 → 平台按 path 取文件会 404
      （D-74 的三方校验读的是磁盘文件，目录不算产物）；
    * 含 ``result.json`` 自己 → 平台把它当产物重复索引。

    因此这里只收**普通文件**，排除 result.json 与 logs/ 中间产物，
    并按 acc 的同一套白名单思路限制数量，避免把上千个文件塞进 result.json。

    另外要排除工具的**运行时中间物**（实测 prefix 模式的清单里混进了）：
    * ``.cwd/``：prefix_bench 的工作目录，装着临时生成的 ``temp_api.py``、
      以及 ``aisbench_all.log`` 这类调试日志——不是给人看的产物；
    * ``prefix_out/**/configs/``：ais_bench 每次运行生成的模型配置快照。
    这两类东西留着只会把真正的结果（CSV/JSONL/命中率日志）挤出视野。
    """
    found = []
    if not os.path.isdir(output_dir):
        return found
    root = os.path.abspath(output_dir)
    for dirpath, dirnames, filenames in os.walk(root):
        # 跳过运行时中间目录，别再往下递归
        dirnames[:] = sorted(d for d in dirnames
                             if d not in (".cwd", "__pycache__", "configs"))
        for filename in sorted(filenames):
            path = os.path.join(dirpath, filename)
            rel = os.path.relpath(path, root).replace(os.sep, "/")
            if rel == "result.json":
                continue
            if rel.startswith(".cwd/") or "/configs/" in rel:
                continue
            if filename == "temp_api.py":
                continue
            try:
                size = os.path.getsize(path)
            except OSError:
                continue
            found.append({
                "path": rel,
                "name": _artifact_name(rel),
                "kind": _artifact_kind(rel),
                "size_bytes": size,
            })
            if len(found) >= 300:
                return found
    return found


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
