# 07 API 视图：REST 契约

> **覆盖：** 约定、鉴权、错误模型、Manifest 提交、端点目录、SSE、分页/重复提交/限流、OpenAPI 与兼容规则。
> **不覆盖：** 状态语义（[02](02-logical-view.md)）、表结构（[03](03-data-view.md)）、页面交互（impl/web-and-delivery）。
> **唯一性：** 端点以本文件为权威；`impl/control-plane.md` C-8.2 是摘要。机器契约以 `server/api/openapi.yaml` 为准，本文解释为什么这样设计。
> **v2 术语（ARCHITECTURE §0.2 / D-66～D-73）：** Run→Task、runner（实例）取代旧 Task、Tester→Runner、
> attempt 为 Task 级计数；路径 `/runs→/tasks`、`/testers→/runners`；重试 = 整 Task 新 attempt。

---

## 1. 约定

| 项 | 规则 |
|---|---|
| Base | `/api/v1`（`/healthz`、`/readyz`、`/metrics` 不带版本） |
| 内容 | 请求/响应 `application/json; charset=utf-8`；Manifest 可传 YAML 字符串或 JSON 对象；日志 `text/plain`；SSE `text/event-stream` |
| 时间 | RFC3339，带时区；服务端统一返回 UTC（`Z`） |
| ID | 不透明字符串；客户端不得解析。Task `t-YYYYMMDD-XXXX`；runner 执行记录以 `(task_id, attempt_no, seq)` 定位 |
| 字段命名 | `snake_case`（与 ARCHITECTURE 附录一致） |
| 未知字段 | 请求：忽略；响应：允许新增（客户端不得因未知字段失败） |
| 大小 | 请求体 ≤ 1 MiB；单个 runner 的 `input` 原文 ≤ 64 KiB（更大走产物文件 + 路径入 input，§5.12）；**业务输入不经过 argv**（entry argv 恒空，D-66） |
| 重复提交 | **不做幂等**：每次 `POST` 创建新资源；重复提交 = 多个 Task（D-37） |
| 并发 | 写操作用 `If-Match: <revision>` 可选；冲突返回 409 |
| Trace | 响应头 `X-Request-Id`；错误体带 `trace_id` |
| 版本 | URL 主版本；新增字段/端点不升版本；破坏性变更升 `/api/v2` + 至少一个版本兼容期 |

---

## 2. 鉴权与 RBAC

### 2.1 调用方与凭据通道（D-83 起三种）

| 调用方 | 方式 | 说明 |
|---|---|---|
| Web UI | OIDC authorization code + PKCE / OAuth2 授权码（无 discovery 的企业 IdP）→ 会话 Cookie | `HttpOnly; Secure; SameSite=Lax; Path=/`；写操作要求 `X-CSRF-Token`（双提交，值来自 `GET /me`） |
| Jenkins / Agent / CLI | `Authorization: Bearer <JWT>` | 统一身份源签发；JWKS 校验；`aud == clientId`；`exp/nbf` 容差 60s。**`oauth2` 模式不支持这种非 PAT JWT**（本地无 JWKS） |
| Agent / `argus` CLI / MCP（D-83） | `Authorization: Bearer ag_pat_…`（PAT） | 平台自签个人令牌，Web 登录后自助创建（§2.5）；查库鉴权、随时吊销；免 CSRF；同一套 RBAC |

无匿名端点（`/healthz`、`/metrics` 除外，按部署要求限制）。

**与 Genet 的边界（D-48，2026-11-05 调研结论；2026-11-30 修订见下）**：Genet 只有两类身份——浏览器侧的企业 OAuth 会话 Cookie，与机器侧的 `Authorization: Bearer <Open API Key>`（打 `/api/open/*`，key 绑定唯一 namespace）。它**没有** client-credentials / PAT。因此：

**Agent/CLI 令牌：PAT（D-83，2026-12-01 裁决）**：企业 IdP 对普通用户**没有**非交互签发口子（无
client_credentials / device flow，见 `docs/research/genet-oidc.md`），Agent / `argus` CLI / MCP 无法自行取得
Bearer JWT——此前只能手动抠 `ag_session` Cookie（8h TTL、写操作还要 CSRF，是浏览器凭据不是机器凭据）。
因此新增**第三条通道：平台自签 PAT（Personal Access Token）**：

- **不做"永久 JWT"**：JWT 无状态、不可吊销（Genet 的不可吊销会话 JWT 已是反面教材，R5），且 claims 烤死、
  权限变更不生效。PAT 是**查库的长期令牌**——吊销/过期即时生效，TTL 有上界（默认 90 天）；
- 明文 `ag_pat_` + 32B 随机**只在创建响应出现一次**，服务端只存 SHA-256；语义与端点见 §2.5，表结构见
  `03 §3.2` 的 `api_tokens`；
- 「服务间用统一身份源 JWT」**保持不变**——那是给真正能配 client_credentials 的服务账号（Jenkins，现经
  Genet OIDC Provider 签发，D-82）；PAT 是"人替机器领的令牌"，同一套 RBAC，不设后门。

- **Argus → Genet 的部署/拆除调用**不发生在控制面：内置 deploy / clean **runner** 执行（D-70），Genet Open API Key 以 Task 级 secret 引用注入这两个 runner（环境变量 `GENET_API_KEY`），key 不进日志。控制面观测面另由部署管理员配置 `AG_GENET_API_KEY`，与 Task 提交用的 PAT、Runner Secret 引用是不同凭据边界；
- Genet 的 API Key 与 namespace 1:1（同 namespace 同时只允许一个活跃写 key），因此一个 Argus 实例需要**独占一组 namespace 或独占一把 key**，这一点必须在部署文档里写明。

**身份源与 Genet 对齐（D-82，2026-11-30 修订 D-51）**：Argus 与 Genet **共用同一账户体系**——`AG_OIDC_ISSUER` 指向 Genet 的 `oidcProvider.issuerURL`（Genet 作为 OIDC Provider 代理企业统一身份源）。仍然**不共享 Genet 的浏览器会话**（Argus 用自己的 `ag_session` + CSRF），只是 IdP 由 Genet 承担。Genet 侧的两个硬约束：

| 约束 | 事实 | Argus 侧对策 |
|---|---|---|
| client 白名单 | 只接受 `oidcProvider.kubernetesClientID` 与 `oauth.clientID`，`client_secret` 必须严格匹配 | 复用其中之一（需运维同步密钥），或推动 Genet 增加 `oidcProvider.clients[]`；Argus 侧只改 `AG_OIDC_CLIENT_ID` / `AG_OIDC_CLIENT_SECRET` |
| 无 `groups` claim | ID token 只有 `iss/sub/aud/email/email_verified/preferred_username/name` | 新增 `AG_ADMIN_USERS`（用户名白名单）兜底 admin；`AG_OIDC_ROLE_CLAIM`（默认 `groups`）命中时仍优先 |

`AG_OIDC_CLIENT_AUTH` 支持 `basic` / `post`，Genet 两种都接受；`AG_OIDC_SCOPES` 取 `openid profile email`。

**部署形态与身份（D-51，2026-11-05 用户确认；2026-11-30 由 D-82 修订）**：Argus **纯内网部署**，与 Genet 共用**同一个企业统一身份源**。D-51 的原口径是「同一 IdP，不同 client」（Argus 自建独立 OIDC client）；D-82 改为**由 Genet 的 OIDC Provider 承载**（`AG_OIDC_ISSUER` 指向 Genet），原因是 Genet 侧只接受两个内置 client、且两边要完全一致的账户体系。仍然成立的边界：**不共享 Genet 的浏览器会话**（不共享 `genet_session` Cookie），Argus 的 `ag_session` + CSRF 自持。

