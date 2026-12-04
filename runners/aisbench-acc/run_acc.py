#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""aisbench-acc 的评测驱动（Runner 自有代码，**不依赖**仓库里其他 Runner 的实现）。

这个模块只做三件事，也是 Argus 契约（design/ARCHITECTURE.md §5.3/§5.8/附录 A）要求 Runner
自己完成的部分：

1. **输入解析**：把输入的 JSONL（每行一个评测任务）与平台注入的公共参数
   （AG_SERVED_URL / AG_SERVED_MODEL_NAME / AG_MODEL_PATH）合成为一份规范化配置；
2. **命令拼装**：为每个数据集生成一份 ais_bench 模型配置（写到可写目录，不改镜像里的文件），
   拼出 `ais_bench --models … --datasets … --summarizer … --mode …` 命令并执行；
3. **结果归一化**：把 ais_bench 的结构化产物（汇总 CSV / results JSON）解析成平台
   `result.json`（附录 A 长表），解析不到的指标写 null 并说明原因，**不编数**。

为什么不复用 runners/aisbench-prefix 下的代码：那是前缀缓存场景的驱动，与精度评测的
输入语义、命令形态、产物结构都不同；两者共享的只有「ais_bench 的模型配置长什么样」这一件事，
共享它会带来一份跨 Runner 的隐式耦合（改一个影响另一个）。所以这里独立实现，
模型配置模板见 ``MODEL_CONFIG_TEMPLATE``。

设计约束（踩过的坑，改动前先读）：

* 平台 Job 的根文件系统**只读**：ais_bench 的输出目录、模型配置目录、work_path 都必须在
  /tmp 或 $AG_OUTPUT_DIR 下，任何写镜像内路径的行为都会 ``OSError: [Errno 30]``；
* ais_bench 的模型配置**不能就地 sed**（旧平台的做法）：镜像里的文件不可写，且并行/重跑会串台。
  每个数据集单独 ``--config-dir``，跑完把生成的配置留档进产物目录，可审计；
* 用 ``bash -o pipefail`` 语义（这里用 Popen + 进程组）执行 ais_bench：旧平台用
  ``cmd | tee log`` 取的是 tee 的退出码，ais_bench 崩了也返回 0，Task 会变成
  succeeded + 零结论；
* 凭据（ENDPOINT_API_KEY）只进环境变量：不进 argv（``ps`` 可见）、不写进落盘的模型配置
  （模板里写的是读环境变量的表达式）、日志里只出现 ``api_key=<redacted>``。
