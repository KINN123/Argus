# Argus Agent 全闭环操作手册（playbook）

> 读者：要在 Argus 上自主提交评测、等待结果、取报告、处理失败的 Agent（LLM 或自动化脚本）。
> 本手册只使用**公开契约**：`server/api/openapi.yaml`（站点静态镜像 `/openapi.yaml`）、
> `GLOSSARY.md`（术语与 v1→v2 映射）、`design/ARCHITECTURE.md`（附录 A result.json / 附录 D 错误码）。
> **Agent 没有特权路径**——与 Web UI / CLI 走同一套 REST 与鉴权（ARCHITECTURE §11.5）。
>
> 所有 curl 示例假定：`$API` 是控制面地址（对应 CLI 的 `AG_BASE_URL`）、`$TOKEN` 是 Bearer 令牌
> （对应 CLI 的 `AG_TOKEN`）。每个步骤末尾给出对应的 MCP 工具与 `argus` CLI 子命令。

## 0. 先向用户确认地址与密钥

**OIDC 生产部署（D-83，PAT）**：告诉用户登录 Argus Web，在顶栏用户下拉的「访问令牌」入口创建 PAT。
201 应答里的 `token` 字段（`ag_pat_…`）**只出现一次**，之后只能看到 preview；让用户立即把它安全注入
`AG_TOKEN`，或通过自己的 Secret 管理工具提供给 CLI `--token`。令牌可随时吊销，TTL 上限默认 90 天。
提交、取消、重试等写操作至少需要 `operator`；`viewer` 只能读。Bearer 调用不需要 CSRF 头。

- 401：检查控制面地址、令牌完整性、过期与吊销状态；不要原样重试。
- 403：检查用户角色；需要写操作时请用户换用具备 `operator` 及以上角色的账号创建令牌。
- 不要抠 `ag_session` Cookie：它是浏览器会话，写操作还要 CSRF，不是应交给 Agent 的机器凭据。
- `AG_AUTH_MODE=oauth2` 的部署目前不一定在 Web 显示 PAT 入口。请让管理员/维护者协助，通过用户已登录会话与
  CSRF 流程调用 `POST /api/v1/tokens`；不要索取 Cookie。OAuth2 只额外接受 PAT，不接受非 PAT 的 Bearer JWT。
- 本地开发只有服务端明确为 `AG_AUTH_MODE=dev` 时，才可使用 `Authorization: Bearer <subject>`（常见默认值
  `dev`）。dev subject 不是 PAT，dev 模式也不消费 PAT。

**Runner 所需密钥不是 Argus PAT**：

| 用途 | 怎么配置 | 不要做什么 |
|---|---|---|
| Genet 部署/拆除 | 平台已登记同名凭据引用时**不填**（提交应答 `default_secrets` 会列出自动绑定的变量）；显式指定时 `secrets` 写 `GENET_API_KEY: <Secret名>/<key>` | 不要把 `gk_…` 明文写进 Manifest，也不要拿 Argus PAT 代替 |
| 已有服务鉴权 | 按 Runner `env` 声明，在 Task `secrets` 中给 `ENDPOINT_API_KEY` 等写 `<Secret名>/<key>`（值为 Runner 命名空间内的 Secret 与 key） | 不在 input、日志或对话中回显 Secret 值 |
| OIDC/Session/控制面观测 | `AG_OIDC_CLIENT_SECRET`、`AG_SESSION_KEY`、控制面观测用 `AG_GENET_API_KEY` 由部署管理员配置 | 不要把它们当普通 Agent 用户令牌 |

CLI 全局选项放在子命令之前；通常直接设置环境变量最简洁：

```bash
export AG_BASE_URL="$API"
# AG_TOKEN 由用户通过安全渠道注入，不要在命令记录里打印它。
argus status "$TASK_ID" --json
```

## 0.1 自举入口

| 入口 | 地址 | 用途 |
|---|---|---|
| 机器契约 | `GET /openapi.yaml`（静态）或仓库 `server/api/openapi.yaml` | 全部端点、schema、错误码 |
| Agent 索引 | `GET /llms.txt`（静态） | 文档导航（playbook / GLOSSARY / runbook） |
| 平台能力开关 | `GET /api/v1/meta` | 版本与 features |
| 当前身份 | `GET /api/v1/me` | 确认鉴权生效 |