- `oidc`（D-82）：`AG_OIDC_ISSUER` 指向 Genet 的 OIDC Provider；Argus 作为其 client 换自己的 `ag_session`，**不共享** `genet_session`；
- `oauth2`：直接对接企业 IdP（华为 UniPortal）的 authorize / accesstoken / userinfo（与 Genet 的 `oauth` 模式同源），Argus 自持 client 与会话，不经过 Genet、不共享 `genet_session`；
- Web：OIDC authorization code + PKCE，或 OAuth2 授权码（无 discovery 时）→ `ag_session`（`HttpOnly; Secure; SameSite=Lax`）+ `X-CSRF-Token` 双提交；
- 服务间（Jenkins 等可配置 client_credentials 的服务账号）：`oidc` 模式可用**同一个身份源签发的 JWT**，平台用 JWKS 校验（`aud == clientId`、`exp/nbf` 容差 60s）；`oauth2` 无 JWKS，不走这条通道；
- Agent / `argus` CLI / MCP：平台自签 **PAT**（D-83，§2.5）——人替机器领的令牌，同一套 RBAC；
- 本地开发仍用 `AG_AUTH_MODE=dev`（默认角色 `admin`、`Authorization: Bearer <subject>` 即身份），生产镜像必须显式切 `oidc` 或 `oauth2` 并在 `/healthz` 打警告（`impl/control-plane.md §C-10`）。

**三种模式（互斥）**：`dev`（无登录流程，任何人 admin，仅 `AG_ENV=dev|local`）｜`oidc`（标准 discovery + id_token + JWKS）｜`oauth2`（手填三个端点 + 私有 userinfo，无 id_token/JWKS）。是否提供浏览器登录流程统一由 `HasLoginFlow()` 判断，调用方不得自行比较模式字符串。

**`oauth2` 模式（对接华为 UniPortal 这类 IdP；与 Genet 的 `oauth` 模式同源，仍是 Argus 独立 client）**

| 项 | 取值 / 行为 |
|---|---|
| 端点 | `AG_OAUTH2_AUTHORIZE_URL` / `AG_OAUTH2_TOKEN_URL` / `AG_OAUTH2_USERINFO_URL`；通用身份项复用 `AG_OIDC_CLIENT_ID` / `AG_OIDC_CLIENT_SECRET` / `AG_OIDC_REDIRECT_URL` / `AG_OIDC_SCOPES` |
| 授权跳转 | `response_type=code` + `client_id` + `redirect_uri` + `scope`（空则 `base.profile`）+ `state`；**不带** `nonce` / PKCE（对方不支持） |
| 换 token | `POST` JSON（`client_id`、`client_secret`、`redirect_uri`、`grant_type=authorization_code`、`code`）；`errorCode`/`error` 非空按 IdP 业务错误处理；HTTP ≥500 才按传输层失败 |
| 取身份 | `POST` userinfo JSON（`client_id`、`access_token`、`scope`）；剥 `data`/`user`/`profile`/`userInfo` 信封后归一化：标识（`AG_OAUTH2_SUBJECT_FIELD`，空则自动识别）、展示名、邮箱、角色来源组（`AG_OAUTH2_GROUPS_FIELD`，空则用户标识即唯一组） |
| Bearer | `ag_pat_…` PAT 按 §2.5 查库接受；**非 PAT JWT 拒绝**：返回 401 `UNAUTHENTICATED`，不静默降级（无 JWKS） |
| 必需配置 | 三个端点 + `AG_OIDC_CLIENT_ID` + `AG_OIDC_CLIENT_SECRET` + `AG_OIDC_REDIRECT_URL` + `AG_SESSION_KEY`（≥32B）；缺失则**启动即失败**并一次列出全部缺项 |

**`oidc` / `oauth2` 模式的 Cookie / CSRF / 登录细节（实现口径）**

| 项 | 取值 / 行为 |
|---|---|
| 会话 Cookie | `ag_session`；`HttpOnly; Secure; SameSite=Lax; Path=/`（纯内网 http 部署可用 `AG_SESSION_SECURE=false` 关 Secure） |
| 会话值 | **HMAC-SHA256 签名令牌**（`base64url(payload).base64url(sig)`，密钥 `AG_SESSION_KEY` ≥32B）。payload = `{sub, email, role, groups, csrf, exp}`；不做 JWT、不用库 |
| 会话 TTL | `AG_SESSION_TTL`（默认 `8h`）；过期或签名不符 → 401 `UNAUTHENTICATED`，前端跳 `/auth/login` |
| 角色 | claims 的 `groups` 经 `AG_ROLE_MAP`（`ag-admins=admin,ag-ops=operator`）映射，取**最高**命中；`AG_ADMIN_USERS`（用户名白名单）命中则 admin——D-82 兜底：Genet 的 ID token 不含 `groups`；都未命中默认 `operator`（`AG_ROLE_MAP` 的 `*` 是"未命中者一律"通配，仅临时/内网用）；`sub` 为空 → 401 |
| 登录中间态 | `ag_auth_tx`：`{state, nonce, code_verifier, return_to, exp}` 的签名 Cookie，`Path=/auth`、10 分钟；oauth2 只用 `{state, return_to, exp}`；服务端不存任何会话态（多副本天然一致） |
| CSRF | 双提交：`X-CSRF-Token` 必须等于 `GET /me` 返回的 `csrf_token`（由 `HMAC(secret, "csrf|sub|exp")` 派生，与会话绑定）。**只对 Cookie 会话的写操作生效**；Bearer 调用方不需要该头 |
| 缺 CSRF | 403 `FORBIDDEN`（不是 401——身份是有效的，缺的是防伪令牌） |
| 登出 | `POST /auth/logout` 清 `ag_session`（`Max-Age=0`）；IdP 侧会话不主动登出（无 end_session 依赖） |
| 登录日志 | oauth2 成功登录记一条 `subject/display/groups/role`；**不记 token、不记档案原文**（PII/凭据） |
| `dev` 模式 | `AG_AUTH_MODE=dev` 时 `/auth/*` 返回 404，`Authorization: Bearer <subject>` 直接作为身份、角色固定 `admin`；`AG_ENV ∉ {dev, local}` 时**拒绝启动**（dev 模式等于任何人都是 admin，见 `06 §6.1`） |

`/auth/login`、`/auth/callback`、`/auth/logout` 与 `/healthz`、`/readyz`、`/metrics` 一样**不带 `/api/v1` 前缀**，且 `/auth/login|callback` 匿名（登录前不可能有凭据）。

### 2.2 角色

| 角色 | 能力 |
|---|---|
| `viewer` | 读 Task/attempt/runner/报告/日志/Runner 目录/Profile/队列 |
| `operator` | viewer + 提交 Task、取消、重试（整 Task 新 attempt）、重放 clean（泄漏兜底）、填 env/secrets |
| `admin` | operator + Profile/Cluster/Secret 维护、审计、人工清理产物 |

### 2.3 端点 × 角色

| 组 | viewer | operator | admin |
|---|---|---|---|
| `GET /tasks*`、`/runners*`、`/profiles`、`/clusters`、`/queue-status`、`/meta`、`/me` | ✅ | ✅ | ✅ |
| `POST /tasks`、`POST /tasks/{id}/cancel`、`POST /tasks/{id}/retry`、`POST /tasks/{id}/clean`、`POST /tasks/{id}/runners/{seq}/skip` | — | ✅ | ✅ |
| `GET /secrets` | — | ✅ | ✅ |
| `GET /deploy-yamls*`（部署 YAML 库读，D-89） | ✅ | ✅ | ✅ |
| `POST /deploy-yamls`、`PATCH /deploy-yamls/{entry_id}`、`POST /deploy-yamls/{entry_id}/versions`、`DELETE /deploy-yamls/{entry_id}` | — | ✅ | ✅ |
| `/tokens*`（自己的 PAT，D-83） | ✅ | ✅ | ✅ |
| `/admin/tokens*`（任意人的 PAT，审计/应急吊销） | — | — | ✅ |
| `/admin/*` | — | — | ✅ |
| 下载产物/日志 | ✅ | ✅ | ✅ |

`403` 由服务端统一判定，前端不推断角色（§11.4）。

角色映射未命中时默认 `operator`；`AG_ROLE_MAP` 中的 `*=admin` 表示"未命中名单者一律 admin"——只用于临时/内网环境，正式环境必须写明确名单并删除 `*`。

