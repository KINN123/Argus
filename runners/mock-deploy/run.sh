#!/bin/bash
# =============================================================================
# Argus 内置 Runner: mock-deploy —— exist-deploy 的预设条目（role: deploy，D-80）
#
# 本目录**不单独构建镜像**：与 exist-deploy 同一镜像（runner.yaml.image），Pod 跑的
# 入口是镜像里的 /runner/run.sh（exist-deploy 的实现）。这个文件只是注册表校验的锚点：
# §5.6 步骤 3 要求 entry[0] 的文件存在于 Runner 目录，且 content_sha = sha256(runner.yaml
# + entry 文件) —— 「跑的到底是哪个版本」靠它可追溯（K-3）。没有它 argusd 启动即拒：
#   entry file "/runner/run.sh" must exist in the runner directory
#
# 之所以不把 exist-deploy/run.sh 复制过来：那会让两份脚本漂移（#131 收敛的正是这个）。
# 镜像里只有一个 /runner/run.sh，这里再写一份没有意义；留一行说明 + 直接转交，
# 内容变化（如升级预设口径）时照常升 runner.yaml.version。
# =============================================================================
set -euo pipefail
exec /runner/run.sh "$@"
