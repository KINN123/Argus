# Argus Runner: aisbench-perf —— **唯一发布镜像**（多架构，真 ais_bench）
#
# 唯一入口 /runner/run.sh（§5.2）。构建上下文 = **Runner 目录**（`runners/aisbench-perf`），
# 不是仓库根——这是发版路径：.github/workflows/runner.yml 给每个 Runner 的 context 就是
# `runners/<name>`、dockerfile 是 `runners/<name>/build/Dockerfile`。
#   docker build -f runners/aisbench-perf/build/Dockerfile \
#     -t ghcr.io/ucm-system/argus-runner-aisbench-perf:2.0.0 runners/aisbench-perf
#
# ---------------------------------------------------------------------------
# 为什么不 FROM 官方 AISBench 镜像（与 aisbench-acc / aisbench-prefix 同款取舍）
# ---------------------------------------------------------------------------
# 官方 ghcr.io/aisbench/aisbench_benchmark 的 tag 是**单架构各一份**
# （…-x86_64 / …-aarch64，见 benchmark 仓库 docker/OVERVIEW.md 的命名规则
# `{tag}-{OS}-{py}-{arch}`），不是多架构 manifest list。而 runner.yml 发版时对每个
# Runner 镜像都跑 `docker buildx imagetools inspect` 并要求清单里同时有
# linux/amd64 与 linux/arm64（"不许静默降级成单架构"）。FROM 单架构基镜像的构建
# 会在那一步直接红。
#
# 所以照上游 docker/ubuntu/Dockerfile.py310.ubuntu22.04 的做法自己打，但更省：
#   python:3.10-slim-bookworm（多架构官方镜像）
#   + CPU 版 torch（避开 x86 的 CUDA 依赖，镜像从 ~6.4GB 降到 ~1.5GB）
#   + pip install ais-bench-benchmark==<钉死版本>（PyPI 上的 wheel 是 py3-none-any，
#     架构无关；依赖里的 tree_sitter_languages 有 manylinux aarch64 wheel，所以
#     arm64 侧不需要源码编译）
# 依据：本 Runner 只走 ais_bench 的 **API 路径**（HTTP 打被测服务），不需要官方镜像
# 里那套 NPU/CANN/mindie 栈——那些是本地模型评测用的。
#
# 版本必须钉死（§6.2 可追溯）：`ARG AIS_BENCH_VERSION`，禁止 latest。
# 构建期**不 clone 任何仓库**（prefix 工具 vendored 在 tool/，见 tool/VENDORED.md），
# 只有 pip 下载依赖这一步联网。
#
# ---------------------------------------------------------------------------
# 为什么需要 curl / bash / coreutils
# ---------------------------------------------------------------------------
#   curl —— prefix 模式要抓被测服务的 `/metrics` 算命中率（tool/hit_rate_collector.py）。
#            python:3.10-slim 默认**不带** curl。
#   bash —— run.sh 是 bash 脚本；并且 prefix_bench 用 `bash -o pipefail` 包 ais_bench，
#            否则取到的是 tee 的退出码、工具崩了也返回 0（tool/VENDORED.md 第 1 条）。
#   ps/grep 等 —— 排障用，slim 里也有。
FROM python:3.10-slim-bookworm

ARG AIS_BENCH_VERSION=3.1.20260630
# torch 钉死到 CPU 轮子（两个架构都有：torch-2.14.1+cpu-cp310-cp310-manylinux_2_28_{x86_64,aarch64}.whl）。
# 用 `==<ver>+cpu` 而不是裸 `torch`：裸名在 PyPI 上是 CUDA 版（x86 会拖 nvidia-* 数 GB）。
ARG TORCH_VERSION=2.14.1
ARG RUNNER_UID=10001
ARG RUNNER_GID=10001
# 镜像源可按环境覆盖（内网构建时指到镜像站；默认 PyPI）。
ARG PIP_INDEX_URL=https://pypi.org/simple
ARG TORCH_INDEX_URL=https://download.pytorch.org/whl/cpu

ENV HOME=/tmp \
    XDG_CACHE_HOME=/tmp/.cache \
    HF_HOME=/tmp/hf \
    HF_DATASETS_CACHE=/tmp/hf/datasets \
    TRANSFORMERS_CACHE=/tmp/hf/transformers \
    PIP_DISABLE_PIP_VERSION_CHECK=1 \
    PIP_NO_CACHE_DIR=1 \
    PYTHONUNBUFFERED=1 \
    LANG=C.UTF-8 \
    LC_ALL=C.UTF-8