### 2.4 认证端点

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/auth/login?return=<path>` | 302 到 IdP（oidc：PKCE；oauth2：无 nonce/PKCE）；`return` 仅允许站内相对路径 |
| `GET` | `/auth/callback` | 换取会话，Set-Cookie，302 回 `return`（两种模式共用 state 校验） |
| `POST` | `/auth/logout` | 清会话 |
| `GET` | `/me` | `{user, role, csrf_token, groups}` |

### 2.5 访问令牌 PAT（D-83）

**为什么**：见 §2.1。Agent / `argus` CLI / MCP 用 `Authorization: Bearer ag_pat_…` 调所有 `/api/v1` 端点，
RBAC 与人类用户同一套（§2.3）；Bearer 通道天然免 CSRF。

| 方法 | 路径 | 角色 | 说明 |
|---|---|---|---|
| `POST` | `/api/v1/tokens` | viewer+（本人） | 创建 PAT。体 `{name, expires_in_days?}`；`expires_in_days` 被 clamp 到 `[1, AG_PAT_MAX_TTL_DAYS]`，缺省 = 上限。201 返回 `{id, token, name, created_at, expires_at}`——**明文只在本次响应出现** |
| `GET` | `/api/v1/tokens` | viewer+（本人） | 列出自己的令牌：`{id, name, preview, created_at, last_used_at, expires_at, revoked_at}`（无明文；`preview` = 明文前 12 字符） |
| `DELETE` | `/api/v1/tokens/{id}` | viewer+（本人） | 吊销（立即失效；行保留供审计，`revoked_at` 置位；重复吊销幂等 200）。只能操作自己的——他人的返回 404 |
| `GET` | `/api/v1/admin/tokens` | admin | 全量列表（含 `user_sub`），审计 / 应急用 |
| `DELETE` | `/api/v1/admin/tokens/{id}` | admin | 吊销任意用户的令牌（泄露应急通道） |

实现口径：

| 项 | 取值 / 行为 |
|---|---|
| 格式 | `ag_pat_` + 64 位 hex（32B `crypto/rand`）；固定前缀让 `FromRequest` 不查库即可分流（Cookie / JWT / PAT / dev subject） |
| 存储 | 只存 `token_hash`（SHA-256 hex，UNIQUE）、`preview`、`name`、`user_sub`、`role` 快照与时间字段（`03 §3.2`）；明文与哈希原像不落库、不落日志 |
| 鉴权 | `FromRequest` 顺序：会话 Cookie → Bearer PAT（固定前缀优先分流）→ 非 PAT JWT（仅 oidc）。PAT 分支：按哈希查库 → `revoked_at IS NULL` 且未过期 → `Identity{User: user_sub, Role: 创建时快照, Via: "pat"}`。**角色 = 创建时会话的最终角色快照**（D-82 下 IdP 可能不带 `groups`、admin 走白名单，快照最终角色对两种形态都成立）。吊销 / 过期即时生效（查库）；角色变化需重建令牌，快照腐化由 TTL 上界兜底 |
| 过期 | `expires_at` 到期即 401 `UNAUTHENTICATED`；上限 `AG_PAT_MAX_TTL_DAYS`（默认 90 天） |
| `last_used_at` | 鉴权成功后回写，但**每小时最多一次**（避免每请求写放大；列表页展示用） |
| 审计 | `token_created` / `token_revoked`（`03 §4.6.1`）；吊销失败（他人 / 不存在）也记 `rejected` |
| dev 模式 | 端点照常注册（属 `/api/v1`），但 dev 鉴权只认 `Bearer <subject>`，**不消费 PAT**（行为不变） |
| Web 入口 | 当前用户菜单在 `oidc` 模式显示「访问令牌」；`oauth2` 可由已登录会话 + CSRF 调 `POST /tokens`，但 UI 不提供该入口；dev 不显示 |
| 已接受的风险 | 用户离开公司后 IdP 账号失效但 PAT 仍可用至过期 / 吊销——内网平台以 TTL 上界 + admin 应急吊销 + 审计兜底；不自建用户生命周期（§12.1 裁决：不自建账号体系） |

---

## 3. 错误模型

```json
{
  "code": "RUNNER_TIMEOUT",
  "message": "runner 执行超过 14400 秒被终止",
  "detail": { "task_id": "t-0007", "attempt_no": 1, "seq": 3, "timeout_seconds": 14400 },
  "retryable": false,
  "trace_id": "01J..."
}
```

`code` 只用 ARCHITECTURE 附录 D（v2）的枚举。HTTP 映射：

| HTTP | code（示例） |
|---|---|
| 400 | `VALIDATION_ERROR`、`RUNNER_NOT_FOUND`、`RUNNER_INVALID`、`EXECUTION_PROFILE_NOT_FOUND`、`TASK_TOO_LARGE` |
| 401 / 403 | `UNAUTHENTICATED` / `FORBIDDEN` |
| 404 | `NOT_FOUND` |
| 409 | `CONFLICT`、`RUNNER_VERSION_PINNED`、`ATTEMPT_EXHAUSTED`、`CANCELED` |
| 413 | `VALIDATION_ERROR`（体过大，detail 说明限制） |
| 429 | `RESOURCE_EXHAUSTED`（并发槽位/配额） |
| 500 | `INTERNAL_ERROR`、`RUNNER_NONZERO_EXIT`、`EXPORT_INVALID`、`RESULT_MISSING`、`RESULT_INVALID`、`CLEANUP_FAILED`、`SLA_PRECHECK_FAILED`、`SLA_NO_FEASIBLE_CONCURRENCY` |
| 502 | `IMAGE_PULL_FAILED`、`MOUNT_UNAVAILABLE`、`EXECUTOR_POD_ERROR`、`ENDPOINT_UNREACHABLE`、`PRECHECK_FAILED`、`DEPLOY_FAILED`、`DEPLOY_BLOCKED` |
| 503 | `EXECUTOR_UNAVAILABLE` |
| 504 | `RUNNER_TIMEOUT` |
| 507 | `ARTIFACT_QUOTA_EXCEEDED` |

校验失败时 `detail.issues[] = [{path, code, message}]`，`path` 用 `runners[2].input` 形式（jsonl 输入带
`line` 行号），供 UI 定位。

> **产物契约（D-74，三选一）**：test / pre_check 的 runner 产出 `result.json` / `result.html` / `result.csv`
> **至少其一**，由 Runner 决定，**不强求 `result.json`**。`RESULT_MISSING` 重定义为"退出码 0 但三选一产物
> 全部缺失"；`RESULT_INVALID` 仅在 **`result.json` 产出但不合法**（不符合附录 A）时适用。`result.html` /
> `result.csv` 为前端通用展示（iframe / 通用表格），平台不解析内容。失败时推荐仍产出 `result.json`
> （带 `error`），但为软要求。

> **Pre-Check 错误对象约定**：pre_check runner 的 `error` 必须带实例级 `retryable` 与 `detail.http_status`
> （4xx/认证失败置 `false`）。终态判定以实例字段为准，不只看码级默认值（01 UC-07、§5.11）。
> pre_check 以**不可重试**错误失败时 Task 终态归 `failed`；可重试（窗口内一直没就绪）归 `service_unavailable`（§7.5、D-35）。

---

## 4. 提交 Manifest

### 4.1 请求

```http
POST /api/v1/tasks?dry_run=false
Authorization: Bearer ...
Content-Type: application/yaml

task:
  name: qwen3-32b-daily
  deploy:                        # 与 service 二选一（互斥；都填或都不填 400）
    runner: genet-deploy
    version: "<genet-deploy-version>"
    input: |
      replicaCount: 1
      model: Qwen3-32B
      model_path: /models/Qwen3-32B
      package_type: stack
  precheck: auto
  env:
    AG_GENET_BASE_URL: http://genet-backend.genet.svc:8080
    LOG_LEVEL: info
  secrets:
    GENET_API_KEY: <genet-secret-reference>
  runners:
    - name: accuracy-dataset-a
      runner: aisbench-acc
      version: "1.0.0"
      execution: { profile: k8s-npu }
      on_failure: continue
      input: |
        {"dataset":"/data/dataset-a","limit":100}
    - name: performance-sweep
      runner: aisbench-perf
      version: "1.0.0"
      execution: { profile: k8s-npu }
      on_failure: abort_task
      timeout_seconds: 14400
      input: |
        {"input":512,"output":128,"concurrency":1}
        {"input":512,"output":128,"concurrency":4}