```bash
curl -sS "$API/api/v1/meta" -H "Authorization: Bearer $TOKEN"
```

## 1. 发现 Runner（提交前必做）

Runner 注册表由目录扫描落库（K-3：无运行时注册），**只读**。提交体里每个 `runners[].runner@version`
都必须命中这里，`execution.profile` 必须命中 `GET /api/v1/profiles`。

```bash
curl -sS "$API/api/v1/runners" -H "Authorization: Bearer $TOKEN"
curl -sS "$API/api/v1/runners/endpoint-probe" -H "Authorization: Bearer $TOKEN"
curl -sS "$API/api/v1/profiles" -H "Authorization: Bearer $TOKEN"
```

一个 Runner 投影里 Agent 要读的字段（附录 C v2）：

| 字段 | 怎么用 |
|---|---|
| `input_format` | `jsonl`：平台做语法 + 结构校验（`parameters` 是类型 + required schema）；`yaml` / `text`：只做语法校验，语义归 Runner，此时 `parameters` 必为 `[]` |
| `parameters` | jsonl 输入的字段 schema：`name` / `type` / `required`（提交期校验）；`default` / `minimum` / `description` 只是文档语义，平台不校验 |
| `placeholder` | 与 `input_format` 同格式的合法输入示例片段（UI 占位用，平台不解析）——Agent 照着它构造 `input` 最稳 |
| `exports` / `consumes` | 组合期校验依据：下游 runner 的 `consumes` 必须能被上游 `exports` 或 `service` / deploy 导出闭合（§5.12），否则提交 400 |
| `env` | Runner 声明读取的环境变量；`required: true` 且 `secret: true` 的要有来源——Task 级 `secrets` 显式给（值 = `<Secret名>/<key>`），或平台登记同名凭据引用后自动绑定（`default_secrets` 列出） |
| `entry` / `image` | 参考信息：argv 恒空（D-66），业务参数全部走 `input` |
| `latest` / `retired` / `orphaned` | 默认列表只回每个 name 的最新版本；`retired/orphaned` 行仍可按 name@version 引用历史 Task |

MCP：`argus_list_runners`。CLI：`argus runners`。

## 2. 组合提交体（Manifest v2）

顶层是嵌套 `task:`（D-40）；`deploy` 与 `service` **二选一**（都填或都不填都拒绝，D-27）；
`runners[]` 可为 0（D-77：只跑 deploy/precheck/clean，验证服务能否启动）、至多 200 条（§12.7）。字段只有
`name / runner / version / execution / input / on_failure / timeout_seconds`——
**没有** `args`（argv 恒空）、**没有** runner 级 `retry`（D-69）、**没有** `cleanup.policy`（D-70）。

```yaml
# task.yaml —— Genet 部署模式。runner/version 必须用第 1 步发现的已登记值替换。
task:
  name: qwen3-32b-daily
  deploy:
    runner: genet-deploy
    version: "<genet-deploy-version>"
    input: |
      replicaCount: 1
      model: Qwen3-32B
      model_path: /models/Qwen3-32B
      package_type: stack
  precheck: auto          # auto（默认）/ off / 显式对象（C-5.2）
  env:
    AG_GENET_BASE_URL: http://genet-backend.genet.svc:8080
    LOG_LEVEL: info
  # 可省略：平台登记同名凭据引用后自动绑定（default_secrets 列出）；显式时值是 <Secret名>/<key>
  secrets:
    GENET_API_KEY: argus-genet/api-key  # 永不回显值（C-10）
  runners:
    - name: accuracy-dataset-a
      runner: <discovered-test-runner>
      version: "<discovered-version>"
      execution:
        profile: k8s-npu
      on_failure: abort_task
      input: |
        {"dataset":"/data/dataset-a","limit":100}
```

`deploy` 当前是 `runner/version/input`，不是旧版 `provider/spec`。`genet-deploy` 声明了
`clean_runner: genet-clean`，所以平台会自动注入 clean；`exist-deploy` / `mock-deploy` 没有可拆除资源，
不声明 clean Runner，静态 `service` 也不会注入 clean。

已有服务接入（不部署）推荐使用 `exist-deploy`：

