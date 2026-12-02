# Argus 内置 Runner: mock-deploy —— 平台常驻 mock 服务接入的镜像构建定义（D-80/D-85）
#
# 独立镜像（D-85 用户裁决 2026-12-02：解除与 exist-deploy 的「同镜像」约束——
# mock 仅仅只是预填，逻辑拷贝自 exist-deploy 按预设裁剪：无 --list-models 模式，
# env 预填含 AG_MODEL_PATH 缺省）。升级 exist-deploy 不再牵动本镜像重发。
#
# 构建上下文 = Runner 目录（不是本文件所在目录）：
#   cd runners/mock-deploy
#   TAG=1.2.5
#   docker build -f build/Dockerfile -t ghcr.io/ucm-system/argus-runner-mock-deploy:${TAG} .
# 本地联调 tag：docker build -f build/Dockerfile -t argus-mock-deploy:dev .
#
# APK_MIRROR 仅是网络环境旋钮（默认官方 CDN，等于不改源）：
#   docker build --build-arg APK_MIRROR=https://mirrors.tuna.tsinghua.edu.cn/alpine ...

ARG APK_MIRROR=https://dl-cdn.alpinelinux.org/alpine
FROM alpine:3.20
ARG APK_MIRROR

RUN sed -i "s|https://dl-cdn.alpinelinux.org/alpine|${APK_MIRROR}|g" /etc/apk/repositories \
 && apk add --no-cache \
        bash \
        curl \
        jq \
        ca-certificates \
        tzdata \
 && addgroup -g 10001 runner \
 && adduser  -D -u 10001 -G runner -s /sbin/nologin runner \
 && mkdir -p /workspace/input /workspace/output /runner \
 && chown -R 10001:10001 /workspace /runner

# 相对于构建上下文（= Runner 根目录）
COPY run.sh /runner/run.sh
RUN chmod 0755 /runner/run.sh

# 非 root 运行。挂载目录属主需由挂载方保证：
#   平台 K8s Executor -> securityContext.fsGroup: 10001
#   自己 docker run    -> -u "$(id -u):$(id -g)" 或 chown
USER 10001:10001

WORKDIR /workspace
ENV TZ=Asia/Shanghai

# 与 runner.yaml 的 entry 数组一致（唯一权威是 runner.yaml，§5.2）。
ENTRYPOINT ["/runner/run.sh"]
