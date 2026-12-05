---
name: argus-develop-runner
description: 开发/适配一个 Argus Runner——runners/ 目录结构、runner.yaml 全字段契约、平台注入的环境变量（AG_PARAMS_FILE/AG_OUTPUT_DIR 等）、退出码与产物三选一、exports/consumes、版本钉死规则、镜像构建与注册流程。
---

# 开发适配 Runner

## 目录布局（一个 Runner 一个目录）

```
runners/<name>/
  runner.yaml        # 契约声明（注册表的内容 sha 源之一；version 就是镜像 tag）
  run.sh             # 入口脚本（entry 指向它）
  build/Dockerfile   # 唯一发布镜像；runner.yml 在 runners/** 变化时发布（tag = runner.yaml.version）
  run-local.sh       # 可选：本地联调
  tests/ tool/       # 可选
```

**最佳参考样本：`runners/mock-deploy/`**（runner.yaml 与 run.sh 每个字段都有规约条目注释）；
规格权威是 `design/impl/execution.md`（§5 调用契约 / §6 资源 / §7 策略 / §12.4 环境变量）。

## runner.yaml 必须知道的字段

- `role`：**用户只能注册 `test` / `pre_check`**——`deploy` / `clean` 仅内置（注册直接拒绝）。
  clean 阶段的配对靠 deploy 类 runner 声明 `clean_runner`，且必须解析到 role=clean 的 runner。
- `on_failure`：`pre_check` 必须 `abort_task`（否则拒绝注册）；业务 runner 可 `continue`。
- `entry`：exec form 数组，平台直接 exec、**不经 shell、不追加 argv**（D-66）。
- `input_format`：`jsonl`（平台做语法+结构校验，parameters 是 schema）/ `yaml` / `text`（只校语法，parameters 必为 []）。
- `placeholder`：**必须与 input_format 同格式且逐行合法（D-67）**——jsonl 每行一个完整 JSON 对象，
  可以是多行多记录；不要跨行美化一个对象。官方示例复制进 UI 就要能过校验，否则就是 bug（踩过）。
- `exports` / `consumes`：组合期闭合校验（§5.12），下游 consumes 必须被上游 exports 或
  service/deploy 导出闭合，否则提交 400。
- `resources.shm`（可选）：/dev/shm 大小（K8s quantity，如 `"8Gi"`）——渲染成 memory-backed
  emptyDir 挂 `/dev/shm`（docker `--shm-size` 语义）。**是卷不是算力**：不进 requests/limits；
  不声明 = K8s 默认 64Mi。dataloader 多 worker / NCCL / vLLM 这类吃共享内存的负载建议显式给。
- `env`：**声明不是绑定**。值来源优先级：Task 级 env > 上游 exports > 本声明 default；
  `required+secret` 的要在 Task 级 `secrets` 给引用名。

## 平台注入的环境变量（执行层强制，§12.4）

| 变量 | 含义 |
|---|---|
| `AG_TASK_ID` / `AG_ATTEMPT` / `AG_RUNNER_SEQ` | 身份三元组 |
| `AG_PARAMS_FILE` | 输入文件绝对路径（缺省 `/workspace/input/params.jsonl`） |
| `AG_OUTPUT_DIR` | 产物目录（`/workspace/output`，必须写这里才会被收集） |
| `AG_SERVED_URL` / `AG_SERVED_MODEL_NAME` / `AG_MODEL_PATH` / `AG_DEPLOY_REF` | deploy 四件套导出，测试类 runner 直接消费 |
| `TZ`、`HOME=/tmp` | 强制覆写 |

`args` 恒为空数组。固定挂载包括 input（只读）、output（RW subPath）、`/tmp` 与可选 `/dev/shm`；
平台级 `shared_mounts` 和 `runner.yaml.mounts` 还可注入 PVC 挂载，权限按各自 `readOnly/read_only` 声明。
不允许通过 Runner 声明任意 hostPath。

## run.sh 契约

- 输入三通道（§5.3）：`--params-file` > `$AG_PARAMS_FILE` > `/workspace/input/params.jsonl`；空输入可以合法（参数全走缺省）。
- 产物写 `$AG_OUTPUT_DIR`：**test / pre_check 的 result.json / result.html / result.csv 三选一，且至少一个
  大于 0 字节**（D-74；三个全缺或三个全为 0 字节都 = `RESULT_MISSING`）；`logs/` 目录；deploy 类另写
  `deploy-state.json`（temp+rename 原子写，schema 必须能过 `server/internal/deploystate.Parse`）与 `exports.env`。
  deploy / clean 没有三选一产物要求。
