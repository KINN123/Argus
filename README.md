# Argus

> 云原生、轻量化、AI Agent 友好的 **LLM 服务评测编排平台**（原名 TestPlane）。

Argus 把“部署或接入服务 → 严格串行的 Runner 管道 → 报告、日志与产物归档”串成一条可追溯流水线。仓库包含控制面、Web UI、REST API、CLI、MCP Server、Runner、Helm Chart 与设计文档；不再只是设计或原型阶段。

## 当前能力

| 能力 | 说明 | 入口 |
|---|---|---|
| Task 编排 | `deploy` 与兼容路径 `service` 二选一；Runner 严格串行，支持预检、取消、整 Task 重试和清理重放 | `server/internal/orchestrator/` |
| 服务接入 | `genet-deploy`、`exist-deploy`、`mock-deploy`；clean 由 deploy Runner 的 `clean_runner` 声明决定 | `runners/` |
| Runner Registry | 启动与周期扫描 `runner.yaml`，版本内容钉死；输入支持 JSONL、YAML、text | `server/internal/registry/` |
| Kubernetes 执行 | Job 渲染、Execution Profile、共享挂载、日志与产物采集、失败观测 | `server/internal/executor/` |
| Web 控制台 | 提交、列表、详情、报告、日志、文件与管理面；Runner 输入支持紧凑结构化编辑和展开原文编辑 | `web/` |
| Agent 接口 | REST + SSE、`argus` CLI、13 个 MCP 工具；PAT 机器凭据与统一 RBAC | `server/cmd/argus/`、`server/internal/mcp/` |
| 结果工作区 | `result.json/html/csv` 三选一、Runner 日志、产物清单、单文件与 zip bundle 下载 | `server/internal/report/` |
| 部署与交付 | Helm 是受支持的生产部署形态；kustomize 清单用于本地 kind 调试 | `deploy/` |

平台只编排和记录事实：测试算法归 Runner，资源调度归 Kubernetes/Volcano，Genet 操作由内置 deploy/clean Runner 执行。平台不替 Agent 做 Gate 判定。

## 从哪篇文档开始

