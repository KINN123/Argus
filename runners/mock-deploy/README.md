# mock-deploy（内置 deploy runner 的预设条目，D-80）

**1.2.5 起有自己的独立镜像**（`ghcr.io/ucm-system/argus-runner-mock-deploy`，D-85 用户
裁决：解除与 exist-deploy 的「同镜像」约束）——逻辑拷贝自 [`runners/exist-deploy`](../exist-deploy/)
按预设裁剪：把平台常驻 mock 服务的**地址与模型路径**预填好（D-85 起**不再预填模型名**：
留空 = Runner 取 `/models` 首项，对内置 GPT-Zero 与任何 OpenAI 兼容实现都成立）。
目录里的 `run.sh` 是**真实现**（entry 即本体，进镜像、参与 content_sha）。

- 选中它**不需要填任何输入**（空输入合法，全部走 env 缺省）；`AG_MODEL_PATH` 缺省
  `/models/Qwen3-32B`——下游 aisbench-*/aiperf 靠它找 tokenizer 数 token，缺了会去连
  HuggingFace（离线必炸，t-20261202-13QR 实录）；`/models` 挂载下任意含 `tokenizer.json`
  的目录都行（不必与被测模型同名）；
- 缺省接入点 = chart 内置的 `mock-llm`（`mockLlm.enabled`，Service 名/端口固定
  `mock-llm:18080`；D-85 起实现为 GPT-Zero，`/models` 首项 gpt-3.5-turbo）；
- 指向别的 OpenAI 兼容服务：填 `url` 参数或设 Task env `AG_ENDPOINT_URL`；
- 行为、退出码、导出四件套与 `exist-deploy` 完全一致（见其 README）。

## 为什么恢复独立镜像（1.2.5 起，D-85）

1.1.x 时 mock-deploy 有自己的 `run.sh` + `build/Dockerfile`，与 exist-deploy 逐行几乎相同，
#131/D-80 为收敛漂移合并成了一个镜像。实践下来代价反过来了：**共享镜像让两边版本互相
绑架**——exist-deploy 每次内容变更（哪怕与 mock 无关），mock-deploy 都得跟着升版 + 重发 +
内网重建 ConfigMap（1.2.3→1.2.4→1.2.5 连锁就是这么来的）；而 mock 的预设语义
（AG_MODEL_PATH 缺省）还会漏进通用 runner 的契约。

1.2.5 起恢复独立镜像 `argus-runner-mock-deploy`：**逻辑拷贝自 exist-deploy（1.0.3 起）
按预设裁剪**——无 `--list-models` 模式（那是目录服务 D-81 的职责，由 exist-deploy
镜像承载）；行为契约保持一致（探 `/models` → 写 deploy-state → 导出四件套；
不校验已填的模型名、404 按分支处置，见 exist-deploy README 的行为矩阵）。

> 独立脚本不等于放任漂移：两份脚本的行为矩阵以 exist-deploy README 为权威对齐，
> `registry_test` 断言 mock-deploy 必须是独立的 `argus-runner-mock-deploy` 镜像
> （防止有人又把 image 指回 exist-deploy）。

> 1.2.0 把目录里的 `run.sh` 一并删了，结果注册表校验「entry 文件必须存在于 Runner
> 目录」直接拒绝启动（K-3：content_sha 要覆盖 entry 文件，这是"跑的到底是哪个版本"
> 的可追溯性来源）。1.2.1 补回一行转交壳；1.2.5 起是**真实现**（独立镜像，entry 即本体）。

> 1.2.3（D-85）删掉 `AG_ENDPOINT_MODEL` 预设值：模型列表属于 mock 实现而非平台契约，
> 钉 `mock-llm`（旧 Go mock）或 `deepseek-r1`（#187，gpt-zero）都会在换实现时
> `DEPLOY_FAILED: model_not_found`。**改 runner.yaml 内容必须同步升 version**——
> Task 钉 `name@version`、retry 不重解析，不升版本 = 服务修好了 retry 依旧失败。

历史 Task 仍按 `mock-deploy@1.1.x` 从注册表解析（旧镜像与旧 runner 行都保留），
新提交使用 `mock-deploy@<version>`（`<version>` 取当前 `runner.yaml.version`；独立镜像为
`ghcr.io/ucm-system/argus-runner-mock-deploy:<version>`；1.2.4 及更早的行引用的是
exist-deploy 共享镜像，历史行为不变）。
