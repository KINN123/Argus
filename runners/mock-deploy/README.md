# mock-deploy（内置 deploy runner 的预设条目，D-80）

**本目录没有自己的镜像**——它是 [`runners/exist-deploy`](../exist-deploy/) 的预设：
同一镜像、同一实现，差别只在 `env` 里把平台常驻 mock 服务的地址与模型名预填好。
目录里的 `run.sh` 只是一行转交（`exec /runner/run.sh`），**不进镜像**，纯粹是注册表
校验的锚点（§5.6 步骤 3：entry 文件必须存在于 Runner 目录，且参与 content_sha）。

- 选中它**不需要填任何输入**（空输入合法，全部走 env 缺省）；
- 缺省接入点 = chart 内置的 `mock-llm`（`mockLlm.enabled`，Service 名固定 `mock-llm`）；
- 指向别的 OpenAI 兼容服务：填 `url` 参数或设 Task env `AG_ENDPOINT_URL`；
- 行为、退出码、导出四件套与 `exist-deploy` 完全一致（见其 README）。

## 为什么不再单独构建镜像

v1.1.x 时 mock-deploy 有一份自己的 `run.sh` + `build/Dockerfile`，与 exist-deploy 的
逻辑几乎逐行相同。D-80 把 mock 服务升级为平台常驻组件后，两者只差"缺省值"，
于是收敛成一个镜像（`ghcr.io/ucm-system/argus-runner-exist-deploy`）——
内网只需拉一个仓库，也不会再出现两份脚本漂移。

> 1.2.0 把目录里的 `run.sh` 一并删了，结果注册表校验「entry 文件必须存在于 Runner
> 目录」直接拒绝启动（K-3：content_sha 要覆盖 entry 文件，这是"跑的到底是哪个版本"
> 的可追溯性来源）。1.2.1 补回一行转交壳——镜像不变，只是目录合规。

历史 Task 仍按 `mock-deploy@1.1.x` 从注册表解析（旧镜像与旧 runner 行都保留），
新提交一律走 `mock-deploy@1.2.1`。