```yaml
  deploy:
    runner: exist-deploy
    version: "<exist-deploy-version>"
    input: |
      {"url":"http://10.0.0.10:8000/v1","model_name":"Qwen3-32B","model_path":"/models/Qwen3-32B"}
```

兼容路径 `service` 仍可使用，但新提交优先上面的显式 `deploy`：

```yaml
  service:
    url: http://10.0.0.10:8000/v1
    model_name: Qwen3-32B
    model_path: /models/Qwen3-32B
```

`input` 是**输入原文**：jsonl 按 Runner 的 `parameters` 逐行校验（类型 + required，带行号，D-67），
单条 ≤64 KiB；`on_failure` 只能取更严者（pre_check 必须 `abort_task`）。

### 2.1 部署 YAML 库：别每次重写 values（D-89）

`genet-deploy` 的 `deploy.input` 是一整份 values，平台内建了一份可复用的库（条目 = 序号 / 模型 / 框架 /
UCM / 机型 + 多版本 yaml）。要提交已知形态时，先取原文再塞进 `deploy.input`，别凭记忆重写：

```bash
# 列表（未归档，按序号升序；每条带 latest_version / version_count）
curl -sS "$API/api/v1/deploy-yamls" -H "Authorization: Bearer $TOKEN"
# 取某个版本的 yaml 全文（版本追加式不可变：同一 entry_id + version 永远是同一份原文）
curl -sS "$API/api/v1/deploy-yamls/<entry_id>/versions/<n>" -H "Authorization: Bearer $TOKEN" | jq -r .yaml
```

- 读 `viewer+`；写（建条目 `POST /deploy-yamls`、改元数据 `PATCH /deploy-yamls/{entry_id}`、追加版本
  `POST /deploy-yamls/{entry_id}/versions`、归档 `DELETE /deploy-yamls/{entry_id}`）要 `operator+`。
- 平台**不解析** yaml 语义（只做语法校验 + 100 KiB 上限）：取出来的原文仍要对照 Runner 的
  `description`（`GET /api/v1/runners/genet-deploy`）自检，缺 `service.role` / `roles[].http.ports`
  会被 runner 的 values 预检告警（1.0.12 起恒为 warn-only：只 WARN 继续部署，由 endpoint
  pending 节流告警与超窗兜底；`AG_DEPLOY_PRECHECK` 已废弃并被忽略，issue #306）。
- 版本不可变、条目只归档：想改 yaml 就追加新版本，不要指望原地覆盖。

## 3. 提交（不幂等！）

```bash
curl -sS -X POST "$API/api/v1/tasks" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/yaml" \
  --data-binary @task.yaml
```

- 成功：**202** `TaskAccepted`：`{task:{id,status,submitted_at,current_attempt}, runners[]}`
  ——`runners[]` 是**含注入行**（service-deploy / precheck / service-clean）的最终执行序。记住 `task.id`（形如 `t-20261110-0001`）。
- **不做幂等（D-37）**：没有幂等键、没有提交指纹；超时重发就是两个 Task。想防重复先
  `GET /api/v1/tasks?submitter=<你>&limit=...` 查一下再决定。
- 可选预检：`POST /api/v1/tasks?dry_run=true` → **200** `DryRunResult`（`valid` + `issues[]` + `resolved_preview`），不落库。

### 400 VALIDATION_ERROR：按 issues 修复重试

```json
{ "code": "VALIDATION_ERROR", "message": "Manifest 校验未通过", "retryable": false,
  "detail": { "issues": [ { "path": "runners[1].input", "code": "INPUT_TYPE_MISMATCH",
             "line": 2, "message": "第 2 行字段 input 期望 integer，实际 string" } ] },
  "trace_id": "..." }
```

处理循环：读 `detail.issues[].path`（`runners[2].input` 形式）与 `line`（jsonl 行号，从 1 起）→
对照第 1 步拿到的 `parameters` 修 Manifest → 重发。issue 级码常见：
`INPUT_JSON_SYNTAX`（逐行 parse 失败）、`INPUT_TYPE_MISMATCH`、`INPUT_REQUIRED_MISSING`、
`EXPORT_KEY_CONFLICT`（两个 runner 导出同名 key）。

MCP：`argus_submit_task`（支持 dry_run=true）。CLI：`argus submit -f task.yaml --json`。

## 4. 等待终态