```

也接受 JSON 等价对象。`dry_run=true` 只校验不落库，返回 `DryRunResult`。

**提交体字段**（嵌套 `task:`，D-40；ARCHITECTURE §10.1）：

- `name`：Task 名称，展示用，≤200 字符（D-58）；**可选（D-78）**，缺省由平台取 Task ID 作为名称（202 应答与详情里的 `name` 即为生成值，`tasks.manifest` 保持提交原文）。
- `deploy` XOR `service`：互斥，都填或都不填 → 400 `VALIDATION_ERROR`（D-27）。`deploy` 当前为 `runner` / `version` / `input`，按注册表选择内置 deploy Runner；`genet-deploy` 的 input 是 YAML 部署描述，`exist-deploy` / `mock-deploy` 的 input 是 JSONL。`service` 是兼容路径，直接给 `url` / `model_name` / `model_path`，新提交推荐 `deploy + exist-deploy`。
- `precheck`：`auto`（默认）/ `off` / 显式对象。`auto` 取注册表里唯一 `role: pre_check` 的 Runner 注入为第一个测试类 runner（0 个或多个都拒绝提交）。
- `env` / `secrets`：Task 级。`secrets` 的键是环境变量名（必须同时是已登记的凭据引用名 `secret_refs.name`），
  值是 Runner 命名空间内的 `<Secret 名>/<key>`（执行层据此渲染 secretKeyRef）；平台不收、不回显值（C-10）。
  **可以不填**：Runner 声明的必填 secret 变量在平台登记了同名凭据引用（且位于 Runner 命名空间）时自动绑定
  ——平台默认绑定，`default_secrets`（202 / dry-run 应答）列出被绑定的变量名，Task 详情的 `secret_env`
  以 `source: "platform"` 标记且只回显引用名；显式填写始终优先。
- `runners[]`：**可为 0、至多 200 条**（D-77、§12.7）；严格串行执行。字段有 `name`（可选，Task 内唯一）、`runner` + `version`（必填，必须命中已注册白名单；`role: deploy/clean` 不可引用——它们由平台自动配对注入）、`execution.profile`、`input`（输入原文，格式按该 Runner 的 `input_format`）、`on_failure`（`continue|abort_task`，不能弱化 Runner 声明）、`timeout_seconds`、`env`（runner 级环境变量，issue #246：只对本行生效，优先于 task `env`、低于平台 `AG_*` 强制注入；键不得用 `AG_` 前缀，提交期校验）。**没有** `args`、**没有** `retry`、**没有** `cleanup.policy`（D-66/D-69/D-70）。`name` 缺省（D-78）由平台按解析出的注册表 Runner 名派生执行行名（重名追加 `-2`、`-3`…序号，避开用户显式名与 `precheck` 等注入行保留名）；显式给名时的唯一性 / 保留名约束不变。

**平台校验**（全部 400 `VALIDATION_ERROR`，错误带行号 + 字段名）：

1. 结构与互斥：`deploy` XOR `service`、`runners[]` 数量下限/上限；
2. 引用命中：`runner@version` / `execution.profile` / `secrets` 引用必须存在（`RUNNER_NOT_FOUND` / `EXECUTION_PROFILE_NOT_FOUND`）；平台注入的 deploy/clean 行与其配对 clean、precheck 行的**必填凭据**同样在提交期检查——没有显式 `secrets`、平台也没有同名凭据引用时 400 `SECRET_REQUIRED`（附登记方法），登记项位于别的命名空间时一并说明（Secret 只能同命名空间引用）
3. **jsonl 输入结构校验**（D-67）：逐行 `JSON.parse`、校验"是对象"、按 `runner.yaml.parameters` 校验**字段类型**与 **`required: true` 存在性**；枚举/范围/跨字段约束仍归 Runner；`yaml` / `text` 输入只做语法校验；
4. exports/consumes 闭合：每个 runner 声明的 `consumes` key 必须有上游导出、静态值或 secret 来源；任何两个 runner 的 `exports` 不允许同名 key（§5.12）；
5. `on_failure` 不得弱化 Runner 声明（§7.3）；必填 env 检查（§12.4）。

### 4.2 响应（202 Accepted）

异步编排：202 表示已受理并落库，后续状态由 SSE/轮询获取。注入的 service-deploy / precheck / service-clean
已在响应里给出最终执行序（`seq`）。

```json
{
  "task": { "id": "t-20261110-0001", "status": "queued",
            "submitted_at": "2026-11-10T01:00:00Z", "current_attempt": 0 },
  "runners": [
    { "seq": 1, "name": "genet-deploy", "runner": "genet-deploy", "role": "deploy", "status": "pending" },
    { "seq": 2, "name": "precheck", "runner": "endpoint-probe", "role": "pre_check", "status": "pending" },
    { "seq": 3, "name": "accuracy-dataset-a", "runner": "aisbench-acc", "role": "test", "status": "pending" },
    { "seq": 4, "name": "performance-sweep", "runner": "aisbench-perf", "role": "test", "status": "pending" },
    { "seq": 5, "name": "genet-clean", "runner": "genet-clean", "role": "clean", "status": "pending" }
  ]
}
```

### 4.3 外接模式与部署模式

同一提交端点、同一 `task:` 结构，差异只在 `deploy` XOR `service` 二选一：部署模式平台自动前置 deploy runner、按其 `clean_runner` 声明追加 clean（用户不手动添加，不可注册，D-70）；外接模式**推荐**走内置 `exist-deploy`（D-79/D-85：探 `{url}/models`、未填时补全模型名；已填 `model_name` 不强制要求在列表中，导出四件套，因此管道里有真实的 runner 行与日志），`service` 三元组保留为兼容路径（不拉 runner，三个公共参数由平台静态注入）。两者都走 `POST /tasks`，没有独立的"独立提交"端点。

> **重试形态**（§7.8）：`POST /tasks/{id}/retry` 产生**同一 Task 内的新 attempt**（`attempt_no + 1`，全量重跑含
> fresh deploy）；不是新 Task。跨 Task 续跑（`retry_of` 关联、复用未失败 runner）是 P1 能力，仅限外接模式（§7.7）。

### 4.4 重复提交：不做幂等（D-37）

**每次 `POST /tasks` 都创建新资源，没有 `Idempotency-Key`、没有提交指纹、不判重。**

| 情况 | 结果 |
|---|---|
| 客户端超时后重发同一份 Manifest | **两个 Task**；旧的需自行取消 |
| 两次独立提交，Manifest 完全一致 | **两个 Task，都执行** |
| 想避免重复 | 提交前用 `GET /tasks?submitter=...` 查；或提交后立即取消多余的那个 |

理由：平台无法判断两次提交是否等价——硬件型号、驱动、HDK 版本、集群负载、被测服务部署参数对平台透明；镜像 tag 可变，相同内容也可能已换代码。判定"是否同一次测试"是提交者的责任，平台只保证两个 Task 互不覆盖、可独立取消（D-37）。

镜像事实仍记录：`task_runners.image_digest`（K8s 实际拉取），供事后区分同 tag 不同代码（03 §4.9）。

---

## 5. 端点目录

> 统一前缀 `/api/v1`。`{id}` 为 Task ID；`{n}` 为 attempt 序号（从 1 开始）；`{seq}` 为 runner 执行序（从 1 开始，含注入的 deploy/precheck/clean）。
> Task 级 runner 端点（`/tasks/{id}/runners/...`）默认取**最新 attempt**（§7.2：报告默认取最后一个 attempt），
> `?attempt=<n>` 可显式指定；attempt 级端点（`/tasks/{id}/attempts/{n}/runners/...`）是权威形态。

### 5.1 Task

| 方法 | 路径 | 说明 | 成功 |
|---|---|---|---|
| `POST` | `/tasks` | 提交 Task（YAML/JSON）；`?dry_run=true` 只校验 | 202 / 200(dry) |
| `GET` | `/tasks` | 列表：`status`、`submitter`、`runner`、`cursor`、`limit`；**UI 另有 `page`/`page_size`（offset 分页，响应带 `total`）** | 200 |
| `GET` | `/tasks/facets` | Excel 式列筛选的候选值：`status` / `submitter` / `runner` 各值**及计数**（同一套过滤参数） | 200 |
| `GET` | `/tasks/{id}` | 详情 + attempt 列表 + 最新 attempt 的 runner 摘要 | 200 |
| `POST` | `/tasks/{id}/cancel` | 取消（终止当前 runner → 执行 service-clean → 落 `canceled`，§7.6） | 202 |
| `POST` | `/tasks/{id}/runners/{seq}/skip` | **手动跳过单个 runner**（D-84）：`pending|queued|preparing|running → skipped`（`status_reason=manual_skip`），Task 继续推进 `seq+1`；`running`/`preparing` 的先 foreground 删 Job。`role: clean` 不可跳 → 409 `CONFLICT detail.reason=clean_not_skippable`；已终态 → 409 `CONFLICT` | 202 |
| `POST` | `/tasks/{id}/retry` | **整 Task 新 attempt**（全量重跑含 fresh deploy，D-69）；attempt 达上限 → 409 `ATTEMPT_EXHAUSTED` | 202 |
| `POST` | `/tasks/{id}/clean` | **重放 service-clean**（泄漏兜底的 REST 形态，`argus clean --task` 的底层；§9.3 / D-72）：用落档的 deploy 导出重新拉起一次内置 service-clean Job。请求体可选 `{attempt?, force?}`（`attempt` 缺省 = 最后一个 attempt）。无部署 / 已有成功 clean 且未 `force` / Task 非终态 / 重放已在进行 → 409 `CONFLICT`；重放失败**不改 Task 终态**（只发 `cleanup_failed` 事件，复用 `runner_started/runner_finished`，无新事件类型） | 202 |
| `GET` | `/tasks/{id}/events` | SSE（`Last-Event-ID`） | 200 |
| `GET` | `/tasks/{id}/events/history` | 事件历史 JSON（`since_seq`、`limit`） | 200 |
| `GET` | `/tasks/{id}/report` | `report.json`（Task 级汇总，默认取最新 attempt） | 200 / 404+Retry-After |
| `GET` | `/tasks/{id}/report.md` | `text/markdown` | 200 |
| `GET` | `/tasks/{id}/manifest` | Manifest 快照（"照上次再来一次"） | 200 |
| `GET` | `/tasks/{id}/deploy` | 部署快照（deploy-state 副本 / 排队水位 / Endpoint / Pods）。`pods[]` 取自归档副本 `deploy-state.json`，读取位置以 `task_attempts.deploy_state_ref` 为准（可读布局在 Task 根目录，旧 attempt 在 `attempts/<n>/`）；为空时 `pods_message` 说明原因 | 200 |
| `GET` | `/tasks/{id}/deploy/logs` | `?attempt=&pod=`（**可选**）`&container=&offset=&limit=&tail_lines=`。读 `runners/<deploy_runner>/logs/<pod>.log`（旧 attempt 路径只读兼容）；多容器 Pod 每个容器一条流 `<pod>.<container>.log`，`container` 选流（缺省取第一条，默认容器优先；不存在的容器 **404 `container_not_found`**+`available_containers[]`），`pods[].containers[]` 列出各 Pod 的容器流（采集器已发现但日志还没落盘的容器也在内，`size_bytes=0`、可带 `log_error`；容器页签与文件名以它为准，不按 Pod 角色猜）。日志尚未落盘时 `message` 说明**真实原因**（采集器没有 `pods/log get` 权限，另带 `collector_error` 原文 / 日志流打不开 / 采集已停止无法补采 / 采集器还没跟上），不是一律"还没写出"。`pod` 缺省：0 Pod→200+`message`（说明是哪一种空）、1 Pod→直接服务、≥2 Pod→**409 `pod_ambiguous`**+`available_pods[]`。游标只在**单条 (Pod, container) 流**内；`tail_lines` 是一次性窗口（`window="tail"`、`truncated=false`、`next_offset=0`，不可续页），且与 `offset` 互斥。`log_dir` 是日志目录相对 Task 目录的引用（下载落盘日志用） | 200 / 409 |
| `GET` | `/tasks/{id}/runners` | 最新 attempt 的 runner 列表（按 seq；`?attempt=` 切历史） | 200 |
| `GET` | `/tasks/{id}/runners/{seq}` | runner 执行详情（默认最新 attempt） | 200 |
| `GET` | `/tasks/{id}/runners/{seq}/result` | 该 runner 的机器可读结果 `result.json`（默认最新 attempt，`?attempt=` 切历史；产物三选一，D-74——未产出 `result.json`（仅 html/csv）或三选一全缺时 404，`detail.produced[]` 列实际产物） | 200 |
| `GET` | `/tasks/{id}/runners/{seq}/logs` | `?stream=stdout|stderr&offset=&limit=`（默认最新 attempt） | 200 |
| `GET` | `/tasks/{id}/runners/{seq}/pod` | 该 runner 对应 Pod 的只读快照（默认最新 attempt，#178）：`phase` / `blocking`（卡在哪：容器等待原因 > 调度条件 > 阶段）/ `pod{name,namespace,node,ready,queued_for_seconds,containers[]}` / `events[]`（最近 30 分钟、最多 20 条）。**降级是数据不是错误**：K8s 未接线 / 不可达 / 无权限 → 200 + `available=false` + `reason`；只有 Task / runner 不存在 404 | 200 |
| `GET` | `/tasks/{id}/runners/{seq}/artifacts` | 该 runner 的产物清单（默认最新 attempt） | 200 |
| `GET` | `/tasks/{id}/attempts` | attempt 列表 | 200 |
| `GET` | `/tasks/{id}/attempts/{n}/runners` | 指定 attempt 的 runner 列表（按 seq） | 200 |
| `GET` | `/tasks/{id}/attempts/{n}/runners/{seq}` | 指定 attempt 的 runner 执行详情 | 200 |
| `GET` | `/tasks/{id}/attempts/{n}/runners/{seq}/result` | 该 runner 的机器可读结果 `result.json`（test/pre_check；产物三选一，D-74——未产出 `result.json` 时 404 + `detail.produced[]`） | 200 |
| `GET` | `/tasks/{id}/attempts/{n}/runners/{seq}/logs` | `?stream=stdout|stderr&offset=&limit=` | 200 |
| `GET` | `/tasks/{id}/attempts/{n}/runners/{seq}/artifacts` | 该 runner 的产物清单 | 200 |
| `GET` | `/tasks/{id}/artifacts` | Task 级产物清单（含 exports 落档，`kind='export'`） | 200 |
| `GET` | `/tasks/{id}/bundle` | **一次性打包**（`application/zip`）：报告 / 元数据 / 全量事件 / 产物 / 各 attempt 与 deploy 日志 / exports 落档；缺失项进 `MANIFEST.json.missing`（D-56） | 200 |
| `GET` | `/tasks/{id}/files` | `?path=` 下载（Range），路径相对 `<storage-root>/<task_id>/` | 200/206 |

`GET /tasks/{id}` 响应要点：

```json
{
  "id": "t-20261110-0001", "name": "qwen3-32b-daily",
  "status": "running",
  "submitted_by": "zhangsan", "submitted_at": "...", "finished_at": null,
  "endpoint": null,
  "deploy": { "phase": "ready", "release_name": "arg-3f9c1a2b7d40",
              "queue": { "pending": 3, "inqueue": 2, "running": 12, "position": null },
              "queued_at": "..." },
  "error": null,
  "current_attempt": 1,
  "attempts": [ { "attempt_no": 1, "status": "running", "trigger": "initial" } ],
  "runners": [ { "seq": 1, "name": "genet-deploy", "role": "deploy", "status": "succeeded" },
               { "seq": 2, "name": "precheck", "role": "pre_check", "status": "succeeded" },
               { "seq": 3, "name": "accuracy-dataset-a", "role": "test", "status": "running" } ]
}
```

### 5.2 Attempt / runner 语义

- Task 是稳定标识与**重试单位**；attempt 是 Task 的第 N 次全量执行；runner 在 attempt 内按序执行**恰好一次**，没有自己的重试端点（v1 的 runner 级 retry 已删除，D-69）。
- 取消也只有 Task 级（§7.6）：取消 = 终止当前 runner → 执行 service-clean → Task 落 `canceled`；没有 runner 级 cancel 端点。
- **产物三选一**（D-74）：test / pre_check 的 runner 产出 `result.json` / `result.html` / `result.csv` 至少其一，
  由 Runner 决定、不强求 `result.json`。`/result` 端点只服务机器可读的 `result.json`：未产出时 404 并在
  `detail.produced[]` 列出实际落档产物；`result.html` / `result.csv` 由前端经 `/artifacts` + `/files` 取用做
  通用展示（iframe / 通用表格），平台不解析其内容。`RESULT_MISSING` = 退出码 0 但三选一全部缺失；
  `RESULT_INVALID` 仅在 `result.json` 产出但不合法时适用（§3）。
- 新 Task 的产物路径为 `runners/<runner>/`、`input/<runner>/`、`exports/` 与 `deploy-state.json`，不含 attempt 或数字 seq；`<runner>` 是可读执行名 + 防碰撞短哈希。旧 `attempts/<n>/` 路径与 attempt 级端点只用于历史兼容，UI 不再提供 Attempt 切换。

日志/结果响应头：

```http
Content-Type: text/plain; charset=utf-8
X-Log-Offset: 1048576
X-Log-Coverage: 2026-11-10T01:00:00Z/2026-11-10T01:32:10Z
```

超过 10k 行由前端虚拟滚动；服务端单次返回 ≤ 64 KiB。

### 5.3 Runner 目录 / 环境（只读）

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/runners` | 目录（`role` 过滤；**默认每个 name 只回最新版本**，`include_retired=true` 回全部版本；条目带 `latest` / `retired`，`orphaned` 为旧别名）。条目含 `entry`（exec form 数组）、`input_format`（jsonl/yaml/text）、`parameters`（jsonl 结构校验 schema：类型 + required，平台校验，D-67；每项可带 `enum_source: model_catalog`——UI 下拉数据源，D-81）、`exports[]` / `consumes[]`（§5.12 组合期校验依据） |
| `GET` | `/runners/{name}` | 该 name 的最新版本（带 `latest` / `retired`） |
| `GET` | `/runners/{name}/versions/{version}` | 指定版本（含 parameters/env 声明；退役版本仍可按 `name@version` 精确读取） |
| `GET` | `/profiles` | Execution Profile + 挂载能力 |
| `GET` | `/clusters` | 集群概要（不返回凭据） |
| `GET` | `/secrets` | Secret 名称与说明（operator） |
| `GET` | `/queue-status` | 平台槽位 + Volcano 等待原因 |
| `GET` | `/shared-mounts` | 平台级统一共享挂载的只读视图（viewer+；只回启用中的，回答"这次 Task 会挂什么"，D-65） |
| `GET` | `/models?profile=` | `/models` 共享挂载下的模型**完整路径**（`mount_path + "/" + 目录名`，D-85；viewer+；**平台目录服务**：argusd 本地目录优先、探针兜底，缓存 5m；`available:false` 不是错误，见下，D-81） |
| `GET` | `/meta` | `{version, api_version, features}` |

