# syntax=docker/dockerfile:1
# =============================================================================
# aisbench-acc —— AISBench 精度评测镜像
#
# 构建（CI 用，见 .github/workflows/runner.yml）：
#   docker build -f runners/aisbench-acc/build/Dockerfile -t <image> runners/aisbench-acc
# 构建上下文是 runners/aisbench-acc/ 本身（COPY 路径相对它）。
#
# 两条硬约束，改之前先读：
#
# 1) **多架构**。发布门禁要求同一 tag 同时有 linux/amd64 与 linux/arm64
#    （`.github/workflows/runner.yml` 用 `docker buildx imagetools inspect` 验）。
#    ais_bench 官方的合体镜像（含 NPU 驱动/算子）只有单架构，直接 FROM 它会让另一个
#    架构拉不到；所以这里用官方多架构基础镜像 python:3.10-slim-bookworm，pip 装 ais_bench。
#
# 2) **运行期零构建**（§6.2）。所有依赖在构建期装好并钉版本；容器启动后不 pip install、
#    不 clone、不下载模型。seed 由 Execution Profile 挂载。
#
# 运行身份：非 root 10001:10001（§13.2）。PSA restricted 下根文件系统只读，
# 只有 /workspace/output 与 /tmp 可写 —— 所以 HOME/缓存/工作目录全部指到 /tmp。
# =============================================================================
FROM python:3.10-slim-bookworm

# ais_bench 版本钉死（§6.2：镜像里不留浮动版本）。升级时改这里并同步 runner.yaml.version。
ARG AIS_BENCH_VERSION=3.1.20260630
# CPU 版 torch：精度评测不需要 GPU 推理，装 CPU 轮子可把镜像压到 ~1GB 量级并支持 arm64。
ARG TORCH_VERSION=2.14.1
ARG RUNNER_UID=10001
ARG RUNNER_GID=10001

# 国内/企业内镜像源可在构建时覆盖（不写死在 Dockerfile 里，便于不同 CI 环境复用）
ARG PIP_INDEX_URL=https://pypi.org/simple
ARG TORCH_INDEX_URL=https://download.pytorch.org/whl/cpu

ENV DEBIAN_FRONTEND=noninteractive \
    PYTHONUNBUFFERED=1 \
    PYTHONDONTWRITEBYTECODE=1 \
    PIP_NO_CACHE_DIR=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1 \
    LANG=C.UTF-8 \
    LC_ALL=C.UTF-8

# 只读根文件系统：把一切可写状态赶到 /tmp
ENV HOME=/tmp \
    XDG_CACHE_HOME=/tmp/.cache \
    XDG_CONFIG_HOME=/tmp/.config \
    HF_HOME=/tmp/hf \
    MPLCONFIGDIR=/tmp/matplotlib \
    TMPDIR=/tmp

# curl: AISBench 部分数据源用 curl 拉取；ca-certificates: HTTPS 校验。
# --no-install-recommends 控制体积；装完清 apt 缓存。
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
        ca-certificates \
        curl \
        bash \
        git \
    ; \
    rm -rf /var/lib/apt/lists/*

# 非 root 运行用户。uid/gid 固定 10001（§13.2）。
RUN set -eux; \
    groupadd --gid "${RUNNER_GID}" runner; \
    useradd --uid "${RUNNER_UID}" --gid "${RUNNER_GID}" \
            --home-dir /tmp --no-create-home --shell /bin/bash runner

# Python 依赖。分两步装：
#   - torch 从 pytorch 的 CPU 源拿（PyPI 上的 torch 是 CUDA 轮子，几百 MB 且无 arm64 精简版）；
#   - 其余从 PyPI 拿。
# 注意：装 torch 时必须**同时**给 torch 源和 PyPI 源——torch 的依赖（flit_core 等构建期依赖）
# 不在 pytorch 源里，只给 --index-url 会报 "No matching distribution found for flit_core"。
RUN set -eux; \
    python -m pip install --upgrade pip setuptools wheel; \
    python -m pip install \
        --index-url "${TORCH_INDEX_URL}" \
        --extra-index-url "${PIP_INDEX_URL}" \
        "torch==${TORCH_VERSION}+cpu"; \
    python -m pip install \
        --index-url "${PIP_INDEX_URL}" \
        "ais-bench-benchmark==${AIS_BENCH_VERSION}" \
        pandas \
        requests \
        tqdm

# Runner 自身代码。全部放 /runner（只读），运行期需要的可写目录在下面单独建。
COPY run.sh run_acc.py /runner/
# Windows 检出的 CRLF 会让 `#!/usr/bin/env bash` 变成 `bash\r`，启动即 "not found"。
# 构建期统一转 LF，避免依赖 .gitattributes 的覆盖率。
RUN set -eux; \
    sed -i 's/\r$//' /runner/run.sh /runner/run_acc.py; \
    chmod +x /runner/run.sh

# 运行期需要的目录：
#   /workspace/output      产物（平台挂载，必须可写）
#   /workspace/input       输入（平台挂载）
#   /benchmark/ais_bench/datasets  旧平台兼容的配置目录（默认走 /data，见 runner.yaml）
#   /tmp/aisbench-ws       work_path 默认值
#   /tmp/aisbench-state    其他可写状态
RUN set -eux; \
    mkdir -p \
        /runner \
        /workspace/output \
        /workspace/input \
        /benchmark/ais_bench/datasets \
        /tmp/aisbench-ws \
        /tmp/aisbench-state \
        /tmp/.cache /tmp/.config /tmp/hf /tmp/matplotlib \
    ; \
    chown -R "${RUNNER_UID}:${RUNNER_GID}" \
        /workspace /tmp/aisbench-ws /tmp/aisbench-state \
        /tmp/.cache /tmp/.config /tmp/hf /tmp/matplotlib \
    ; \
    chmod -R g+rwX /workspace /tmp/aisbench-ws /tmp/aisbench-state

# 构建期自检：镜像坏了要在构建阶段炸，而不是等到线上 Task 跑到一半才炸。
# 以**运行身份**（非 root 10001）验证，才能发现「目录建了但 chown 漏了」这类问题。
USER ${RUNNER_UID}:${RUNNER_GID}
RUN set -eu; \
    command -v ais_bench >/dev/null; \
    ais_bench --help >/dev/null; \
    python -c "import ais_bench.benchmark as m, sys; \
v = getattr(m, '__version__', ''); \
print('ais_bench', v, 'python', sys.version.split()[0]); \
sys.exit(0 if v.startswith('3.1') else 1)"; \
    python -c "import ast; ast.parse(open('/runner/run_acc.py', encoding='utf-8').read())"; \
    test -x /runner/run.sh; \
    test -w /tmp/aisbench-ws; \
    test -w /workspace/output; \
    id -u | grep -qx "${RUNNER_UID}"

WORKDIR /workspace

# exec 形式，无 shell（D-66：平台给的是空 argv，参数一律走 env/输入文件）
ENTRYPOINT ["/runner/run.sh"]
