# Argus Runner: sleep —— 镜像构建定义
#
# 只提供最小运行依赖：bash / jq（写 result.json 用）/ CA 证书 / 时区数据。
# 平台调用唯一入口 /runner/run.sh（ARCHITECTURE §5.2，runner.yaml 的 entry 数组指向它）。
#
# 构建上下文 = Runner 目录（不是本文件所在目录）：
#   cd runners/sleep
#   docker build -f build/Dockerfile -t ghcr.io/ucm-system/argus-runner-sleep:<runner.yaml.version> .
#
# 构建由 CI 执行（§6.2，runner.yml 按 runner.yaml.version 打 tag）；这里刻意不放构建脚本。
# 建议钉 digest：FROM alpine:3.20@sha256:<digest>
FROM alpine:3.20

RUN apk add --no-cache \
        bash \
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

# 非 root 运行（PSA restricted）。挂载目录属主由挂载方保证：
#   平台 K8s Executor -> securityContext.fsGroup: 10001
USER 10001:10001

WORKDIR /workspace
ENV TZ=Asia/Shanghai

# 与 runner.yaml 的 entry 数组一致（唯一权威是 runner.yaml，§5.2）。
ENTRYPOINT ["/runner/run.sh"]