**`/queue-status` 的语义（D-49）**：`slots` 是平台自身的槽位（endpoint 独占 / 全局并发）；`waiting` 是平台侧排队（按 `waiting_reason` 分组）；`volcano` 是**集群调度器视角**的队列快照，直接读 CRD，**不经 Genet**。三者必须分开展示，不能相加成"一个排队数"。`volcano.available=false` 时 `detail` 取四态之一（`crd_missing`/`rbac_forbidden`/`scheduler_unavailable`/`disabled`），且 **不可达不等于 0 排队**；多集群时 `queues[].name` 用 `"<cluster>/<queue>"`。`volcano.queues[].pending_jobs` 是该队列下 `phase=Pending` 的 PodGroup 计数（不是 `queue.status.pending`），`longest_wait_seconds` 取 `now - min(podgroup.creationTimestamp)`（phase ∈ Pending/Inqueue）。

**`queues[].reason` 是自由文本，不是枚举**：取该队列里等得最久那条 PodGroup 的 `status.conditions[-1].message`（没有则 `.reason`），**原文透传**——它常是 K8s 调度器话术，硬映射成枚举会丢信息也会误判。结构化分类只在 `waiting.by_reason` 的键上；UI 展示队列原因时原样显示（等宽、可换行）。另：`volcano.stale`（**快照层**，不是每个队列一份）表示"上一次刷新成功、本次刷新失败"，**无时间阈值**；置位时仍 `available=false` + `queues=[]`，**降级绝不回放历史队列数字**。