| 目的 | 文档 |
|---|---|
| 本地跑起来 | [本地 kind 手册](docs/runbook/local-kind.md) 或 [Helm Chart 本地验证](deploy/charts/argus/README.md#6-本地验证kind) |
| 生产部署与 OIDC | [Helm Chart 指南](deploy/charts/argus/README.md) |
| Agent 获取 PAT、提交 Task、取结果 | [Agent 操作手册](docs/agents/argus-playbook.md) 与站点 `/llms.txt` |
| 开发 Runner | [Runner 开发技能](skills/argus-develop-runner/SKILL.md) 与 [endpoint-probe 示例](runners/endpoint-probe/) |
| 理解架构与契约 | [设计阅读路径](design/views/README.md)、[ARCHITECTURE](design/ARCHITECTURE.md)、[GLOSSARY](GLOSSARY.md) |
| 评审用说明 | [总体设计](docs/design/overall-design.md)、[Runner 设计](docs/design/runner-design.md) |

术语统一使用根目录 [GLOSSARY.md](GLOSSARY.md)；Task / Runner / attempt / `AG_*` 等名称不要沿用旧 v1 叫法。

## 本地快速开始

前置条件：Docker、kind、kubectl、Helm、PowerShell，以及构建脚本所需的工具。所有命令在仓库根目录执行。

Helm + kind 的镜像构建入口：

```powershell
# 构建控制面（内嵌 Web）并导入名为 argus 的 kind 集群；同时生成 values-kind.yaml 使用的 kind-local tag。
pwsh deploy/docker/build-push.ps1 -Component server -Tag kind-local -KindCluster argus

# 需要内置 GPT-Zero mock 服务时再构建 mock 镜像。
pwsh deploy/docker/build-push.ps1 -Component mockllm -Tag kind-local -KindCluster argus
```

随后按 [Helm Chart 本地验证](deploy/charts/argus/README.md#6-本地验证kind) 创建数据库与 Secret、安装 `values-kind.yaml`。如果调试的是 `deploy/k8s` kustomize 清单，则改走 [本地 kind 手册](docs/runbook/local-kind.md) 的专用镜像标签与 apply 流程；**两种安装方式不要混在同一 namespace**。

安装完成后端口转发并验证：

```bash
kubectl --context kind-argus -n argus-helm port-forward svc/argus 8080:8080
curl -sS http://127.0.0.1:8080/healthz
curl -sS http://127.0.0.1:8080/readyz
curl -sS http://127.0.0.1:8080/api/v1/me -H 'Authorization: Bearer dev'
```

`Bearer dev` 只适用于 chart 的本地 `AG_AUTH_MODE=dev` 配置，且 dev 模式下身份都是 admin；不要用于共享或生产环境。

## 给 Agent / CLI / MCP 使用

OIDC 生产部署中，用户登录 Web 后可在顶栏用户菜单的「访问令牌」里创建 `ag_pat_…` PAT。明文只显示一次；写操作至少需要 `operator` 角色。Agent 不应索取浏览器 Cookie。

```bash
export AG_BASE_URL='https://<argus-host>'
# AG_TOKEN 由用户通过安全渠道注入。
argus runners
argus submit -f task.yaml --json
argus wait "$TASK_ID" --follow
```

REST 前缀是 `/api/v1`，静态机器入口为 `/openapi.yaml` 与 `/llms.txt`。详细的密钥区分、Manifest、SSE、错误处理和产物下载见 [Agent 操作手册](docs/agents/argus-playbook.md)。

> Genet Open API Key 不是 Argus PAT，不要把 `gk_…` 明文写进 Manifest。管理员登记同名凭据引用后（管理台 → 凭据引用），`GENET_API_KEY` 由平台在提交时**自动绑定**，Task 无须手填；要显式指定时 `secrets` 写 `GENET_API_KEY: <Secret名>/<key>`（执行层渲染 secretKeyRef）。

## Runner 契约速览

一个 Runner 一个目录，最少包含 `runner.yaml` 与 entry：

```text
runners/<name>/
  runner.yaml        # role / version / entry / input_format / parameters / env / exports / consumes
  run.sh             # 示例入口；实际文件名由 runner.yaml.entry 指定
  build/Dockerfile   # 需要独立发布镜像时提供
  run-local.sh       # 可选的本地联调入口
```

关键规则：

- `entry` 是 exec form 数组，平台不经 shell、不追加 argv；业务输入走 `AG_PARAMS_FILE`。
- JSONL 每行一个完整 JSON 对象，平台按 `parameters` 校验类型与 required；YAML/text 只做相应语法检查，语义归 Runner。
- 平台注入 `AG_TASK_ID`、`AG_ATTEMPT`、`AG_RUNNER_SEQ`、`AG_OUTPUT_DIR` 等环境变量；服务公共参数由 deploy/service 一处导出。
- 结果写入 `AG_OUTPUT_DIR`，`result.json`、`result.html`、`result.csv` 至少有一个且非空；可另写 `raw/`、`logs/`、`exports.env`。
- 任何 Runner 内容变化都要提升 `runner.yaml.version`；同一 `name@version` 不允许指向不同内容。
- 用户 Runner 只能声明 `test` / `pre_check`；`deploy` / `clean` 仅内置。

完整规范以 [ARCHITECTURE](design/ARCHITECTURE.md) 和 [执行层方案](design/impl/execution.md) 为准。

## 仓库结构

```text
server/
  api/openapi.yaml   唯一机读 API 契约
  cmd/argusd/        控制面二进制
  cmd/argus/         CLI 与内嵌 MCP Server
  internal/          API、编排、执行、Registry、MCP、存储与报告
web/                 Web UI；public/llms.txt 是 Agent 入口
runners/             内置与评测 Runner，一个目录一个 Runner
deploy/              Docker、Helm Chart、kind/kustomize 清单
design/              架构裁决、4+1 视图与实现方案
docs/                操作手册、Agent 指南、runbook 与评审说明
skills/              提交 Task、开发 Runner、本地环境、发版的操作技能
tools/               契约检查与测试工具
scripts/             开发、E2E 与维护者自动化脚本
```

## 设计与契约纪律

- [ARCHITECTURE.md](design/ARCHITECTURE.md) 记录设计裁决；[design/views/](design/views/) 给出状态机、数据、API 等细化视图；[design/impl/](design/impl/) 记录实现方案。
- 状态机、数据表和 API 变更必须同步对应设计文档与 `server/api/openapi.yaml`。
- `web/public/openapi.yaml` 是构建时分发副本，由 `make sync-spec` 从唯一契约同步，不单独维护。
- 历史 release、research 与验收快照用于记录当时证据，不代表当前能力；当前使用入口以本 README 和通用 runbook 为准。

## 协作

所有改动走分支 + PR，不直接推送 `main`。流程、检查项与合入方式见 [CONTRIBUTING.md](CONTRIBUTING.md)。

- 文档 PR 说明对应的当前行为或设计章节；不要混入无关格式化。
- 通用文档不得写死个人绝对路径、临时任务 ID、本机密钥 preview 或某台机器的现场状态。
- 不提交运行产物、日志、凭据与临时文件；脚本和 Dockerfile 使用 LF。
