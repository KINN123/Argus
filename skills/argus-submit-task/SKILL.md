---
name: argus-submit-task
description: 在 Argus 平台端到端提交并跟踪一个评测 Task——PAT 与 Runner Secret 边界、发现 Runner、组装 manifest（deploy XOR service）、dry_run、提交 202、等待终态、取报告与产物；含 Runner 输入双模式。
---

# 提交 Task（端到端）

## 权威契约先读

`docs/agents/argus-playbook.md` 是**唯一**操作手册（公开契约、curl/MCP/CLI 三通道齐备）。
本技能只补「仓库里动手」的快速通道与易错点，契约细节一律以 playbook 与
`server/api/openapi.yaml` 为准。

## 先分清控制面令牌与 Runner Secret

- **OIDC 生产部署的控制面调用使用 Argus PAT**：让用户从 Web 的「访问令牌」入口创建，201 中的
  `ag_pat_…` 明文只显示一次；通过安全渠道注入 `AG_TOKEN` 或 CLI `--token`。提交、取消、重试至少需要
  `operator`。Bearer PAT 不需要 CSRF；不要索取或复用浏览器的 `ag_session` Cookie。
- **OAuth2 当前可能没有 PAT 的 Web 入口**：服务端接受 PAT，但不接受非 PAT 的 Bearer JWT。让维护者通过用户
  已登录会话 + CSRF 调 `POST /api/v1/tokens` 协助创建；不要把 Cookie 交给 Agent，也不要按 OIDC 的页面路径盲目操作。
- **dev subject 不是 PAT**：只有服务端明确为 `AG_AUTH_MODE=dev` 时才能用
  `Authorization: Bearer <subject>`；dev 模式也不消费 PAT。
- **Genet Open API Key 不是 Argus PAT**：`genet-deploy` / 其配对的 `genet-clean` 需要的是 Runner 环境变量
  `GENET_API_KEY`。**可以完全不写**：管理员已登记同名凭据引用（`POST /admin/secrets`，name=`GENET_API_KEY`，
  位置在 Runner 命名空间）时，平台在提交时自动绑定（平台默认绑定），202 应答的 `default_secrets` 会列出被
  绑定的变量名。要显式指定时，`secrets` 的键是环境变量名（必须同时是已登记的引用名），值是 Runner
  命名空间内的 `<Secret 名>/<key>`；不写 `gk_…` 明文，也不能拿 PAT 代替：

  ```yaml
  task:
    secrets:
      GENET_API_KEY: argus-genet/api-key
  ```

  平台把该 Secret 注入 deploy 与 clean；已登记的引用名可通过 `GET /api/v1/secrets` 发现。已有服务的
  `ENDPOINT_API_KEY` 等同样按 Runner `env` 声明走 Task `secrets`，不要把 Secret 值放进 input、日志或对话。

## 30 秒快速通道（本地 kind，且确认为 dev 鉴权）

```bash
API=http://127.0.0.1:8080
TOKEN=dev
# 1. 发现 Runner（默认每个 name 只回最新版本）
curl -sS "$API/api/v1/runners" -H "Authorization: Bearer $TOKEN"
# 需要查历史版本时；提交体仍分别写 runner 与 version 字段
curl -sS "$API/api/v1/runners?include_retired=true" -H "Authorization: Bearer $TOKEN"
# 2. 预检（不落库）→ 3. 提交 → 202
curl -sS -X POST "$API/api/v1/tasks?dry_run=true" -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/yaml" --data-binary @task.yaml
curl -sS -X POST "$API/api/v1/tasks" -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/yaml" --data-binary @task.yaml
```

等待终态与取结果（SSE / 轮询 / report / bundle / 日志）照 playbook §4–§5，不重复。

## Manifest 硬规则（错了就是 400，逐条都实测过）