终态集合：`succeeded` / `failed` / `service_unavailable` / `canceled`（v2 **没有**
`completed_with_errors`，其语义并入 `failed`，D-73）。

### 方式 A：轮询（简单可靠）

```bash
while :; do
  st=$(curl -sS "$API/api/v1/tasks/$TASK_ID" -H "Authorization: Bearer $TOKEN" | jq -r .status)
  case "$st" in succeeded|failed|service_unavailable|canceled) break ;; esac
  sleep 2
done
```

`TaskDetail` 同时给 `runner_counts`（`{total,pending,running,succeeded,failed,skipped,canceled}`）、
`attempts[]`（attempt 聚合行）与最新 attempt 的 `runners[]`（每个 runner 的状态、`status_reason` /
`waiting_reason`、`error`）——进度汇报与失败定位都用它，不必再查列表。

### 方式 B：SSE（推荐长等待）

```bash
curl -N "$API/api/v1/tasks/$TASK_ID/events" \
  -H "Authorization: Bearer $TOKEN" -H "Last-Event-ID: 0"
```

- 帧格式：`id: <seq>` + `event: <type>` + `data: {json}`；心跳 15s 一行 `: ping`。
- 事件类型：`submitted`、`state_changed`、`runner_started`、`runner_finished`、
  `exports_harvested`、`clean_finished`、`cleanup_failed`、`task_finished`、
  `report.written`、`resync_required`。
- **断线续传**：重连时带上最后收到的 `id` 作 `Last-Event-ID`，服务端从 `seq+1` 回放；
  越过 24h 窗口会先发 `resync_required`——此时整页重建（改用 `GET /tasks/{id}` + `events/history`）。
- 只发状态事实，不发日志正文、不发凭据（C-9.1）；日志走第 5 步的独立端点。
- JSON 形态补齐：`GET /api/v1/tasks/{id}/events/history?since_seq=<seq>&limit=200`（≤1000）。

MCP：`argus_wait_task`（SSE 优先、自动降级轮询，返回 `success|failed|canceled|timeout`，timeout 不是错误）。CLI：`argus wait "$TASK_ID" --follow`。

## 5. 取结果

```bash
# 机器可读报告（终态后异步生成；未就绪 404 + Retry-After，照它重试）
curl -sS "$API/api/v1/tasks/$TASK_ID/report"     -H "Authorization: Bearer $TOKEN"
# 人类可读 Markdown
curl -sS "$API/api/v1/tasks/$TASK_ID/report.md"  -H "Authorization: Bearer $TOKEN"
# 一次性打包全部产物（zip，带 MANIFEST.json；counts 与 /artifacts 同源）
curl -OJ "$API/api/v1/tasks/$TASK_ID/bundle"     -H "Authorization: Bearer $TOKEN"
```

细粒度定位 runner 执行时用 `(task_id, attempt_no, seq)`；下载产物则使用 artifacts 清单实际返回的路径，二者不要混用：

```bash
# runner 日志（text/plain；?stream=stdout|stderr，offset/limit 翻页，响应头 X-Log-Offset 续读）
curl -sS "$API/api/v1/tasks/$TASK_ID/attempts/1/runners/3/logs?stream=stdout&limit=65536" -H "Authorization: Bearer $TOKEN"
# runner 的 result.json（产物三选一 D-74：只产出 html/csv 时本端点 404，detail.produced[] 列实际产物）
curl -sS "$API/api/v1/tasks/$TASK_ID/attempts/1/runners/3/result" -H "Authorization: Bearer $TOKEN"
# Task / runner 级产物清单
curl -sS "$API/api/v1/tasks/$TASK_ID/artifacts" -H "Authorization: Bearer $TOKEN"
curl -sS "$API/api/v1/tasks/$TASK_ID/attempts/1/runners/3/artifacts" -H "Authorization: Bearer $TOKEN"
# 将清单返回的 Task 目录相对 path 原样传给 files；不要手工拼旧 attempts/... 路径。
curl -OJ "$API/api/v1/tasks/$TASK_ID/files?path=<artifact.path>" -H "Authorization: Bearer $TOKEN"
```

`result.json` 是附录 A schema 2.0：`schema_version / task_id / attempt_no / runner_seq / runner / status / metrics` 必填；
`status ∈ {succeeded, failed}`（字段级 `error` 在 runner 自报失败时出现）。历史 attempt 用
`GET /tasks/{id}/attempts` + `/attempts/{n}/runners` 回看。