"""
from __future__ import annotations

import argparse
import csv
import glob
import json
import os
import re
import shlex
import signal
import subprocess
import sys
import threading
import time
from datetime import datetime

# ---------------------------------------------------------------- 常量

SCHEMA_VERSION = "2.0"

# 模型配置模板。占位符沿用 ais_bench 官方示例的命名习惯（model_path_for_replace 等），
# 用 str.replace 而不是 re.sub 替换——模型路径/URL 里出现 `\1` 这类序列时 re.sub 会当反向引用。
MODEL_CONFIG_TEMPLATE = '''# 由 Argus Runner aisbench-acc 生成（每个数据集一份，跑完留档在产物目录）。
# 凭据只走环境变量：落盘的配置里不出现明文 key。
import os

_API_KEY = os.environ.get("ENDPOINT_API_KEY", "")

models = [
    dict(
        attr="service",
        type=__API_TYPE__,
        abbr='__ABBR__',
        path="__MODEL_PATH__",
        model="__MODEL_NAME__",
        api_key=_API_KEY,
        request_rate=__REQUEST_RATE__,
        retry=2,
        host_ip="__HOST_IP__",
        host_port=__HOST_PORT__,
        url="__URL__",
        max_out_len=__MAX_OUT_LEN__,
        batch_size=__BATCH_SIZE__,
        generation_kwargs=dict(
            temperature=__TEMPERATURE__,
            ignore_eos=__IGNORE_EOS__,
        ),
    )
]
'''

# ais_bench 的 API 模型配置类型。旧平台用 vllm_api_stream_chat（流式 chat）；
# 保留成常量便于替换成 vllm_api_general_stream 等其他类型。
API_MODEL_TYPE = "vllm_api_stream_chat"

# 退出码（§5.8）：0 成功 / 1 业务失败 / 2 参数或输入错误。
EXIT_OK = 0
EXIT_FAILED = 1
EXIT_USAGE = 2

# 平台码表（domain/codes.go 附录 D）里存在的码。自造的码会被平台静默降级成
# RUNNER_NONZERO_EXIT，丢掉区分信息，所以只用这些。
CODE_VALIDATION_ERROR = "VALIDATION_ERROR"
CODE_ENDPOINT_UNREACHABLE = "ENDPOINT_UNREACHABLE"
CODE_RUNNER_TIMEOUT = "RUNNER_TIMEOUT"
CODE_RUNNER_NONZERO_EXIT = "RUNNER_NONZERO_EXIT"

# 精度指标的单位与统计量（附录 A）。
UNIT_SCORE = "score"

DEFAULT_DATASETS_DIR = "/benchmark/ais_bench/datasets"


# ---------------------------------------------------------------- 工具函数


def now_rfc3339() -> str:
    """本地时区（平台强制 TZ=Asia/Shanghai）的秒级 RFC3339。"""
    return datetime.now().astimezone().replace(microsecond=0).isoformat()


def log(message: str) -> None:
    print(f"[aisbench-acc] {message}", file=sys.stderr, flush=True)


def as_text(value, default: str = "") -> str:
    if value is None:
        return default
    if isinstance(value, bool):
        return "true" if value else "false"
    return str(value).strip()


def as_int(value, default: int = 0) -> int:
    try:
        return int(str(value).strip())
    except (TypeError, ValueError):
        return default


def as_float(value, default: float = 0.0) -> float:
    try:
        return float(str(value).strip())
    except (TypeError, ValueError):
        return default


def as_bool(value, default: bool = False) -> bool:
    if isinstance(value, bool):
        return value
    text = as_text(value).lower()
    if text in ("1", "true", "yes", "on"):
        return True
    if text in ("0", "false", "no", "off"):
        return False
    return default


# ---------------------------------------------------------------- 被测地址归一化


class Target:
    """`AG_SERVED_URL` 归一化结果。

    ais_bench 的 API 模型有两套寻址字段（对 ais_bench 3.1 实读源码确认）：

    * ``host_ip`` + ``host_port``：运行时拼 ``{scheme}://{host_ip}:{host_port}/``，
      但配置校验要求 ``host_ip`` **必须是合法 IPv4/IPv6**（唯一放行的非 IP 值是 ``localhost``）；
    * ``url``：完整 base url，给了就忽略 host_ip/host_port。

    平台注入的 ``AG_SERVED_URL`` 往往是集群内 DNS 名（``http://svc.ns.svc:8000/v1``），
    写进 host_ip 会被校验拦下，所以裸 IP 才走 host_ip，其余走 url 并把 host_ip 置 localhost。
    """

    _SCHEME_RE = re.compile(r"^(?P<scheme>[A-Za-z][A-Za-z0-9+.\-]*)://(?P<rest>.*)$")
    _DEFAULT_PORTS = {"http": 80, "https": 443}

    def __init__(self, raw: str = ""):
        self.raw = (raw or "").strip()
        self.scheme = ""
        self.host = ""
        self.port = 0
        self.path = ""
        self.is_ip = False
        self.ip_version = 4
        if self.raw:
            self._parse(self.raw)

    def _parse(self, raw: str) -> None:
        rest = raw
        match = self._SCHEME_RE.match(raw)
        if match:
            self.scheme = match.group("scheme").lower()
            rest = match.group("rest")
        head, _, path = rest.partition("/")
        self.path = path.strip("/")
        if "@" in head:  # 丢掉 userinfo（token@host 形式）
            head = head.rpartition("@")[2]
        if head.startswith("["):  # [::1]:8000
            host, _, tail = head[1:].partition("]")
            self.host = host
            self.is_ip, self.ip_version = True, 6
            port_text = tail.lstrip(":")
        else:
            host, sep, port_text = head.rpartition(":")
            self.host = host if (sep and port_text.isdigit()) else head
            self.is_ip, self.ip_version = self._is_ip(self.host)
        if port_text and port_text.isdigit():
            self.port = int(port_text)

    @staticmethod
    def _is_ip(host: str) -> tuple:
        import ipaddress

        try:
            return True, ipaddress.ip_address(host).version
        except ValueError:
            return False, 4

    @property
    def effective_scheme(self) -> str:
        return self.scheme or "http"

    @property
    def effective_port(self) -> int:
        return self.port or self._DEFAULT_PORTS.get(self.effective_scheme, 80)

    @property
    def host_bracketed(self) -> str:
        return f"[{self.host}]" if self.ip_version == 6 else self.host

    def base_url(self) -> str:
        """给 ais_bench ``url`` 字段的**服务根**（不带 OpenAI 的 ``/v1`` 版本段）。

        ais_bench 3.1 拼的是 ``urljoin(base_url, "v1/chat/completions")``，且会给非空 path
        补尾斜杠：``.../v1`` 会变成 ``.../v1/v1/chat/completions``（404）。两个版本唯一都
        成立的写法是给服务根——去掉末尾 v1 段；有路径前缀（网关）时补尾斜杠避免被吃掉。
        """
        url = f"{self.effective_scheme}://{self.host_bracketed}:{self.effective_port}"
        path = (self.path or "").strip("/")
        if path.lower().endswith("v1"):
            path = path[:-2].strip("/")
        if path:
            url += "/" + path + "/"
        return url

    def use_url_field(self) -> bool:
        return bool(self.scheme or self.path or not self.is_ip)

    def model_fields(self) -> dict:
        if self.use_url_field():
            return {"host_ip": "localhost", "host_port": self.effective_port, "url": self.base_url()}
        return {"host_ip": self.host, "host_port": self.effective_port, "url": ""}

    def describe(self) -> str:
        mode = "url" if self.use_url_field() else "host_ip:host_port"
        if not self.raw:
            return "<未提供>"
        base = self.base_url() if self.use_url_field() else f"{self.host}:{self.effective_port}"
        return f"{base}（{mode}）"


# ---------------------------------------------------------------- 输入解析

# 白名单与 runner.yaml.parameters 一一对应：多了就报「未声明字段」，从严拒绝。
# 平台对未声明字段是**放行**的（§5.4），但 Runner 可以自行决定不允许——这里选择不允许，
# 这样拼错字段名（max_outlen）会立刻报错，而不是静默取默认值跑一轮假测试。
KNOWN_PARAMS = {
    "datasets", "datasets_dir", "max_out_len", "batch_size", "num_prompts", "num_warmups",
    "request_rate", "temperature", "ignore_eos", "summarizer", "merge_ds", "work_path",
    "output_dir", "run_timeout", "aisbench_cmd", "aisbench_extra_args", "no_stream",
}

REQUIRED_PARAMS = {"datasets"}


class ParamError(Exception):
    """参数/输入错误 → exit 2 + VALIDATION_ERROR。"""

    def __init__(self, message: str, detail: str = ""):
        super().__init__(message)
        self.message = message
        self.detail = detail


def read_params(path: str) -> list:
    """读 JSONL 输入（每行一个评测任务，即一组覆盖参数）。

    返回值是「原始对象列表」；默认值合并与校验在 ``normalize_params`` 里做。
    多行语义：第一行作为基线，后续行逐字段覆盖（**不是**把整个文件当成一份参数，
    也不是数组累加）；每行都必须能独立过校验。
    """
    if not path:
        return []
    if not os.path.isfile(path):
        raise ParamError(f"输入文件不存在或不是文件：{path}")
    rows = []
    try:
        with open(path, "r", encoding="utf-8") as handle:
            for lineno, line in enumerate(handle, 1):
                text = line.strip()
                if not text:
                    continue
                try:
                    obj = json.loads(text)
                except ValueError as exc:
                    raise ParamError(f"输入第 {lineno} 行不是合法 JSON：{exc}")
                if not isinstance(obj, dict):
                    raise ParamError(f"输入第 {lineno} 行不是 JSON 对象：{text[:80]}")
                unknown = sorted(set(obj) - KNOWN_PARAMS)
                if unknown:
                    raise ParamError(
                        f"输入第 {lineno} 行出现未声明字段：{', '.join(unknown)}",
                        detail=f"允许的字段：{', '.join(sorted(KNOWN_PARAMS))}",
                    )
                rows.append(obj)
    except OSError as exc:
        raise ParamError(f"读输入文件失败：{exc}")
    return rows


def normalize_params(rows: list, defaults: dict) -> dict:
    """把 JSONL 的行合并成一份规范化配置：第一行为基线，后续行逐字段覆盖。"""
    merged = dict(defaults)
    for row in rows:
        merged.update(row)
    # datasets 必须显式给出（required: true）
    if "datasets" not in merged or merged.get("datasets") in (None, "", []):
        raise ParamError(
            "缺少必填参数 datasets",
            detail="例：{\"datasets\":[\"gsm8k_gen_0_shot_cot_str\"]}",
        )
    datasets = merged["datasets"]
    if isinstance(datasets, str):
        # 独立运行（§5.10）时手敲单行可能给成逗号分隔的字符串，容错一次。
        datasets = [item.strip() for item in datasets.split(",") if item.strip()]
    if not isinstance(datasets, list):
        raise ParamError(f"datasets 必须是数组，实际是 {type(datasets).__name__}")
    cleaned, seen = [], set()
    for index, item in enumerate(datasets):
        if not isinstance(item, str) or not item.strip():
            raise ParamError(f"datasets[{index}] 必须是非空字符串，实际是 {item!r}")
        name = item.strip()
        if name in seen:
            log(f"datasets 里的重复项已去重：{name}")
            continue
        seen.add(name)
        cleaned.append(name)
    if not cleaned:
        raise ParamError("datasets 不能为空数组")
    merged["datasets"] = cleaned

    merged["datasets_dir"] = as_text(merged.get("datasets_dir")) or DEFAULT_DATASETS_DIR
    merged["max_out_len"] = as_int(merged.get("max_out_len"), 1024)
    merged["batch_size"] = as_int(merged.get("batch_size"), 64)
    merged["num_prompts"] = as_int(merged.get("num_prompts"), 0)
    merged["num_warmups"] = as_int(merged.get("num_warmups"), 0)
    merged["request_rate"] = as_float(merged.get("request_rate"), 0.0)
    merged["temperature"] = as_float(merged.get("temperature"), 0.0)
    merged["ignore_eos"] = as_bool(merged.get("ignore_eos"), False)
    merged["summarizer"] = as_text(merged.get("summarizer")) or "example"
    merged["merge_ds"] = as_bool(merged.get("merge_ds"), False)
    merged["work_path"] = as_text(merged.get("work_path")) or "/tmp/aisbench-ws"
    merged["output_dir"] = as_text(merged.get("output_dir"))
    merged["run_timeout"] = as_int(merged.get("run_timeout"), 0)
    merged["aisbench_cmd"] = as_text(merged.get("aisbench_cmd")) or "ais_bench"
    merged["aisbench_extra_args"] = as_text(merged.get("aisbench_extra_args"))
    merged["no_stream"] = as_bool(merged.get("no_stream"), False)

    # 数值范围（平台不校验，归 Runner）
    if merged["max_out_len"] <= 0:
        raise ParamError(f"max_out_len 必须 > 0，实际 {merged['max_out_len']}")
    if merged["batch_size"] <= 0:
        raise ParamError(f"batch_size 必须 > 0，实际 {merged['batch_size']}")
    if merged["num_prompts"] < 0:
        raise ParamError(f"num_prompts 必须 >= 0，实际 {merged['num_prompts']}")
    if merged["request_rate"] < 0:
        raise ParamError(f"request_rate 必须 >= 0，实际 {merged['request_rate']}")
    if not (0.0 <= merged["temperature"] <= 2.0):
        raise ParamError(f"temperature 必须在 [0, 2]，实际 {merged['temperature']}")
    if merged["run_timeout"] < 0:
        raise ParamError(f"run_timeout 必须 >= 0，实际 {merged['run_timeout']}")
    if not os.path.isabs(merged["datasets_dir"]):
        raise ParamError(f"datasets_dir 必须是绝对路径，实际 {merged['datasets_dir']}")

    # 精度测试的正确性护栏：ignore_eos=true 会把输出截断在 max_out_len，判分必然出错。
    if merged["ignore_eos"]:
        log("警告：ignore_eos=true 会截断输出，精度分数不可信（旧平台只在性能场景这么用）")

    return merged


def check_writable_dir(path: str, label: str) -> None:
    """预检目录可写：平台根文件系统只读，写不进镜像内路径会抛 EROFS。"""
    try:
        os.makedirs(path, exist_ok=True)
        probe = os.path.join(path, ".write_probe")
        with open(probe, "w", encoding="utf-8") as handle:
            handle.write("ok")
        os.remove(probe)
    except OSError as exc:
        raise ParamError(
            f"{label} 不可写：{path}（{exc}）",
            detail="平台 Job 的根文件系统只读，只能写 /tmp 与 $AG_OUTPUT_DIR 下的路径；"
                   "请把 work_path / output_dir 指到这两处",
        )


def check_datasets_dir(datasets_dir: str, datasets: list) -> None:
    """预检数据集配置目录：缺失时提前报错，而不是等 ais_bench 加载完权重才失败。"""
    if not os.path.isdir(datasets_dir):
        raise ParamError(
            f"数据集配置目录不存在：{datasets_dir}",
            detail="该目录应由 Execution Profile 挂载提供（旧平台挂的是 "
                   "NFS aisbench_configs/datasets）。若挂载点不同，请在输入文件里指定 datasets_dir",
        )
    configs = set()
    for root, _dirs, files in os.walk(datasets_dir):
        for name in files:
            if name.endswith(".py"):
                configs.add(os.path.splitext(name)[0])
    if not configs:
        raise ParamError(f"数据集配置目录里没有任何 *.py 数据集配置：{datasets_dir}")
    missing = [d for d in datasets if d not in configs]
    if missing:
        # 只警告不拒绝：ais_bench 自带的数据集配置（随 pip 包安装）不在这个目录里，
        # 也可能是别名/子目录结构。真正的判定交给 ais_bench 自己。
        log(f"警告：以下数据集名在 {datasets_dir} 里没有同名 *.py，"
            f"若 ais_bench 报 unknown dataset 请核对：{', '.join(missing)}")
    else:
        log(f"数据集配置目录预检通过：{datasets_dir}（{len(configs)} 个 *.py）")


# ---------------------------------------------------------------- 模型配置生成


def render_model_config(cfg: dict, target: Target) -> str:
    """按模板渲染一份 ais_bench 模型配置（不落盘、不含明文凭据）。"""
    fields = target.model_fields()
    text = MODEL_CONFIG_TEMPLATE
    text = text.replace("__API_TYPE__", API_MODEL_TYPE)
    text = text.replace("__ABBR__", "argus_acc")
    text = text.replace("__MODEL_PATH__", cfg["model_path"])
    text = text.replace("__MODEL_NAME__", cfg["model_name"])
    text = text.replace("__REQUEST_RATE__", repr(float(cfg["request_rate"])))
    text = text.replace("__HOST_IP__", str(fields["host_ip"]))
    text = text.replace("__HOST_PORT__", str(fields["host_port"]))
    text = text.replace("__URL__", str(fields["url"]))
    text = text.replace("__MAX_OUT_LEN__", str(cfg["max_out_len"]))
    text = text.replace("__BATCH_SIZE__", str(cfg["batch_size"]))
    text = text.replace("__TEMPERATURE__", repr(float(cfg["temperature"])))
    text = text.replace("__IGNORE_EOS__", "True" if cfg["ignore_eos"] else "False")
    return text


def write_model_config(config_dir: str, index: int, dataset: str, text: str) -> str:
    """把模型配置写到 ``<config_dir>/models/ds_<i>_<dataset>.py``，返回文件路径。

    ais_bench 用 ``--config-dir`` 指向的目录里查找 ``models/`` 下新增的配置；文件名
    以 ``ds<序号>_<数据集>`` 命名，既保证不同数据集互不覆盖，也让产物目录自解释。
    """
    models_dir = os.path.join(config_dir, "models")
    os.makedirs(models_dir, exist_ok=True)
    safe = re.sub(r"[^0-9A-Za-z_.-]+", "_", dataset)
    path = os.path.join(models_dir, f"ds{index}_{safe}.py")
    with open(path, "w", encoding="utf-8") as handle:
        handle.write(text)
    return path


# ---------------------------------------------------------------- 执行


def run_with_timeout(cmd: list, log_path: str, timeout: int, stream: bool) -> tuple:
    """执行 ais_bench，返回 ``(returncode, timed_out, elapsed_s)``。

    * 用 start_new_session 起独立进程组：超时时能整组杀掉（ais_bench 会再起子进程）；
    * 输出同时写进 log_path 并（可选）实时打屏：平台日志框只装 stdout，完整记录在文件里；
    * 清掉 http(s)_proxy：集群内的目标服务不应被宿主机的代理拦走（旧平台同一处坑）。
    """
    started = time.time()
    env = dict(os.environ)
    for key in ("http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY"):
        env.pop(key, None)
    with open(log_path, "ab") as log_file:
        log_file.write(("\n$ " + " ".join(shlex.quote(part) for part in cmd) + "\n").encode("utf-8"))
        log_file.flush()
        process = subprocess.Popen(
            cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, env=env,
            start_new_session=True,
        )

        timed_out = False
        deadline = started + timeout if timeout > 0 else None

        def _kill():
            try:
                os.killpg(os.getpgid(process.pid), signal.SIGTERM)
            except OSError:
                pass

        def _drain():
            for raw in iter(process.stdout.readline, b""):
                log_file.write(raw)
                log_file.flush()
                if stream:
                    sys.stdout.write(raw.decode("utf-8", "replace"))
                    sys.stdout.flush()

        reader = threading.Thread(target=_drain, daemon=True)
        reader.start()
        while process.poll() is None:
            if deadline is not None and time.time() > deadline:
                timed_out = True
                _kill()
                try:
                    process.wait(timeout=30)
                except subprocess.TimeoutExpired:
                    try:
                        os.killpg(os.getpgid(process.pid), signal.SIGKILL)
                    except OSError:
                        pass
                break
            time.sleep(0.2)
        process.wait()
        reader.join(timeout=10)
        process.stdout.close()

    return process.returncode, timed_out, time.time() - started


def build_command(cfg: dict, dataset: str, work_dir: str = "") -> list:
    cmd = shlex.split(cfg["aisbench_cmd"])
    cmd += ["--models", API_MODEL_TYPE, "--datasets", dataset]
    cmd += ["--summarizer", cfg["summarizer"], "--mode", "all"]
    if cfg["merge_ds"]:
        cmd.append("--merge-ds")
    if cfg["num_warmups"] >= 0:
        # 旧平台固定传 --num-warmups 0，但某些 ais_bench 版本不认这个开关
        #（上游 FAQ #3）。给负数即可完全不传。
        cmd += ["--num-warmups", str(cfg["num_warmups"])]
    if cfg["num_prompts"] > 0:
        cmd += ["--num-prompts", str(cfg["num_prompts"])]
    cmd += ["--config-dir", cfg["config_dir"]]
    # --work-dir 必须是**本数据集自己的目录**：ais_bench 把 results/ 写在这里，
    # 而 collect_scores() 也只在这个目录里找。早先这里传的是全局 cfg["work_path"]，
    # 于是产物落在共享目录、解析却扫每个数据集目录，只能扫出空结果
    # （真跑时表现为「退出码 0 但没解析到任何分数」，多数据集时还会互相覆盖）。
    cmd += ["--work-dir", work_dir or cfg["work_path"]]
    if cfg["aisbench_extra_args"]:
        cmd += shlex.split(cfg["aisbench_extra_args"])
    return cmd


# ---------------------------------------------------------------- 结果解析

# ais_bench 极简汇总表的行名 → 指标名（score 类，statistic 固定 mean）。
# 表头形如 `| dataset | version | metric | mode | <model> |`，值行形如 `| gsm8k | 1.0 | accuracy | gen | 95.20 |`。
_METRIC_NAME_MAP = {
    "accuracy": "accuracy",
    "score": "score",
    "bleu": "bleu",
    "rouge": "rouge",
    "pass@1": "pass_at_1",
    "pass@5": "pass_at_5",
    "f1": "f1",
}


def _coerce_number(text: str):
    text = (text or "").strip()
    if not text or text in ("-", "N/A", "nan", "None"):
        return None
    try:
        return float(text)
    except ValueError:
        return None


def parse_summary_csv(path: str) -> list:
    """解析 ais_bench 的汇总 CSV（极简/默认汇总器都会产出 `<dataset>.csv`）。

    只取「一行一个 (dataset, metric)」的形态；认不出的列直接跳过（甚至整份跳过），
    宁可少报也不编数。
    """
    rows = []
    try:
        with open(path, "r", encoding="utf-8", newline="") as handle:
            reader = csv.DictReader(handle)
            if not reader.fieldnames:
                return rows
            lowered = {name.strip().lower(): name for name in reader.fieldnames if name}
            dataset_col = lowered.get("dataset") or lowered.get("task")
            metric_col = lowered.get("metric")
            if not dataset_col or not metric_col:
                return rows
            # 值是「模型名」列，或者叫 score/accuracy 的那一列
            value_col = None
            for cand in reader.fieldnames:
                if cand and cand.strip().lower() in ("score", "accuracy", "value"):
                    value_col = cand
                    break
            if value_col is None:
                excludes = {dataset_col, metric_col,
                            lowered.get("version"), lowered.get("mode"),
                            lowered.get("type"), lowered.get("model")}
                candidates = [c for c in reader.fieldnames if c and c not in excludes]
                value_col = candidates[-1] if candidates else None
            if value_col is None:
                return rows
            for row in reader:
                dataset = as_text(row.get(dataset_col))
                metric = as_text(row.get(metric_col))
                value = _coerce_number(as_text(row.get(value_col)))
                if not dataset or not metric or value is None:
                    continue
                rows.append({"dataset": dataset, "metric": metric, "value": value})
    except OSError as exc:
        log(f"读取汇总 CSV 失败 {path}: {exc}")
    return rows


def parse_results_json(path: str) -> list:
    """解析 ais_bench 的 results 结构（形如 ``{dataset: {metric: value}}``）。"""
    rows = []
    try:
        with open(path, "r", encoding="utf-8") as handle:
            data = json.load(handle)
    except (OSError, ValueError) as exc:
        log(f"读取结果 JSON 失败 {path}: {exc}")
        return rows
    for dataset, metrics in (data.items() if isinstance(data, dict) else []):
        if not isinstance(metrics, dict):
            continue
        for metric, value in metrics.items():
            if isinstance(value, dict):
                # 某些版本把指标包成 {"score": 95.2, "num": 1319}
                value = value.get("score", value.get("value"))
            number = _coerce_number(value) if not isinstance(value, (int, float)) else float(value)
            if number is None:
                continue
            rows.append({"dataset": str(dataset), "metric": str(metric), "value": number})
    return rows


def collect_scores(dataset_dir: str) -> tuple:
    """从单个数据集的输出目录里收集分数 → ``(rows, sources)``。

    解析顺序：先汇总 CSV（最稳定），再用 results JSON 补齐 CSV 里没有的指标。
    """
    rows, sources = [], []
    for pattern in ("results/**/*.csv", "results/*.csv", "*.csv"):
        for path in sorted(glob.glob(os.path.join(dataset_dir, pattern), recursive=True)):
            found = parse_summary_csv(path)
            if found:
                rows.extend(found)
                sources.append(os.path.relpath(path, dataset_dir))
    if not rows:
        for path in sorted(glob.glob(os.path.join(dataset_dir, "results", "**", "*.json"),
                                     recursive=True)):
            found = parse_results_json(path)
            if found:
                rows.extend(found)
                sources.append(os.path.relpath(path, dataset_dir))
    return rows, sources


def metric_name_for(metric: str) -> str:
    """把 ais_bench 的指标名映射成平台指标名（snake_case，不编码维度）。"""
    key = (metric or "").strip().lower()
    return _METRIC_NAME_MAP.get(key, re.sub(r"[^0-9a-z]+", "_", key).strip("_") or "score")


# ---------------------------------------------------------------- 产物


def build_result(cfg: dict, context: dict, outcomes: list, overall_status: str,
                 error: dict, notes: list) -> dict:
    """拼平台 `result.json`（附录 A schema 2.0）。"""
    metrics = []
    for outcome in outcomes:
        for row in outcome["rows"]:
            metrics.append({
                "name": metric_name_for(row["metric"]),
                "value": row["value"],
                "unit": UNIT_SCORE,
                # 精度分数天然是「一次评测的汇总值」，统计量取 mean；sample_size 记题目数。
                "statistic": "mean",
                "sample_size": outcome["sample_size"],
                "labels": {
                    "dataset": row["dataset"] or outcome["dataset"],
                    "metric": row["metric"],
                    "summarizer": cfg["summarizer"],
                },
            })
    # 附录 A 唯一性约束：同一 labels 组合下 name + statistic 必须唯一。
    seen, deduped, dropped = set(), [], 0
    for metric in metrics:
        key = (metric["name"], metric["statistic"],
               tuple(sorted(metric["labels"].items())))
        if key in seen:
            dropped += 1
            continue
        seen.add(key)
        deduped.append(metric)
    if dropped:
        notes.append(f"{dropped} 条指标因 (name,statistic,labels) 重复被丢弃")

    for outcome in outcomes:
        if outcome["status"] != "succeeded":
            notes.append(f"数据集 {outcome['dataset']} 未出数：{outcome['reason']}")

    elapsed_ms = int(round((time.time() - context["start_epoch"]) * 1000))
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
        "status": overall_status,
        "started_at": context["started_at"],
        "finished_at": now_rfc3339(),
        "duration_ms": elapsed_ms,
        "workload": {
            "model_name": cfg.get("model_name", ""),
            "datasets": cfg["datasets"],
            "max_out_len": cfg["max_out_len"],
            "batch_size": cfg["batch_size"],
            "request_rate": cfg["request_rate"],
            "summarizer": cfg["summarizer"],
            "target": cfg.get("target", ""),
        },
        "metrics": deduped,
        "error": error,
        "artifacts": context.get("artifacts", []),
        "notes": "；".join(notes) if notes else "",
        "metadata": {
            "tool": "aisbench",
            "tool_version": context.get("aisbench_version", "unknown"),
            "runner": "aisbench-acc",
        },
    }


def write_result(output_dir: str, result: dict) -> None:
    """原子写：temp + rename，避免平台读到半份 JSON。"""
    path = os.path.join(output_dir, "result.json")
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as handle:
        json.dump(result, handle, ensure_ascii=False, indent=2)
        handle.write("\n")
    os.replace(tmp, path)


def write_observations_csv(output_dir: str, outcomes: list) -> None:
    """人看/二次处理的宽表（旧平台 `hit_rate.csv` 的同类物）。"""
    path = os.path.join(output_dir, "accuracy_result.csv")
    with open(path, "w", encoding="utf-8", newline="") as handle:
        writer = csv.writer(handle)
        writer.writerow([
            "dataset", "status", "metric", "value", "unit", "sample_size", "reason", "duration_s",
        ])
        for outcome in outcomes:
            if not outcome["rows"]:
                writer.writerow([outcome["dataset"], outcome["status"], "", "", "", "",
                                 outcome["reason"], f"{outcome['duration_s']:.1f}"])
            for row in outcome["rows"]:
                writer.writerow([
                    outcome["dataset"], outcome["status"], row["metric"], row["value"],
                    UNIT_SCORE, outcome["sample_size"], "", f"{outcome['duration_s']:.1f}",
                ])


# ---------------------------------------------------------------- 主流程


def parse_cli(argv: list) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="aisbench-acc：AISBench 精度评测驱动（Argus Runner 内部实现）")
    parser.add_argument("--params-file", default="",
                        help="输入 JSONL；优先级 --params-file > $AG_PARAMS_FILE > "
                             "/workspace/input/params.jsonl（§5.3）")
    parser.add_argument("--url", default="", help="覆盖 AG_SERVED_URL")
    parser.add_argument("--model_name", default="", help="覆盖 AG_SERVED_MODEL_NAME")
    parser.add_argument("--model_path", default="", help="覆盖 AG_MODEL_PATH")
    return parser.parse_args(argv)


def resolve_params_file(cli_value: str) -> str:
    if cli_value:
        return cli_value
    env_value = os.environ.get("AG_PARAMS_FILE", "").strip()
    if env_value:
        return env_value
    default = "/workspace/input/params.jsonl"
    if os.path.isfile(default):
        return default
    return ""


def main(argv: list) -> int:
    args = parse_cli(argv)
    start_epoch = time.time()
    output_dir = os.environ.get("AG_OUTPUT_DIR", "/workspace/output").strip() or "/workspace/output"
    log_dir = os.path.join(output_dir, "logs")
    acc_out = os.path.join(output_dir, "acc_out")
    try:
        os.makedirs(log_dir, exist_ok=True)
        os.makedirs(acc_out, exist_ok=True)
    except OSError as exc:
        print(f"[aisbench-acc] 无法创建产物目录 {output_dir}: {exc}", file=sys.stderr)
        return EXIT_USAGE

    log_path = os.path.join(log_dir, "acc.log")

    context = {
        "task_id": os.environ.get("AG_TASK_ID", "local") or "local",
        "attempt_no": as_int(os.environ.get("AG_ATTEMPT"), 1),
        "runner_seq": as_int(os.environ.get("AG_RUNNER_SEQ"), 1),
        "runner_name": "aisbench-acc",
        "runner_version": os.environ.get("AG_RUNNER_VERSION", "0.1.0") or "0.1.0",
        "image_ref": os.environ.get("AG_RUNNER_IMAGE", "unknown") or "unknown",
        "started_at": now_rfc3339(),
        "start_epoch": start_epoch,
        "artifacts": [],
    }

    def fail(message: str, code: str, detail: str = "", retryable: bool = False) -> int:
        log(f"失败：{message}")
        cfg_stub = {
            "datasets": [], "max_out_len": 0, "batch_size": 0, "request_rate": 0,
            "summarizer": "", "model_name": os.environ.get("AG_SERVED_MODEL_NAME", ""),
            "target": "",
        }
        result = build_result(cfg_stub, context, [], "failed",
                              {"code": code, "message": message, "detail": detail,
                               "retryable": retryable}, [detail] if detail else [])
        try:
            write_result(output_dir, result)
        except OSError as exc:  # 产物写不出来也必须把退出码带出去
            log(f"result.json 写入失败：{exc}")
        return EXIT_FAILED if code != CODE_VALIDATION_ERROR else EXIT_USAGE

    # ---- 1. 输入
    params_file = resolve_params_file(args.params_file)
    try:
        rows = read_params(params_file)
    except ParamError as exc:
        return fail(exc.message, CODE_VALIDATION_ERROR, exc.detail)

    url = (args.url or os.environ.get("AG_SERVED_URL", "")).strip()
    model_name = (args.model_name or os.environ.get("AG_SERVED_MODEL_NAME", "")).strip()
    model_path = (args.model_path or os.environ.get("AG_MODEL_PATH", "")).strip()

    defaults = {}
    try:
        cfg = normalize_params(rows, defaults)
    except ParamError as exc:
        return fail(exc.message, CODE_VALIDATION_ERROR, exc.detail)

    # ---- 2. 公共参数（§5.4.1）
    if not url:
        return fail(
            "缺少被测服务地址（AG_SERVED_URL）",
            CODE_VALIDATION_ERROR,
            "被测服务与模型是公共参数：部署模式下由 service-deploy 导出，外接模式下由 Manifest 的 "
            "service 块提供；独立运行时用 --url 或 AG_SERVED_URL 指定",
        )
    if not model_name:
        return fail("缺少服务端模型名（AG_SERVED_MODEL_NAME）", CODE_VALIDATION_ERROR,
                    "独立运行时用 --model_name 或 AG_SERVED_MODEL_NAME 指定")
    if not model_path:
        # tokenizer 是硬要求：ais_bench 读它来算 token 数，缺了会在评测中途报 UTILS-CFG-002。
        return fail(
            "缺少模型权重路径（AG_MODEL_PATH）",
            CODE_VALIDATION_ERROR,
            "ais_bench 需要 tokenizer 才能评测；请由统一的共享挂载提供模型目录，"
            "或单独为这个 Task 设置 AG_MODEL_PATH",
        )
    if not os.path.isdir(model_path):
        return fail(f"模型路径不可访问：{model_path}", CODE_VALIDATION_ERROR,
                    "AG_MODEL_PATH 必须是容器内可访问的目录（由挂载提供，§10.4）")

    target = Target(url)
    cfg["model_name"] = model_name
    cfg["model_path"] = model_path
    cfg["target"] = target.describe()

    # ---- 3. 目录预检（只读根文件系统的现实约束）
    cfg["config_dir"] = os.path.join(acc_out, "models")
    try:
        check_writable_dir(cfg["work_path"], "work_path")
        check_writable_dir(cfg["config_dir"], "模型配置目录")
        if not cfg["output_dir"]:
            cfg["output_dir"] = os.path.join(acc_out, "ais_bench_outputs")
        check_writable_dir(cfg["output_dir"], "output_dir")
        check_datasets_dir(cfg["datasets_dir"], cfg["datasets"])
    except ParamError as exc:
        return fail(exc.message, CODE_VALIDATION_ERROR, exc.detail)

    log(f"目标服务：{target.describe()}；模型：{model_name}；权重：{model_path}")
    log(f"数据集：{', '.join(cfg['datasets'])}；汇总器：{cfg['summarizer']}；"
        f"max_out_len={cfg['max_out_len']} batch_size={cfg['batch_size']}")

    # ---- 4. 逐数据集评测
    outcomes = []
    notes = []
    timed_out_any = False
    for index, dataset in enumerate(cfg["datasets"], 1):
        dataset_dir = os.path.join(acc_out, f"ds{index}_{re.sub(r'[^0-9A-Za-z_.-]+', '_', dataset)}")
        os.makedirs(dataset_dir, exist_ok=True)
        config_text = render_model_config(cfg, target)
        config_path = write_model_config(cfg["config_dir"], index, dataset, config_text)
        # 生成的配置也留档一份（可审计：这次到底用了什么 max_out_len/url）
        with open(os.path.join(dataset_dir, "model_config.py"), "w", encoding="utf-8") as handle:
            handle.write(config_text)

        cmd = build_command(cfg, dataset, work_dir=dataset_dir)
        log(f"[{index}/{len(cfg['datasets'])}] 开始评测 {dataset}")
        log(f"命令：{shlex.join(cmd)}")
        rc, timed_out, elapsed = run_with_timeout(
            cmd, log_path, cfg["run_timeout"], stream=not cfg["no_stream"])

        outcome = {
            "dataset": dataset, "status": "succeeded", "reason": "", "rows": [],
            "sample_size": 0, "duration_s": elapsed,
        }
        if timed_out:
            timed_out_any = True
            outcome.update(status="failed",
                           reason=f"单数据集超时（run_timeout={cfg['run_timeout']}s）")
        elif rc != 0:
            outcome.update(status="failed", reason=f"ais_bench 退出码 {rc}")
        else:
            rows, sources = collect_scores(dataset_dir)
            # ais_bench 也可能把结果写在 output_dir 下
            if not rows:
                rows, sources = collect_scores(cfg["output_dir"])
            if not rows:
                outcome.update(status="failed",
                               reason="ais_bench 退出码 0 但没解析到任何精度分数（见 logs/acc.log）")
            else:
                outcome["rows"] = rows
                outcome["sample_size"] = _guess_sample_size(cfg["datasets_dir"], dataset)
                log(f"[{index}/{len(cfg['datasets'])}] {dataset} 完成：{len(rows)} 项指标"
                    f"（来源 {', '.join(sources)}），耗时 {elapsed:.0f}s")
        if outcome["status"] != "succeeded":
            log(f"[{index}/{len(cfg['datasets'])}] {dataset} 未出数：{outcome['reason']}")
        outcomes.append(outcome)

    # ---- 5. 结论
    ok = [o for o in outcomes if o["status"] == "succeeded"]
    overall = "succeeded" if ok else "failed"
    error = None
    if not ok:
        if timed_out_any:
            error = {"code": CODE_RUNNER_TIMEOUT,
                     "message": "所有数据集均未产出精度分数（含超时）",
                     "detail": "；".join(o["reason"] for o in outcomes),
                     "retryable": False}
        else:
            error = {"code": CODE_RUNNER_NONZERO_EXIT,
                     "message": "ais_bench 未产出任何精度分数",
                     "detail": "；".join(f"{o['dataset']}: {o['reason']}" for o in outcomes),
                     "retryable": False}
    if len(ok) < len(outcomes):
        notes.append(f"{len(outcomes) - len(ok)}/{len(outcomes)} 个数据集未出数")

    write_observations_csv(output_dir, outcomes)
    context["artifacts"] = _list_artifacts(output_dir)
    result = build_result(cfg, context, outcomes, overall, error, notes)
    try:
        write_result(output_dir, result)
    except OSError as exc:
        log(f"result.json 写入失败：{exc}")
        return EXIT_FAILED

    log(f"完成：{len(ok)}/{len(outcomes)} 个数据集出数；产物目录 {output_dir}")
    return EXIT_OK if ok else EXIT_FAILED


def _guess_sample_size(datasets_dir: str, dataset: str) -> int:
    """题目数：从数据集配置里尽力读 ``test_mode``/``max_out_len`` 无解，只能尽量。

    真正的题目数需要读 ais_bench 的 per-sample 产物；拿不到就返回 0（附录 A 里
    sample_size 是可选字段，0 表示「未知」而不是「零道题」）。
    """
    return 0


def _list_artifacts(output_dir: str) -> list:
    """列出产物（相对路径 + 大小）；日志尾部就是现场，所以大文件只记大小不哈希。"""
    artifacts = []
    for root, _dirs, files in os.walk(output_dir):
        for name in files:
            path = os.path.join(root, name)
            rel = os.path.relpath(path, output_dir)
            if rel == "result.json" or rel.startswith("logs/"):
                # result.json 本身与日志是平台固定收集项，不作为业务产物重复登记
                continue
            try:
                artifacts.append({"name": rel.replace(os.sep, "_"),
                                  "path": rel.replace(os.sep, "/"),
                                  "size_bytes": os.path.getsize(path)})
            except OSError:
                continue
            if len(artifacts) >= 300:
                return artifacts
    artifacts.sort(key=lambda item: item["path"])
    return artifacts


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