> v2 的 `waiting_reason` 是 4 值枚举（`slot_waiting` / `queue_full` / `insufficient_resources` / `gang_pending`，§6.9）：
> v1 的 `precheck_gate` / `global_limit` 随门控+并发模型取消（D-32/D-69）——串行管道里等待前序 runner 的 runner
> 处于 `pending`（不属排队），平台并发上限并入 `slot_waiting`。部署排队可见性由 `/tasks/{id}/deploy` 的
> deploy-state 副本承载（D-70），不再有平台 `DEPLOYING` 阶段。

### 5.4 Admin

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/admin/shared-mounts` | 平台级统一共享挂载列表（含停用行，D-65） |
| `POST` | `/admin/shared-mounts` | 新建 `{name, mount_path, alias_paths?, read_only?, claim_name, enabled?}`（默认只读、默认启用；`alias_paths` 是同一卷的 Pod 内别名挂载点） |
| `PUT` | `/admin/shared-mounts/{name}` | 改 `mount_path` / `alias_paths` / `read_only` / `claim_name` / `enabled`（name 不可改；`alias_paths` 省略=保留旧值，显式 `[]`=清空） |
| `DELETE` | `/admin/shared-mounts/{name}` | 删除；只影响之后的渲染（已提交 Task 的执行记录快照不变） |
| `POST/PUT/DELETE` | `/admin/profiles` | Profile 维护 |
| `GET` | `/admin/clusters` | 集群登记列表（含 `kubeconfig_key` 文件名——凭据内容永不出现；管理台数据源） |
| `POST/PUT/DELETE` | `/admin/clusters` | 集群登记（`kubeconfig_key`） |
| `GET/POST` | `/admin/secrets` | 引用列表/登记 |
| `POST` | `/admin/secrets/{name}/rotate` | 轮换校验 + 审计 |
| `GET` | `/admin/audit` | 审计（`actor`、`action`、时间） |
| `GET` | `/admin/tokens` | 全量 PAT 列表（含 `user_sub`；审计 / 应急，D-83） |
| `DELETE` | `/admin/tokens/{id}` | 吊销任意用户的 PAT（泄露应急；语义见 §2.5） |
| `DELETE` | `/admin/tasks/{id}/artifacts` | 人工清理产物 |

**`/shared-mounts` 的语义（D-63/D-65）**：这些挂载点由 executor 渲染进**所有** runner Job（含 precheck 与内置
deploy/clean），`shared_mounts` 表是运行时真源（`AG_SHARED_MOUNTS` 只是首次启动的种子）。平台**不创建** PV/PVC——
存储供给归集群运维，管理面只填一个已存在的 `claim_name`（内联 `volumes[].nfs` 会被 PodSecurity `restricted` 拒绝）。
校验失败 → 400 `VALIDATION_ERROR`，`detail.issues[].code` 为 `CONFLICT`（路径/名字冲突）或 `REQUIRED`（缺 `claim_name`）。

**`alias_paths` 的语义（D-63，2026-11-27 用户实测）**：部分存储后端（NFS）同一卷不允许被挂两次，
"一卷多挂载点"在渲染层表达——一条记录的 `mount_path` + `alias_paths` 渲染成**同一条 volume 的多条
volumeMount**，不是多条 volume（与 §6.8 output/input 复用同一卷声明的先例一致）。例：
`mount_path=/models` + `alias_paths=["/mnt/model"]` → `/mnt/model` 映射到 `/models`。
别名与 `mount_path` 同 claim、同读写权限；冲突规则（绝对路径、非保留路径、全局唯一）与 `mount_path` 一致。

**`GET /models` 的语义（2026-11-27 起；2026-11-30 升级为平台目录服务，D-81）**：提交页"模型路径"联想输入框的
数据源（输入即按关键字过滤候选；候选浮层挂在字段下方，不遮挡输入框）。`?profile=` 必填——`claim_name` 是 namespace 作用域对象，列举要在 runner Job 的同一 namespace
（profile.namespace）里做才能看到同一个 PVC。数据源**两级**：

1. **argusd 本地目录**（`AG_MODEL_CATALOG_DIR`）：运维把同一 PVC 挂进控制面时直接 `readdir`，零额外 Pod；
2. **一次性探针 Job**：本地目录未配置、或该挂载是运行时新增（本地目录追不上，D-65）时回退——RO 挂 claim，
   `ls` 一把读日志，读完即删；不带 `argus.io/managed` label，GC 不碰它。镜像取**内置 `exist-deploy` 镜像**
   （D-79，不再是外网 `alpine`），`AG_MODEL_PROBE_IMAGE` 仅在需要覆盖时使用。

结果按 `(namespace, claim)` 做 TTL 缓存 5m + 单飞（仅探针路径；本地目录直读不缓存）。应答带
`source ∈ {local, probe}` 说明本次数据源，排障用、前端不依赖。`models[]` 是**完整路径**
（`mount_path + "/" + 目录名`，2026-12-02 D-85：前端直接用作 `model_path`，不再自行拼挂载点
前缀——目录名 = 去掉该前缀）。平台**不登记模型**、不解释模型格式（§10.4：路径是不透明
字符串）。`available:false`（`model_dir_not_mounted` / `probe_unavailable` / `probe_failed`）都返回 200：
联想候选是**增强**，前端拿不到列表就回退普通手输框，绝不挡提交。

> Runner 注册**没有**运行时管理端点：目录自动发现（扫描 `runners/*/runner.yaml`），`deploy` / `clean` 角色仅内置、
> 用户注册拒绝（§5.1）；版本退役靠目录比对标 `orphaned`（`registry.Store.MarkRunnerOrphaned`，D-60）。

### 5.5 运维

`GET /healthz`（进程存活）、`GET /readyz`（DB + 存储可写 + 迁移版本；不含 K8s）、`GET /metrics`（Prometheus）。

### 5.6 访问令牌（PAT，D-83）

Agent / CLI / MCP 的机器凭据管理端点，完整语义与实现口径见 §2.5；此处只列目录。

| 方法 | 路径 | 说明 | 成功 |
|---|---|---|---|
| `POST` | `/api/v1/tokens` | 创建自己的 PAT（`{name, expires_in_days?}`；明文只回一次） | 201 |
| `GET` | `/api/v1/tokens` | 列出自己的 PAT（无明文，`preview` 前 12 字符） | 200 |
| `DELETE` | `/api/v1/tokens/{id}` | 吊销自己的 PAT（幂等；行保留供审计） | 200 |
| `GET` | `/api/v1/admin/tokens` | 全量列表（admin，审计 / 应急） | 200 |
| `DELETE` | `/api/v1/admin/tokens/{id}` | 吊销任意 PAT（admin） | 200 |
### 5.7 观测（只读，viewer+）

Genet + K8s 双源只读快照与阻塞诊断（2026-12-01）。全部 **降级 200**：`sources.{genet,k8s}.available=false`
时对应区块按「未知（-1）」渲染，前端**不得**把未知当作 0 / 无服务 / 无阻塞；单源降级只降对应区块，
另一源数字照常并标注「诊断不完整」。

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/api/v1/pool` | 资源池快照：设备三口径（物理 / 已分配 / 配额 / 可调度，mismatch 双值保留）、workload 双口径（Genet 队列整体 vs 集群本池 PodGroup，不得合并）、池节点与队列状态；TTL+单飞缓存。未配置 `AG_K8S_POOL_NODE_SELECTOR`（池节点按"带加速卡的节点"自动识别）时 `pool.nodes.selector_warning` 给出提示 |
| `GET` | `/api/v1/podgroups` | 本池 PodGroup 列表（含 conditions 原文） |
| `GET` | `/api/v1/services` | 服务（release）清单：状态、端点、Pod 就绪比、阻塞层/原因、归属（argus/外部） |
| `GET` | `/api/v1/services/{release}` | 单服务详情：Pod 明细、PG conditions、白名单内 K8s 事件、failure_message、Genet 原始快照 |
| `GET` | `/api/v1/blocked` | 阻塞诊断：16 条规则表命中项（layer/kind/subject/reason 原文/hint/evidence），按层排序 |

数据契约：计数 `-1` 表示来源未提供该口径（未知），与 `0` 严格区分；事件只收白名单类别与时间窗；
快照带 `generated_at` 与 `sources.*.stale` 角标。配置见 `AG_OBSERVE_*` / `AG_GENET_URL`（deploy/README
观测层章节有降级排查表，`tls_error` 先查 CA）。

### 5.8 部署 YAML 库（D-89）

一条条目 = 一组元数据（序号 / 模型 / 框架 / UCM / 机型）+ **多版本** yaml。yaml 原文对平台**不透明**
（与 `deploy.input` 透传口径一致）：只做语法级校验与 100 KiB 上限，语义归 Runner 与 Genet。
版本**追加式不可变**（只能追加，不能改写或删除已存在的版本），条目删除是**归档**（软删，行与版本保留）。
写操作与 `audit_log` 同事务提交（`object_type = deploy_yaml_entry`）。

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/deploy-yamls` | 条目列表（未归档，按序号升序；每条带 `latest_version` / `version_count`） |
| `GET` | `/deploy-yamls/{entry_id}` | 条目 + 全部版本元数据（不含 yaml 正文，带 `sha256` / `size_bytes`） |
| `GET` | `/deploy-yamls/{entry_id}/versions/{version}` | 单版本全文（含 `yaml`，可直接当 `deploy.input` 用） |
| `POST` | `/deploy-yamls` | 建条目并写入首版 yaml（v1） |
| `PATCH` | `/deploy-yamls/{entry_id}` | 只改元数据（省略的字段保留旧值；请求体带 `yaml` / `note` / `version` 一律 400，不静默忽略） |
| `POST` | `/deploy-yamls/{entry_id}/versions` | 追加一个不可变的新版本 |
| `DELETE` | `/deploy-yamls/{entry_id}` | 归档（软删）：列表不再返回，行与全部版本保留 |

校验失败 → 400 `VALIDATION_ERROR`，`detail.issues[].path` ∈ {`model`, `framework`, `ucm`,
`machine_type`, `yaml`, `note`}，`code` ∈ {`REQUIRED`, `INPUT_SYNTAX`（yaml 语法错误 / 控制字符，带 `line`）,
`INPUT_TOO_LARGE`, `TOO_LONG`, `UNSUPPORTED`（PATCH 试图改 yaml / note / version）}；
条目不存在或已归档 → 404 `NOT_FOUND`；请求体超过 1 MiB → 413。
`seq` 是稳定序号：创建时取当前最大值 +1，归档不重排、不复用。

### 5.9 镜像目录（只读，viewer+，D-90）

提交页镜像选择器的**只读**数据源：argusd 直连 Harbor（`imagereg` 包），凭据只在 argusd 侧
（`AG_HARBOR_USERNAME` / `AG_HARBOR_PASSWORD`，由 K8s Secret 注入），**不回浏览器、不进平台
`secrets` 表**。平台不托管镜像、不写镜像仓、不校验镜像存在性（§10.4：引用是不透明字符串）。

**降级即数据**：未配置（`registry_not_configured`）、凭据无效（`auth_failed`）、证书校验失败
（`tls_error`）、不可达 / 超时（`unreachable`）、上游异常（`upstream_error`）一律 **200 +
`available:false` + `reason`**——选择器是增强不是依赖，前端拿不到列表就退回手填，绝不挡提交。

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/images?keyword=&limit=` | 仓库树（`namespace` 目录 + `image` 仓库；标签不在树里）。关键字是**客户端**子串过滤（大小写不敏感，匹配仓库名与描述），`limit` 缺省 200 / 上限 1000（超限或非正整数 → 400）。仓库名命中 `AG_HARBOR_EXCLUDE_REPOSITORIES`（逗号分隔 glob，默认 `*/cache`）时从树里隐藏、且不占 `limit` 名额，隐藏数量见 `excluded_count`（#299：构建缓存仓库的 tag 是 sha256，不是可拉取版本）。一个仓库名同时是其他仓库前缀时，节点保持 `type=image` 且带 `children`（`is_leaf=false`），仍可选择。`truncated:true` = 命中 limit 或扫描页数上限仍有更多结果，提示收窄关键字。按 `(keyword, limit)` 缓存 `AG_HARBOR_CACHE_TTL`（默认 5m）+ 单飞 |
| `GET` | `/images/tags?image=&page=` | 某个镜像（`project/repository`）某一页的标签名（去重）。`image` 必填（缺 → 400 `VALIDATION_ERROR`，`detail.field=image`），`page` 从 1 开始（非法 → 400）。`next_page` 缺省 = 没有下一页。按 `(image, page)` 缓存同一 TTL + 单飞。多级仓库名的 `/` 在 Harbor 路径里编码两次（`%252F`），否则 Harbor 路由会 404 |

失败**不缓存**（下次请求重打 Harbor）。上游路径：仓库列表 `GET {harbor}/api/v2.0/repositories`
（分页），全局接口不可用且给了关键字时回退 `GET {harbor}/api/v2.0/search?q=`；标签走
`GET {harbor}/api/v2.0/projects/{project}/repositories/{repo}/artifacts?with_tag=true`。
Harbor 未配置（`AG_HARBOR_URL` 为空）时两个端点都直接回 `available:false`，不做任何外呼。

---

## 6. 分页、过滤与排序

```http
GET /api/v1/tasks?status=running,queued&limit=50&cursor=eyJ0cyI6...
```

```json
{ "items": [ ... ], "next_cursor": "eyJ0cyI6..." , "has_more": true }
```

- `cursor` 不透明，服务端编码 `(submitted_at, id)` 倒序；客户端只回传。
- `limit` 默认 50、上限 200。
- 多值过滤用逗号；未知过滤字段返回 400。
- 排序固定为提交时间倒序；runner 列表按 `(task_id, attempt_no, seq)`。

---

## 7. SSE

```http
GET /api/v1/tasks/t-20261110-0001/events
Accept: text/event-stream
Last-Event-ID: 42
```

```text
id: 43
event: runner_finished
data: {"seq":43,"type":"runner_finished","task_id":"t-20261110-0001","attempt_no":1,"runner_seq":3,"at":"...","payload":{"status":"failed","error_code":"RUNNER_NONZERO_EXIT"}}
```

规则：

| 项 | 规则 |
|---|---|
| 回放 | 从 `Last-Event-ID+1` 开始；窗口 24h、单次 ≤1000 条；越窗发 `event: resync_required`，客户端整页重建 |
| 心跳 | 15s 一行 `: ping` |
| 断开 | 服务端 60s 无事件或客户端断开即释放；客户端指数退避重连（1/2/4/8/30s） |
| 并发 | 同一用户同一 Task 的连接上限（P1 限流位），超限返回 429 |
| 内容 | 只发状态事实，不发日志正文、不发凭据 |

事件类型（ARCHITECTURE §12.6）：`submitted`、`state_changed`、`runner_started`、`runner_finished`、
`exports_harvested`、`clean_finished`、`cleanup_failed`、`task_finished`、`report.written`、`resync_required`。

> `cleanup_failed`（D-54 沿用）：Task 已终态但 **service-clean 未通过判干净校验**（`GET /releases/{name}` 仍 200，
> 或 DELETE 失败）时发出，`payload = {release_name, clean_state, cleanup_errors[], verified_at}`。它**不改变 Task
> 终态**，只是把"资源没删干净"这件事暴露出来；失败项进 §9.3 重放清单，重放成功后事件与落档同步更新。

---

## 8. 取消、重试与重复调用语义

| 操作 | 前置 | 返回 | 重复调用 |
|---|---|---|---|
| `cancel task` | 非终态 | 202 + `{task_id,status:"cancelling"}` | 已是 `cancelling/canceled` 返回 200 同状态 |
| `skip runner`（`POST /tasks/{id}/runners/{seq}/skip`，D-84） | Task 非终态；runner 非终态；`role ≠ clean` | 202 + `{task_id, attempt_no, seq, status:"skipped", reason:"manual_skip"}` | 已 `skipped` → 200 同状态；其他终态 → 409 `CONFLICT`；`clean` → 409 `CONFLICT detail.reason=clean_not_skippable` |
| `retry task` | Task 终态且未达 attempt 上限 | 202 + `{task_id, attempt_no, status:"queued"}`（新 attempt 全量重跑含 fresh deploy） | attempt 达上限 → 409 `ATTEMPT_EXHAUSTED`；已在执行 → 409 `CONFLICT` |
| `replay clean`（`POST /tasks/{id}/clean`） | 目标 attempt 含部署、无成功 clean 记录（或显式 `force`）、Task 终态 | 202 + `{task_id, attempt_no, runner:{seq,name,status}}`（重放执行定位） | 无部署 `no_deploy` / `provider=existing`（无可拆除对象）`nothing_to_clean` / 已有成功记录 `clean_already_verified`（未 force）/ 非终态 `task_running` / 重放进行中 `clean_replay_in_progress` → 409 `CONFLICT`；重放失败不改终态，可再次重放 |

取消与自然结束竞态：服务端以先落库状态为准，客户端以 SSE 推送为最终结果（不做乐观更新）。

> 取消语义（§7.6）：先终止当前 runner（Executor 删 Job），`pending`/`queued` 的 runner 标 `skipped(reason=canceled)`
> 传播到 clean 为止，然后**追加执行 service-clean**（若含部署），clean 结束后 Task 才落 `canceled`。
> clean 自身失败记 `cleanup_failed`，不改变终态。

---

## 9. 限流与配额

| 项 | P0 默认 |
|---|---|
| 单用户写请求 | 10 rps（令牌桶，超限 429 `RESOURCE_EXHAUSTED`） |
| SSE 连接 | 每用户 20、每 Task 5（P1 可配） |
| 单 Task runner 数 | 200（`TASK_TOO_LARGE`） |
| 单 Task attempt 数 | 默认 3（`POST /tasks/{id}/retry` 超限 409 `ATTEMPT_EXHAUSTED`，§12.7） |
| 全局并发 runner 数 | 20（排队不拒绝，返回 `waiting_reason`） |
| 请求体 | 1 MiB（413 + `VALIDATION_ERROR`） |

---

## 10. OpenAPI 与契约测试

- `server/api/openapi.yaml` 是唯一机器契约；服务端与前端按它实现最小 DTO，当前不使用 oapi-codegen/openapi-typescript 生成门禁。
- CI：Redocly lint + `tools/contract --mode spec` + `make sync-spec` 后检查 diff；契约解析、检查失败或副本漂移即阻断。
- 每个错误码至少一个 handler 测试断言 `code` 与 HTTP 状态；`tools/contract` 对错误码枚举做文档↔契约↔`domain/codes.go` 三方比对（本仓没有独立 `schemas/` 目录，样例校验直接走 openapi 定义的 schema）。
- 新增字段属兼容变更；删改字段、改枚举值属破坏性变更，走 ARCHITECTURE §15 并升版本。

---

## 11. 示例：一次完整调用

```bash
# 1) 提交
curl -sS -X POST "$API/api/v1/tasks" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/yaml" \
  --data-binary @task.yaml

# 2) 轮询状态
curl -sS "$API/api/v1/tasks/t-20261110-0001" -H "Authorization: Bearer $TOKEN"

# 3) 订阅事件
curl -N "$API/api/v1/tasks/t-20261110-0001/events" \
  -H "Authorization: Bearer $TOKEN" -H "Last-Event-ID: 0"

# 4) 取结果（runner seq=3 的 result.json）
curl -sS "$API/api/v1/tasks/t-20261110-0001/attempts/1/runners/3/result" -H "Authorization: Bearer $TOKEN"

# 5) 下载原始产物
curl -OJ "$API/api/v1/tasks/t-20261110-0001/files?path=runners/performance-sweep-a1b2c3/raw/perf.xlsx" \
  -H "Authorization: Bearer $TOKEN"

# 6) 失败后整 Task 重试（新 attempt，全量重跑含重新部署）
curl -sS -X POST "$API/api/v1/tasks/t-20261110-0001/retry" -H "Authorization: Bearer $TOKEN"
```
