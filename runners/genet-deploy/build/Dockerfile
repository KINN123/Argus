# Argus 内置 Runner: service-deploy —— 镜像构建定义
#
# 最小运行依赖：bash / curl / jq / CA 证书 + values-check（Go 编译的 values 预检解析器，见多阶段段）。
# 平台调用唯一入口 /runner/run.sh（ARCHITECTURE §5.2，runner.yaml 的 entry 数组指向它）。
#
# 构建上下文 = Runner 目录（不是本文件所在目录）：
#   cd runners/service-deploy
#   TAG=1.0.0
#   docker build -f build/Dockerfile -t registry.dev.huawei.com/argus/service-deploy:${TAG} .
#   docker push registry.dev.huawei.com/argus/service-deploy:${TAG}
# 本地联调 tag：docker build -f build/Dockerfile -t argus-service-deploy:dev .
# 构建由 CI 执行（§6.2）；runner.yaml 的 image 写产物引用即可（tag / digest 均可，§5.6）。
#
# APK_MIRROR 仅是网络环境旋钮（默认官方 CDN，等于不改源）：
#   docker build --build-arg APK_MIRROR=https://mirrors.tuna.tsinghua.edu.cn/alpine ...
# CI（内网/镜像源可达时）无需传它。

ARG APK_MIRROR=https://dl-cdn.alpinelinux.org/alpine

# 多阶段第 1 段：把 values 预检解析器（Go YAML 子集，纯标准库零第三方依赖）
# 编译成静态二进制塞进镜像（issue #244）。自检在构建期执行——解析器坏了直接
# 构建失败，不会带着坏预检发版。golang 基础镜像与平台 server 同版本（1.25）。
FROM golang:1.25-alpine AS valuescheck
COPY values-check.go selftest.go /src/
WORKDIR /src
RUN CGO_ENABLED=0 go build -trimpath -o /out/values-check values-check.go selftest.go  && /out/values-check --self-test

FROM alpine:3.20
ARG APK_MIRROR=https://dl-cdn.alpinelinux.org/alpine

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
COPY --from=valuescheck /out/values-check /runner/values-check
RUN chmod 0755 /runner/run.sh /runner/values-check

# 非 root 运行。挂载目录属主需由挂载方保证：
#   平台 K8s Executor -> securityContext.fsGroup: 10001
#   自己 docker run    -> -u "$(id -u):$(id -g)" 或 chown
USER 10001:10001

WORKDIR /workspace
# /runner 进 PATH：run.sh 用 command -v 探测同目录的 values-check（issue #244）。
ENV TZ=Asia/Shanghai     PATH="/runner:${PATH}"

# 与 runner.yaml 的 entry 数组一致（唯一权威是 runner.yaml，§5.2）。
ENTRYPOINT ["/runner/run.sh"]