MCP：`argus_get_report`（json/markdown）、`argus_get_logs`、`argus_list_artifacts`、`argus_get_file`。
CLI：`argus report` / `logs` / `artifacts` / `files`。

## 6. 后续动作：重试 / 取消 / 泄漏重放

```bash
# 整 Task 重试：新 attempt 全量重跑，含 fresh deploy（§7.8——不得复用上次已部署服务）
curl -sS -X POST "$API/api/v1/tasks/$TASK_ID/retry" -H "Authorization: Bearer $TOKEN"
#   → 202 {task_id, attempt_no: current_attempt+1, status: "queued"}；canceled 不可重试；
#     attempt 达上限 409 ATTEMPT_EXHAUSTED。

# 取消：先执行 service-clean（finally）再落 canceled（C-6.1）；已在 cancelling/canceled 幂等 200
curl -sS -X POST "$API/api/v1/tasks/$TASK_ID/cancel" -H "Authorization: Bearer $TOKEN"

# 泄漏重放（§9.3）：用落档导出重拉一次 service-clean Job（集群里有残留时用）
curl -sS -X POST "$API/api/v1/tasks/$TASK_ID/clean" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" -d '{}'
#   请求体可选 {attempt: <n>}（缺省最后一个 attempt）、{force: true}（已有成功 clean 记录时才需要）；
#   409 时 detail.reason ∈ {no_deploy, nothing_to_clean, clean_already_verified, task_running, clean_replay_in_progress}
```

MCP：`argus_retry_task` / `argus_cancel_task` / `argus_clean_task`。CLI：`argus retry` / `cancel` / `clean`。

## 7. 错误处理表（附录 D v2 → next_action）

顶层错误码全集见 `design/ARCHITECTURE.md` 附录 D；Agent 的自动分诊口径：

| code | HTTP | retryable | next_action |
|---|---|---|---|
| `VALIDATION_ERROR` | 400 | 否 | 按 `detail.issues[].path/line` 修复 Manifest 后**重发提交**（见 §3） |
| `UNAUTHENTICATED` / `FORBIDDEN` | 401/403 | 否 | 检查令牌 / 角色，不要原样重试 |
| `NOT_FOUND` | 404 | 否 | id 打错或对象不存在；列表核对后再查 |
| `RUNNER_NOT_FOUND` | 400 | 否 | 回到 §1 发现 Runner，换 `runner@version` |
| `EXECUTION_PROFILE_NOT_FOUND` | 400 | 否 | `GET /api/v1/profiles` 换已登记 profile |
| `TASK_TOO_LARGE` | 400 | 否 | 拆分 Task（runners ≤200，§12.7） |
| `ATTEMPT_EXHAUSTED` | 409 | 否 | 重试次数用尽——升级人工，别再打 retry |
| `RESOURCE_EXHAUSTED` | 429 | 是 | 退避后重试；先看 `GET /api/v1/queue-status`（三层水位不可相加） |
| `EXECUTOR_UNAVAILABLE` | 503 | 是 | 平台侧 K8s 不可达；退避重试/告警 |
| `IMAGE_PULL_FAILED` | 502 | 是 | 镜像引用/DNS 问题；核对 `runner.yaml` image 与集群可见性 |
| `MOUNT_UNAVAILABLE` | 502 | 否 | PVC / 挂载配置问题；人工处理 |
| `EXECUTOR_POD_ERROR` | 502 | 是 | Pod 异常终止；`error.detail.k8s_reason` 给原因 |
| `EXPORT_INVALID` | 500 | 否 | runner 退出码 0 但 exports.env 不合法——改 Runner 产物，或换版本 |
| `DEPLOY_FAILED` | 502 | 否 | Genet 调用失败；`detail.reason` 是 Genet 原文（D-47）——按 reason 修 deploy.spec |
| `DEPLOY_BLOCKED` | 502 | 是 | 部署 blocked/超窗；`detail.reason ∈ {blocked,timeout,…}`；可整 Task retry（fresh deploy） |
| `ENDPOINT_UNREACHABLE` / `PRECHECK_FAILED` | 502 | 是 | pre_check 探活失败；retryable=true 归 `service_unavailable`，可 retry |
| `RUNNER_TIMEOUT` | 504 | 按策略 | 超过 `timeout_seconds`；酌情调大或排查 runner |
| `RUNNER_NONZERO_EXIT` | 500 | 否 | Runner 业务失败；读该 runner 的 logs 与 result.json 定位 |
| `SLA_PRECHECK_FAILED` / `SLA_NO_FEASIBLE_CONCURRENCY` | 500 | 否 | Runner 自报 SLA 不达标；属测量结论不是平台故障 |
| `RESULT_MISSING` | 500 | 否 | 退出码 0 但 `result.json/html/csv` 三选一全缺——Runner 侧修复 |
| `RESULT_INVALID` | 500 | 否 | `result.json` 不符合附录 A——Runner 侧修复 |
| `CLEANUP_FAILED` | 500 | 是 | 拆除失败不改 Task 终态；进 §9.3 重放清单，用 `POST /tasks/{id}/clean` |
| `CANCELED` | 409 | 否 | 操作对象已取消 |
| `INTERNAL_ERROR` | 500 | 视情况 | 带 trace_id 找人；不要盲目重试 |