# ---- 运行时系统依赖（在切换用户之前装）---------------------------------------
RUN apt-get update \
 && apt-get install -y --no-install-recommends curl bash ca-certificates \
 && rm -rf /var/lib/apt/lists/*

# 非 root（§13.2：平台按 10001:10001 + fsGroup 挂产物卷；PSA restricted 要求 runAsNonRoot）。
# /models 建出来只是给 D-63 的统一共享挂载一个落脚处（内容由 PVC 提供）。
# /benchmark/ais_bench/datasets 是旧平台兼容路径（默认配置目录走 /data，见 runner.yaml）。
RUN groupadd -g ${RUNNER_GID} runner \
 && useradd -u ${RUNNER_UID} -g ${RUNNER_GID} -M -d /tmp -s /bin/bash runner \
 && mkdir -p /runner /models /workspace/output /benchmark/ais_bench/datasets \
             /tmp/perf-ws /tmp/perf-state \
 && chown -R ${RUNNER_UID}:${RUNNER_GID} /runner /models /workspace /tmp/perf-ws /tmp/perf-state

# ---- 执行入口与结果归一化（本仓库自有代码）-------------------------------------
COPY run.sh run_perf.py result_mapping.py /runner/

# ---- vendored 工具（只读副本；本地改动见 tool/VENDORED.md）--------------------
COPY tool /runner/tool

# CRLF 归一到 LF：Windows 检出时 *.py / *.sh 可能带 CRLF，带 CRLF 的 shebang 在
# Linux 里会报 `/usr/bin/env: 'python3\r'`。在镜像里擦一遍比要求人人配 .gitattributes 稳。
RUN sed -i 's/\r$//' /runner/run.sh /runner/run_perf.py /runner/result_mapping.py \
 && find /runner/tool -type f -name '*.py' -exec sed -i 's/\r$//' {} + \
 && chmod 0755 /runner/run.sh \
 && chown -R ${RUNNER_UID}:${RUNNER_GID} /runner

# ---- ais_bench：先 CPU 版 torch，再装 ais-bench-benchmark ----------------------
# torch 单独先装的原因：PyPI 上的 x86_64 torch wheel 会拖 CUDA 全家桶（数 GB），
# 而本 Runner 只用 API 路径。装完 torch 后 ais_bench 的依赖检查会直接满足。
#
# **两条索引都要给**：只写 `--index-url ${TORCH_INDEX_URL}` 时，torch 的依赖
# （typing-extensions / filelock / fsspec …）也只能从 pytorch 索引找，那里某些版本
# 只有 sdist → pip 转去 build，而 build backend（flit_core）同样只在 PyPI 上，
# 于是 `No matching distribution found for flit_core<4,>=3.11` 直接构建失败（本机踩过）。
# `+cpu` 这个本地版本号 PyPI 上没有，所以主索引给 pytorch、补充索引给 PyPI 是安全的。
RUN python -m pip install \
      --index-url "${TORCH_INDEX_URL}" --extra-index-url "${PIP_INDEX_URL}" \
      "torch==${TORCH_VERSION}+cpu" \
 && python -m pip install --index-url "${PIP_INDEX_URL}" \
      --extra-index-url "${TORCH_INDEX_URL}" \
      "ais-bench-benchmark==${AIS_BENCH_VERSION}" \
      "pandas" "requests" "tqdm"

# 构建期自检（能红才有意义）：命令在、版本对得上、非 root 可写 /tmp、vendored 工具齐全。
# 上游 docker/build_image.sh 也是这么验的（它跑 `ais_bench --models … --search`）。
USER ${RUNNER_UID}:${RUNNER_GID}
RUN set -eu; \
    command -v ais_bench >/dev/null; \
    command -v curl >/dev/null; \
    ais_bench --help >/dev/null; \
    python -c "import ais_bench.benchmark as m, sys; \
v = getattr(m, '__version__', ''); \
print('ais_bench', v, 'python', sys.version.split()[0]); \
sys.exit(0 if v.startswith('3.1') else 1)"; \
    test -w /tmp/perf-ws; test -w /workspace/output; \
    test -f /runner/tool/prefix_bench.py; test -x /runner/run.sh; \
    python -c "import ast,sys; \
[ast.parse(open(p, encoding='utf-8').read(), p) for p in ('/runner/run_perf.py','/runner/result_mapping.py','/runner/tool/prefix_bench.py')]"; \
    id -u | grep -qx "${RUNNER_UID}"

WORKDIR /workspace

# 平台 Job Spec 的 command 也是 /runner/run.sh，二者等价（entry 是 exec form，§5.2）。
ENTRYPOINT ["/runner/run.sh"]