- **退出码（§5.8）**：0 成功；1 业务失败（终态 FAILED）；2 参数/输入错误。无运行时重试（D-69）。
- 日志到 stdout/stderr，平台落盘；**不要打印凭据**。

## 版本与注册（最容易翻车的两条）

- **任何内容变化（含 description/placeholder/display_name）都必须 bump `version`**——注册表按
  name+version 钉内容 sha（normalize(runner.yaml)+normalize(entry 文件)），同版本不同内容启动即拒
  （`RUNNER_VERSION_PINNED`）。**镜像 tag 就是 runner.yaml.version**——镜像随平台 tag 由
  release.yml 一次构建（仅此一个 tag；CI 不设镜像字节级的钉死闸——基础镜像漂移的重建不再
  卡死发版，内容一致性由注册表把关），升了版本、下一次发版才有新镜像 tag。`image:` 保持
  `ghcr.io/...:<version>` 默认引用，不回填 digest；内网换仓库/钉 digest 用部署侧 values
  （`runners.imageOverrides`，execution §10），不改 yaml。
- **注册 = argusd 启动时扫描 runners/ 目录落库（K-3），无运行时注册**。新 runner = 建目录 +
  重启 argusd（本地 kind 重灌动线见 `argus-local-dev` 技能）；镜像随下一次发版 tag 产出，
  本地联调先 `deploy/docker/build-push.ps1 -Component runner:<name>` 自建。

## 集群侧约束

- PSA restricted：镜像必须非 root（runAsNonRoot + seccomp + caps drop），否则 Pod 起不来。
- NetworkPolicy default-deny：要连的端口必须有放行策略（参考 mock-llm-allow-ingress）。
- `resources.gpu` 用 `nvidia.com/gpu` 计数；纯探测类 runner 给 `100m/64Mi` 就够。
- 本地把镜像灌进 kind 节点：优先用 `deploy/docker/build-push.ps1 -KindCluster argus`，或用
  `deploy/kind/load-image.ps1`（ctr-import）。**若** Git Bash/沙箱直接运行 `kind.exe` 报 pipe permission denied，
  再用 `pwsh -NoProfile -File` 执行脚本；这不是所有 Git Bash 环境的通用限制。完整重灌见 `argus-local-dev`。

## 验收动线与真实测试入口

`runner.yml` 在 PR 上只做镜像构建与 `entry[0]` 可执行检查，**不跑 Runner 的真实测试**；不能用 CI 构建成功代替验收。
先从仓库根跑平台侧契约测试（测试名已对照当前源码）：

```bash
cd server
go test ./internal/registry -run '^TestRepoRunnersDirLoads$' -count=1
go test ./internal/report -run '^TestValidate_MissingThreeChoice$' -count=1
cd ..
```

再按**被改 Runner 自己**的 README 与 `tests/` 入口补行为测试，不编造全仓统一命令。当前已存在的入口包括：

```bash
# agentx：stub 离线冒烟，不需要真 agentx 或被测服务；需要 Python >= 3.11
bash runners/agentx/tests/smoke.sh

# genet deploy/clean：stub Genet；有 bash+curl+jq 时原生跑，否则脚本自动走 docker
bash runners/genet-deploy/tests/run_tests.sh
bash runners/genet-clean/tests/run_tests.sh

# aisbench-prefix：宿主直跑需 python3 + pandas + requests；容器跑法见其 README
bash runners/aisbench-prefix/tests/smoke.sh
```

`aisbench-sla/tests/smoke.sh` 设计为在其 stub 镜像中执行，不要直接在宿主照搬上面命令；按其 README 的
`Dockerfile.stub` 构建/运行步骤执行。其它 Runner 若提供 `run-local.sh`，按各自 README 准备 IMAGE、输入和服务后联调
（它只 run 不 build）；没有离线 `tests/` 或 `run-local.sh` 时，不宣称已有离线测试，仍需走平台 dry-run 与小参数真提交。

最后按顺序验收：

1. `runner.yaml` 逐字段对照 mock-deploy 样本；placeholder 按 `input_format` 校验，jsonl 要逐行是完整 JSON 对象。
2. 重启 argusd → `GET /api/v1/runners` 看到新版本；若查旧版本，加 `include_retired=true`。
3. `POST /tasks?dry_run=true` 过 → 小参数真提交 → 看该 runner 的 logs 与非空 result 产物。
4. 若改动涉及提交页，再按 `web/package.json` 跑 `pnpm --dir web test:fast`；全量用 `pnpm --dir web test`。
   当前双模式相关快档已包含 `jsonl-records` 与 `ux-runner-input-editor` 用例，不另造测试命令。