规律：`retryable=true` 才允许自动重试类动作（整 Task `retry` 是唯一平台内重试入口）；
`409 CONFLICT/ATTEMPT_EXHAUSTED/CANCELED` 是终局拒绝；提交类 400 一律先修 Manifest 再重发。

## 8. MCP 工具 ↔ REST 端点对照（13 工具）

| MCP 工具 | REST 端点 | 对应本手册 |
|---|---|---|
| `argus_list_runners` | `GET /api/v1/runners`（+`/{name}`、`/{name}/versions/{version}`） | §1 |
| `argus_list_profiles` | `GET /api/v1/profiles` | §1 |
| `argus_queue_status` | `GET /api/v1/queue-status` | §7（RESOURCE_EXHAUSTED 分诊） |
| `argus_submit_task` | `POST /api/v1/tasks`（`?dry_run=true` 可选） | §2–§3 |
| `argus_get_task` | `GET /api/v1/tasks/{task_id}` | §4 方式 A |
| `argus_wait_task` | `GET /api/v1/tasks/{task_id}/events`（SSE）→ 轮询降级 | §4 方式 B |
| `argus_get_report` | `GET /api/v1/tasks/{task_id}/report`、`/report.md` | §5 |
| `argus_get_logs` | `GET /api/v1/tasks/{task_id}/attempts/{n}/runners/{seq}/logs` | §5 |
| `argus_list_artifacts` | `GET /api/v1/tasks/{task_id}/artifacts`、`…/runners/{seq}/artifacts` | §5 |
| `argus_get_file` | `GET /api/v1/tasks/{task_id}/files?path=` | §5 |
| `argus_cancel_task` | `POST /api/v1/tasks/{task_id}/cancel` | §6 |
| `argus_retry_task` | `POST /api/v1/tasks/{task_id}/retry` | §6 |
| `argus_clean_task` | `POST /api/v1/tasks/{task_id}/clean` | §6 |

MCP 走 stdio JSON-RPC 2.0：`argus mcp`（CLI 内嵌）或独立 MCP Server 二进制；
`tools/list` 的 `inputSchema` 是每工具参数的唯一权威。bundle 没有对应 MCP 工具或 CLI 子命令，必须用
HTTP `GET /tasks/{id}/bundle`；`argus files` 只用于逐文件下载。所有工具与 REST 严格同源，不引入私有端点。

## 9. 最小闭环伪代码

```text
runners  = GET /api/v1/runners                      # §1 校准 runner@version + parameters
manifest = compose(task:, deploy|service, runners[].input)   # §2
dry      = POST /api/v1/tasks?dry_run=true          # 可选预检
task     = POST /api/v1/tasks                       # §3；VALIDATION_ERROR → 修 issues 重试
wait     = SSE /tasks/{id}/events（Last-Event-ID 续传）或轮询 GET /tasks/{id}   # §4
report   = GET /tasks/{id}/report（404+Retry-After → 等待重试）                 # §5
bundle   = GET /tasks/{id}/bundle                   # §5 一次性取走
on failure = 分诊附录 D（§7）→ retry（终态非 canceled）/ clean（泄漏）/ 人工
```