- **deploy XOR service 二选一**：都给或都不给都拒绝；`service.url` = 外接已有服务，不部署。
- **clean 由 deploy Runner 的声明决定**：只有所选 deploy Runner 声明了 `clean_runner` 时才注入 clean。
  当前 `genet-deploy` 声明了 `genet-clean`；`exist-deploy` / `mock-deploy` 不创建待拆资源、没有该声明，
  静态 `service` 也不注入 clean。不要把 deploy/clean 手写进 `runners[]`，也不要在提交体另加 clean 块。
- **版本是精确的 `name@version` 语义，不是一律追 latest**：Manifest 分为 `runner: <name>` 与
  `version: <version>`。默认目录只显示 latest，但同名多版本和退役行仍保留在注册表；历史 Task 继续按
  `name@version` 解析，新提交也可显式引用已登记的旧版本。不要为了让提交通过而擅自改成 latest。
- **runners 可为 0（D-77）**：只提交服务来源 + precheck（auto）/ clean，用于验证服务能否启动；
  上限 200 不变。管道永远非空——deploy/precheck/clean 由平台按条件注入。
- **不幂等（D-37）**：没有幂等键，超时重发就是两个 Task；防重复先查
  `GET /api/v1/tasks?submitter=<你>`。
- **jsonl 输入（D-67）**：每行一个完整 JSON 对象；**行尾换行合法**（服务端逐行 trim 跳空行）；
  跨行美化 JSON 不是 JSONL（Web 端校验器会给「格式化」一键救回）。单条 ≤64 KiB。
  字段类型/required 按 Runner 的 `parameters` 校验，带行号报 `detail.issues[].line`。
- **argv 恒空（D-66）**：manifest 没有 `args`，业务输入全走 `input` 原文。
- 终态只有 `succeeded / failed / service_unavailable / canceled`；`retryable=true` 的错误码才可自动重试，
  整 Task `retry` 是唯一平台内重试入口（fresh deploy，新 attempt）。

## Web UI：Runner 输入双模式（D-88 / D-90）

- 服务来源按已注册的 deploy Runner 渲染（常见 Genet / Mock / 已有服务）；clean 是否出现仍由
  `clean_runner` 决定，页面不会让用户另写 clean 提交项。
- 业务 Runner 满足 `input_format=jsonl` 且 `parameters` 非空时，可在 **结构化 / 原始 JSONL** 两种模式间切换。
  结构化模式支持多记录编辑，展开后是一条记录一行的表格；原始模式直接编辑 JSONL。两种模式读写的是
  **同一个 `runners[].input` 原文**，编辑实时同步，不增加 API 字段，也不是两种提交类型。
- JSONL 无法解析时不能切到结构化，应先在原始模式修正；没有 parameters 的 JSONL，以及 YAML / text Runner，
  仍使用对应的原文编辑器。deploy Runner 的单行参数表单是既有特化界面，不要与业务 Runner 的多记录双模式混为一谈。
- **YAML Runner 声明了 `input_view` 时（D-90，当前只有 `genet-deploy` 的 `uc-stack-v3`）**，同样提供
  **结构化 / 原始 YAML** 两种模式：默认是原文 YAML；结构化模式给角色列表与方案关系表单，其余字段走通用字段树。
  读写的是同一个 `deploy.input` 原文；原文解析失败、顶层不是映射或 `roles` 不是列表时**不能**切到结构化。
  语义、注释、锚点与键序不丢，但**字节级格式不保证**（重新序列化会重排缩进与引号）——需要逐字节控制时请留在原文模式。
  镜像字段可从镜像仓（`GET /api/v1/images` / `/images/tags`）选择；镜像仓不可用时退回手填，不影响提交。

## 常见提交期错误

| 现象 | 原因与处理 |
|---|---|
| `VALIDATION_ERROR` issues[].line 指着 input | jsonl 语法/类型错，按行号修 |
| `RUNNER_NOT_FOUND` | 精确的 name/version 未登记，或把 deploy/clean 手填进了 `runners[]`；先查默认目录，需要旧版本再查 `include_retired=true`，不要盲目换 latest |
| `EXPORT_KEY_CONFLICT` | 两个 runner 导出同名 key，改名或砍一个 |
| `TASK_TOO_LARGE` | runners > 200，拆 Task |
