# Web UI 与交付实现方案

> 本文是 `design/ARCHITECTURE.md`（下称 ARCHITECTURE，**v2.0**）在**前端与交付**两个面上的落地细化：只回答"怎么做"，不重述裁决。本文已按 D-66～D-73 同步（/tasks 路由、runner 管道时间线、部署 XOR 外接提交卡、整 Task 重试）。与 ARCHITECTURE 冲突时以它为准；本文给出的端口、超时、阈值都是**可调整的默认值**，改的时候同步 `control-plane.md` / `execution.md`。既定选型不再论证。

---

## W 部分 · 前端

### 1 技术栈与目录结构

| 关注点 | 选型 | 结论与理由 |
|---|---|---|
| 框架 | React 19 + TypeScript 5.x（`strict`，`noUncheckedIndexedAccess`） | 无 SSR 需求，SPA 足够（§11.4） |
| 构建 | Vite 7，`build.target=chrome110` | 内网 Chrome，无需 polyfill |
| 路由 | TanStack Router（文件式路由 + `beforeLoad` 取会话） | 类型安全 search params：`?node=runner:3&attempt=1` 可分享、可前进后退 |
| 服务端状态 | TanStack Query v5，`staleTime` 30s，终态对象 `Infinity` | 不做全局 store：Architecture 要求 UI 不持有 API 之外的状态（§2） |
| API 客户端 | 手写最小 TypeScript DTO + `fetch` 封装，MSW/Playwright 请求契约测试 | 与 `server/api/openapi.yaml` 同源；当前没有 openapi-typescript/openapi-fetch 生成门禁 |
| 样式 / 组件 | **Tailwind CSS v4 + shadcn/ui**（Radix 底座，CSS 变量主题） | 决策 K-2：原型只作风格参考；主题色板从原型 tokens 映射，交互与可访问性用 shadcn 现成实现 |
| 图标 | `lucide-react`（shadcn 默认） | 与组件库同源，避免第二套图标集 |
| 虚拟滚动 | `@tanstack/react-virtual` | 日志与长表格，见 §6 |
| YAML 编辑 | CodeMirror 6（`@codemirror/lang-yaml`），**仅提交路由懒加载** | dry-run 要按行标错，需要带 range 的解析器；不用 textarea 叠色层（IME 与滚动同步问题） |
| 测试 | Vitest + MSW 单测、Playwright e2e（见 §13） | 与后端共用同一份 OpenAPI 声明，不手写 mock 类型 |

```text
web/
├── index.html / vite.config.ts / components.json      # shadcn 配置
├── src/
│   ├── main.tsx                  # QueryClient / Router / 全局样式
│   ├── routes/                   # 只放路由装配，不写业务逻辑；__root 即 AppShell
│   │   ├── tasks.index.tsx  tasks.$taskId.tsx
│   │   ├── submit.tsx            # 一张提交卡：部署 XOR 外接
│   │   └── runners.index.tsx   profiles.tsx   dashboard.tsx(P1)
│   ├── components/               # ui/（shadcn 生成）+ app/（AppShell、PipelineTimeline、LogViewer…）
│   ├── features/                 # 一能力一目录：组件 + hooks + 纯函数
│   │   └── task-list/ task-detail/ pipeline-timeline/ submit/ logs/ runners/ report/ retry/ board/
│   ├── lib/                      # api(generated) / query / sse / copy.ts / format.ts
│   └── styles/                   # globals.css（Tailwind + 主题变量）/ fonts.css
└── scripts/subset-fonts.mjs      # 字体子集重建，见 §5
```

切分规则：**`routes/` 里不出现 `fetch` 与状态机判断**；一个能力一个 `features/<name>/`，跨能力复用的只有 `components/` 与 `lib/`。`components/ui/` 只放 shadcn 生成/定制组件，不放业务逻辑。新 Runner 上线不改前端（§11.4），因此 `features/` 里不允许出现按 Runner 名分支的代码。

### 2 页面 ↔ 原型映射

> v2 路由全面 `/tasks` 化（D-73）：`/runs` 系列并入 `/tasks`；Task 详情按统一结果工作区呈现（无 DEPLOYING / CLEANUP 阶段图，D-70）。

| 路由 | 页面 | 右栏 | 数据来源 | 原型截图 |
|---|---|---|---|---|
| `/` | **概览 = 系统状态 + 全量 Task 表**（D-62）：KPI 四卡（紧凑档：p-4 + 24px 数值）+ **完整 Task 表格**（Excel 式列筛选 + 分页 + 深链 URL）；「进度 / 结果」列把**执行进度**（已结束 E / T，运行中标注部署排队或执行中）与**执行结果**（失败 / 成功 / 跳过 / 取消分段，失败最先）分开表达（#114，口径 = `succeeded+failed+skipped+canceled` / total）；右上「新建 Task」。搜索框只做**页内查找**（`GET /tasks` 契约无名称/ID 查询参数，未知过滤字段返回 400）：输入框 placeholder、命中计数与空态都写明"在当前页 N 条内查找，不跨页"，只有关键字时空态不提示"放宽列筛选"（#113；全量搜索需后端支持，单独开 Issue）。**刷新口径**：排队摘要每 30s、KPI（`getDashboardStats` 在真实接口下是 tasks×200 + runners + queue-status 三次请求）每 60s 自动重拉，页面不可见时不打；Task 表**不自动刷新**（§2.4），页头「刷新」一键重拉三路并标出更新时间；行可点（鼠标点行内非交互区域进详情，键盘走名称链接）。右上「新建 Task」 | 无（宽表，右栏取消；排队信息并入 KPI 区） | `GET /tasks`、`GET /tasks/facets`、`GET /queue-status`（30s 轮询） | `dashboard.png` |
| `/runs` | **仅作兼容重定向**：`/runs?<query>` → `/?<query>`（保留全部筛选与分页参数，旧链接与文档不失效）；`/runs/{id}` → `/tasks/{id}` | — | — | `runs.png` |
| `/tasks/$taskId` | 详情：页头 = **Task 名** + 状态徽标 + 可复制的 ID + 提交人 / 时间 / 耗时。主体是唯一的 **Task 结果工作区**：结论摘要 → 左侧 Runner 导航（测试与检查 / 系统步骤）→ 右侧当前 Runner 的结果 / 日志 / 文件 / 执行信息 → 可折叠执行事件。**没有页面级「结果 / 执行细节」双 Tab，也没有 Attempt 切换**：重新提交生成新 Task，历史记录由新 Task ID 区分；API 内部的 attempt 定位字段不向用户暴露。 | 无独立右栏 | `GET /tasks/{id}` + `events/history` + SSE + 当前 Runner 的 result / logs / artifacts | `run-detail.png` |
| `/tasks/$taskId?runner=N&view=result\|logs\|files\|info` | 当前 Runner 与工作视图深链（`replace`，不堆历史）：缺省选中正在跑的 Runner（日志）、失败 Runner（日志）或第一个有测试结果的 test / pre_check Runner（结果）。等于缺省值时不写参数，非法值静默回退并删除。旧 `tab=result\|detail` / `node=runner:N` / `attempt=N` 链接只作兼容迁移。 | — | `GET /tasks/{id}/runners/{seq}/result`、`/logs`、`/artifacts`、`GET /tasks/{id}/files?path=` | `run-detail.png` |
| `/tasks/$taskId/file?path=&seq=` | **Task 详情上的文件弹窗**：桌面大弹窗承载 JSON / CSV / HTML / 文本预览与下载，背景保留当前 Task。URL 不变，刷新、收藏与分享仍可直接打开；关闭回到该 Task。所有现有 `/file` 入口共用这一形态。关闭的两种路径：站内打开 → `navigate(-1)`，原样回到打开前的 `runner/view`；直接加载的文件链接 → 回到干净的详情地址（只保留 `runner` / `view`） | 无独立右栏 | 复用 `GET /tasks/{id}/artifacts` 与 `/files?path=` | — |
| `/tasks/$taskId?runner=<deploy_seq>&view=logs` | deploy Runner 日志：用分段控件区分 **Runner 日志 / 服务 Pod 日志**；后者按 Pod 与容器分页签，显示重启/gap/collection stopped 标记。Pods 拓扑与部署快照收在「执行信息」，不再独立占一个部署页面块 | 无独立右栏 | `GET /tasks/{id}/deploy`、`GET /tasks/{id}/deploy/logs?pod=`、Runner logs | `deploy-logs.png` |
| `/submit` | 提交 Task：**单页专业表单，按主次分四块**（#111，不做成向导）：① **服务来源**卡（Segmented「平台部署 / 已有服务」显式互斥，当前 deploy runner 的版本 / input_format / clean 注入可读；YAML 状态三态——空白=中性"尚未填写"、语法错误、语法有效并注明"配置完整性以提交校验为准"，空白不显示"配置有效"）；② **测试配置**卡（Task 名称 + runner 通用输入行，示例可查看 / 填入，校验与格式化就地生效）；③ **高级配置**（env / secrets / precheck / 执行环境折叠为一组，已填内容或 off 时自动展开；能力一个不少）；④ **提交检查与动作**（sticky 页脚：服务来源 / Runner 输入 / 校验状态三枚检查 chip +「校验」secondary +「提交」primary 蓝色主按钮） | 参数说明（只读，来自 `runner.yaml.parameters`） | `GET /runners`、`POST /tasks?dry_run=true`、`POST /tasks` | `submit.png` / `submit-no-deploy.png` |
| `/runners` | Runner 目录：名称、版本、role、失败策略、`input_format`、参数数、exports/consumes；`?open=<name>` 打开详情抽屉（参数清单、env 声明、placeholder、镜像） | 注册规则 | `GET /runners`、`GET /runners/{name}` | `testers.png` / `tester-drawer.png` |
| `/profiles` | 执行环境：Profile / 集群 / 命名空间 / 挂载 | 边界说明 | `GET /profiles` | 无独立截图，见 `run-detail.png` 右栏 |

**访问令牌（PAT，D-83）不做独立路由页**：入口在**顶栏用户下拉**（`UserMenu`，仅 OIDC 会话显示「访问令牌」项；dev 模式鉴权不消费 PAT，不显示）。下拉项打开 `AccessTokenDialog` 弹层（`md` 尺寸）：

- **创建**：备注名输入 + 「生成」；201 明文（`ag_pat_…`）用一次性警示块展示（`border-warn/30 bg-warn-weak` + `role=alert`），一键复制 + 注入方式提示（`$env:AG_TOKEN` / `--token`），**关闭弹层即清，绝不跨会话残留**；
- **列表**：自己的令牌（`GET /api/v1/tokens`），每行显示 name、`preview`（等宽）、创建 / 到期 / 最近使用、状态徽标（已吊销 err / 已过期 warn）；**手动刷新**（ghost「刷新」按钮重拉，不自动轮询——与"列表不自动刷新"的平台行为约定一致）；
- **吊销**：`dangerGhost` 两段确认（先「吊销」→ 3s 内点「确认吊销」，失焦复原），成功后 toast「使用它的 Agent / CLI 会立即收到 401」并重拉列表。

覆盖自检（§11.2 P0）：列表 ✅、统一结果工作区 ✅、三格式结果 ✅、Runner / 服务 Pod 日志 ✅、Runner JSONL 双模式提交（D-88）✅、Runner 目录 ✅、取消与修改后重新提交（新 Task）✅、环境信息 ✅、**访问令牌（用户下拉）✅**。看板为 P1（§11.4），路由保留、导航项按 `flags.board` 隐藏。

### 2.1 Task 详情：一个结果工作区，按 Runner 组织一切

人打开 Task 后不应先判断信息属于「结果」还是「执行细节」。页面级双 Tab 取消，Runner 是唯一的浏览上下文：

| Task 状态 | 默认 Runner / 视图 | 其它内容的去处 |
|---|---|---|
| 成功 | 第一个有结果文件的 test Runner（其次 pre_check）/ 结果。HTML > CSV > JSON 是默认阅读顺序；同时存在时用轻量分段控件切换，JSON 指标支持搜索 | 日志、当前 Runner 文件、输入与镜像等执行信息都在右侧工作视图 |
| 失败 / 服务不可用 | 第一个 failed Runner / 日志；摘要说明失败阶段、跳过影响与重新提交新 Task 的下一步 | deploy / clean 收在「系统步骤」；失败时仍可直接切换 |
| 已取消 | 被终止或最后一个已执行 Runner / 已有结果或日志 | 已生成文件保留，不把跳过显示成 0 指标 |
| 运行中 | 当前 running / preparing Runner / 日志，保留跟随最新与上滚暂停 | 结果占位，活动 Runner 推进时自动跟随 |

「文件」只列**当前 Runner** 的产物，不提供“当前 / 全部文件”切换。Task 级完整材料由页头「打包下载」承担。文件按 path 去重、搜索、类型过滤、每页 50 条；展示路径去掉 `runners/<runner>/` 存储前缀。deploy Runner 的「日志」再区分 Runner 自身与服务 Pod（PR #191），Pod 日志按 Pod / 容器分页签，保留重启、gap 与 collection stopped 标记。

重新提交一律生成新 Task，UI 不提供 Attempt 切换或历史 attempt 只读概念；API 与存量存储中的 attempt 字段仅为内部兼容定位，不进入用户文件结构。

### 2.2 导航可见性（按 `07 §2.3` 的角色矩阵，不在前端另造规则）

| 导航项 | viewer | operator | admin |
|---|---|---|---|
| 概览 / 提交 Task / Runner 目录 / **集群与队列** | ✅ 可见（提交按钮对 viewer 置灰） | ✅ | ✅ |
| **访问令牌**（顶栏用户下拉项，非导航页；仅 OIDC 会话显示，D-83） | ✅ | ✅ | ✅ |
| **管理台**（Profile / Cluster / Secret 引用 / 审计 / 清理产物） | —（不显示入口，直接访问显示无权限页） | — | ✅ |

> `集群与队列` 对 viewer **可见是设计要求的**：普通用户要能自己判断"卡在队列还是卡在平台槽位"（`ARCHITECTURE §10`）；它只读，不提供运维写操作。

**用户头像（程序化、随机外观）**：顶栏与用户菜单展示一个内联 SVG 机器人头像，造型参考 BotStyle Studio（squircle / blob / hexagon 等），由 `GET /me` 的 `user` 做 32 位哈希后确定性生成——同一用户刷新/换设备不变，不同用户自然分散；纯前端、零网络、零新依赖。头像只是身份装饰，**不承载权限信息**，角色仍以 `/me` 的 `role` 与服务端 403 为准；`dev` 模式下 subject 为空时回退到 `argus`。

### 2.3 错误与失败的呈现（三件套，不许只有 toast）

实测过的一次事故：提交失败的错误条渲染在表单最顶部、而用户视线停在底部按钮上，`[role=alert]` 的 `top=-279`、`inViewport=false`——错误"存在但看不见"。所以规则是：

1. **必滚到位**：校验/提交失败后 `scrollIntoView({block:'center'})` 把错误摘要滚进视口，并把焦点移到摘要容器（`role="alert"` + `aria-live="assertive"`，容器 `tabIndex=-1`）。
2. **字段级映射**：后端 `detail.issues[].path`（如 `task.name`、`task.runners[0].execution.profile`、jsonl 的 `line+field`）必须落到对应输入框——`aria-invalid` + 红边 + 字段下方一行红字；摘要里的每条可点击跳过去。**不要**把 issues 塞进一个 JSON 块里让人自己读。
3. **可复制、不自动消失**：摘要常驻，展示 `code` / `message` / `retryable` / `trace_id`（**一键复制**）——用户报障时唯一需要粘的就是 `trace_id`。

toast 只用于"成功且不需要后续动作"的反馈；需要用户动作的（复制 Task ID、跳详情、看失败项）一律用页面内区域 + 明确按钮。`dry_run`（校验）与真正提交用同一套呈现。

### 2.4 右栏文案：写给人看，不写接口名

右栏说明卡不许出现内部接口与实现措辞（"KPI 由 /tasks 与 /queue-status 现算，P0 没有独立看板接口""分页是游标：只回传 `next_cursor`""SSE 实时推送"这类）。要写**用户能拿去做判断的话**，例如：

- 概览右栏：「队列满 = 等资源；队列空还在排队 = 卡在平台槽位」
- 部署节点右栏：「queued / accepted 是平台推断的阶段，以 Genet 实际进度为准」
- 列表右栏：「列表不会自动刷新，切页或点刷新才更新」这类**行为**说明，而不是协议说明
- 事件流卡：「连接断开会自动重连；状态以列表页为准」

技术细节留在 `design/` 与 runbook，不进 UI。
**页面级操作只放页头**，"新建 Task"只在左导航与看板（原型约定）；详情页页头只放「重试（新 attempt）/ 取消 Task / 返回列表」这类操作当前对象的按钮。

> **原型的定位（K-2）**：原型只作**风格参考**——布局骨架、信息层级、状态谱、配色倾向可以照搬，但实现用 Tailwind + shadcn 重建，**不要求像素一致**，也不复制原型的 CSS 类名与自研组件。两处按 ARCHITECTURE 补齐：① 原型刻意不展示节点 / NPU / GPU 用量、概览页不放主按钮，§11.4 要求看板含节点资源块与右上「新建 Task」入口；② 原型的执行链路是顺序链，v2（D-69）与之对齐——**管道严格串行**，时间线渲染为单链逐节点展开，不存在并行节点。

### 2.5 全站可理解性约束（2026-12-03 全项目审视）

- **数量必须有口径**：概览显示「终态成功率（成功 / 已结束 Task）」；Runner 目录分别显示可用与已退役数量，支持名称 / display_name 搜索，角色与失败策略用中文。
- **同一动作必须同名**：Runner 输入的局部检查叫「校验输入」，整个 Manifest 的服务端 dry-run 叫「校验全部配置」。precheck 旁直接说明 auto 先探活、off 直接测试。
- **内部标识不进入用户路径**：集群排队列表与 Endpoint 持有者不再显示 seq；Task / Runner 链接使用名称。`attempts` 在 API 页标为「历史兼容」，文档只把 attempt 级端点描述为旧记录兼容入口。
- **错误只说一次且给下一步**：资源池源状态不重复堆相同错误，详细原因保留在降级 Banner；Volcano 不可用时区分未安装、无权限、调度器不可达，并说明平台槽位仍有效及未知不等于 0。
- **语言一致**：管理台使用执行环境 / 集群 / 共享挂载 / 凭据引用 / 审计日志，避免中英文混排。
- **文档是新用户路径的一部分**：结果工作区、三格式结果、服务 Pod 日志、TQDM、zip 顶层 result 与重新提交新 Task 都进入 `/docs`；不再出现“未发布 CLI”、旧目录或旧重试建议。

### 3 数据层

**缓存键**（前缀即失效粒度，禁止在键里放数组对象，避免序列化不稳定）：

```ts
export const qk = {
  tasks:    ['tasks', 'list', filter] as const,          // filter 扁平化为 string
  task:     (id: string) => ['tasks', id] as const,
  attempts: (taskId: string) => ['tasks', taskId, 'attempts'] as const,
  runners:  (taskId: string, n: number) => ['tasks', taskId, 'attempts', n, 'runners'] as const,
  runner:   (taskId: string, n: number, seq: number) => [...qk.runners(taskId, n), seq] as const,
  result:   (taskId: string, n: number, seq: number) => [...qk.runner(taskId, n, seq), 'result'] as const,
  deployState: (taskId: string, n: number) => ['tasks', taskId, 'deploy-state', n] as const,
  logs:     (path: string, offset: number) => ['logs', path, offset] as const,
  // 低频：['board'] / ['runners'] / ['runners', name] / ['profiles'] / ['secrets'] / ['session']
};
```

**SSE 与 Query 的合并**（`lib/sse/useTaskEvents.ts`；**日志内容不走 SSE**，由日志面板自己读流，见 §4.3）：

| 事件 `type`（`control-plane.md` C-9.1） | 客户端动作 |
|---|---|
| `task.submitted` | 失效 `['tasks','list']`（新建跳转走详情，不依赖该事件） |
| `task.state_changed` | `setQueryData` 局部 patch 状态；**同时** `invalidateQueries(qk.attempts(id))` |
| `runner.state_changed` / `runner.started` / `runner.finished` | `invalidateQueries(qk.runners(id, attempt_no))` + `invalidateQueries(qk.result(id, attempt_no, seq))`；不 patch，留给服务端算 |
| `exports.harvested` | 失效 `qk.runner(id, attempt_no, seq)`（exports_ref 更新） |
| `deploy.state_changed` | 失效 `qk.deployState(id, attempt_no)`（phase / 水位 / Pod 数可能变）；日志面板另行 refresh 页签 |
| `clean.finished` / `task.finished` / `report.written` | `task.finished` 时 `invalidateQueries(qk.task(id))` + `['tasks','list']` 并关闭连接；`report.written` 失效 `report` 与 `artifacts` |

规则（按序执行，缺一不可）：
1. **seq 去重**：信封 `{seq, type, task_id, attempt_no?, runner_seq?, at, payload}`，`seq` 在 Task 内单调递增（服务端 `events.seq` 生成，见 `control-plane.md` C-9.2）。客户端 `lastSeq` 存在 `sessionStorage["sse:"+taskId]`，收到 `seq <= lastSeq` 直接丢弃。
2. **Last-Event-ID 重连**：请求头带 `Last-Event-ID: <lastSeq>`，服务端从 `seq+1` 回放（窗口 24h、单次上限 1000 条；C-9.2），超出窗口/条数时服务端发 `resync_required` → 客户端整页失效重建。
3. **不用原生 `EventSource`**：要带 `Last-Event-ID`、要在 401 时跳 OIDC 而不是静默重连、要在 `document.visibilityState==='hidden'` 时暂停。用 `fetch` + `ReadableStream` + `AbortController` 自写 ~120 行（`text/event-stream` 按 `\n\n` 切帧）。
4. **心跳与退避**：服务端 15s 一条 `: ping`；客户端 60s 收不到任何帧即重连，重连退避 1s → 2s → 4s → 8s → 上限 30s；连续 3 次失败降级为 5s 轮询 `GET /tasks/{id}`，恢复后回切并停轮询。
5. **单连接**：连接挂在 `/tasks/$taskId` 路由的 `beforeLoad` context 上，详情页内切节点/切 attempt **不重建**连接。

```ts
// lib/sse/useTaskEvents.ts —— 只管连接、去重、合并；事件集合与信封以 C-9 为准
const onFrame = (e: Envelope) => {
  if (e.seq <= lastSeq) return;                       // ① 回放与重连都可能重复
  lastSeq = e.seq; persist(taskId, lastSeq);
  switch (e.type) {
    case 'task.state_changed':
      patchState(e); qc.invalidateQueries({ queryKey: qk.attempts(taskId) }); break;
    case 'runner.state_changed': case 'runner.finished':
      qc.invalidateQueries({ queryKey: qk.runners(taskId, e.attempt_no!) }); break;
    case 'deploy.state_changed':
      qc.invalidateQueries({ queryKey: qk.deployState(taskId, e.attempt_no!) }); break;
    case 'task.finished': qc.invalidateQueries({ queryKey: ['tasks'] }); ctrl.abort(); break;
  }
};
```

**错误码 → 全局提示**（附录 D 全集的 UX 归类，`lib/copy.ts` 一张表驱动）：

| 呈现 | 错误码 | 行为 |
|---|---|---|
| 顶部 banner（不自动消失） | `PRECHECK_FAILED`、`ENDPOINT_UNREACHABLE`、`EXECUTOR_UNAVAILABLE`、`INTERNAL_ERROR` | 带排查方向（§7.5；Task 级 `service_unavailable` 用同一 banner 形态），提供"复制诊断信息" |
| 表单字段级 | `VALIDATION_ERROR`、`TASK_TOO_LARGE`、`RUNNER_NOT_FOUND`、`EXECUTION_PROFILE_NOT_FOUND`、`CONFLICT` | 按 `error.detail.path`（`runners[2].input`（jsonl 另带 `line`）/ `deploy` / `env.KEY`）定位到控件；YAML 侧再带 `line/col` |
| toast（一次）/ 静默 | `CANCELED`、`NOT_FOUND`（对象已变，刷新列表）；`CLEANUP_FAILED` 只在事件栏与看板计数出现，不影响 Task 结果（§6.6） | 文案指明对象已失效，不铺满屏幕 |
| 内联在对象卡上（不弹窗） | `RUNNER_TIMEOUT`、`RUNNER_NONZERO_EXIT`、`RESULT_MISSING`、`RESULT_INVALID`、`EXPORT_INVALID`、`ATTEMPT_EXHAUSTED`、`ARTIFACT_QUOTA_EXCEEDED`、`IMAGE_PULL_FAILED`、`MOUNT_UNAVAILABLE`、`PRECHECK_FAILED`、`ENDPOINT_UNREACHABLE` | 显示码 + 中文说明 + `retryable` 徽标；结果页的「重试」按钮 = 整 Task 新 attempt（二次确认"将重新部署"） |
| 跳转登录 | `UNAUTHENTICATED` | `location.assign('/auth/login?return=' + encodeURIComponent(current))` |
| 只读降级 | `FORBIDDEN` | 隐藏写按钮 + 页头提示"当前角色 viewer"；**以服务端返回为准**，不在前端推断角色 |

**分页**：一律游标，不用 offset。`GET /tasks?limit=50&cursor=<opaque>` → `{items, next_cursor}`；游标由服务端编码排序键 `(submitted_at DESC, id DESC)`，客户端只回传不解析。前端 `useInfiniteQuery`，`limit` 默认 50、上限 200。日志是唯一例外（按字节 `offset`，见 §4.3）。

### 4 关键交互实现

#### 4.1 提交页

| 控件 | 实现 | 明确不做 |
|---|---|---|
| runner JSONL 输入（D-88） | 每个 runner 仍只有一个 `input` 原始字符串，以「原文 / 结构化」分段切换；`placeholder` 取 `runner.placeholder`（与 `input_format` 同格式，D-67）；下方静态提示"公共参数（`AG_SERVED_*`）由平台经环境变量注入，不需要写在输入里" | 不新增提交字段，不自动注入 `default`，不按 Runner 名写专属表单；Agent / CLI / API / Runner 契约不变 |
| JSONL 原文模式 | CodeMirror 6（等宽 12.5px / 1.7 行高），开启**软换行**（仅视觉折行，不插入换行）；按实际渲染内容增高、封顶 50vh，用户手动调高后优先用户高度；保留语法高亮、逻辑行号、错误标行与即时语法/类型/required 校验。「校验输入 / 格式化 / 填入示例」只在此模式显示，格式化失败行原样保留 | 前端校验不替代服务端 dry-run；不做范围/枚举/路径/跨字段等业务语义校验 |
| JSONL 结构化模式 | **默认视图是原始 JSONL**（2026-12-05，D-88），结构化为可选切换。按 `parameters` 生成多记录编辑器，新增、删除、编辑时保持记录顺序；`required: true` 字段默认显示，optional 字段手动添加，object/array 只用通用 JSON 子编辑器。桌面普通参数两列且字段名与控件同行，Runner `description` 由参数名后的问号 Tooltip 展示（支持悬停与键盘聚焦），只有错误就地向下展开，窄屏收为单列。以原文为权威，仅重写被编辑记录；未知字段、注释、空行与未编辑记录无损保留，非法原文标错且不得静默转换，无法安全映射时禁止切入结构化模式并提示；无 `parameters` 时不从样例或现有记录猜 required | 不递归生成嵌套业务表单，不把默认值写入未编辑记录；服务端 dry-run 与 D-67 校验职责不变 |
| Runner 输入 / 部署 YAML 展开 | 复用文件预览的 `Dialog size="xl"`，展开后只保留弹窗内一份编辑器。结构化模式使用记录行 × 参数列的可编辑表格，列宽按类型设下限、超出横向滚动，支持添加可选列与逐行增删改；原始 JSONL 使用同一原文编辑器并可直接粘贴/输入。服务部署 YAML 同样支持大窗编辑并保留行号与错误定位。关闭后焦点回到展开按钮 | 不生成第二份提交状态，不改变 `input` 原文契约；表格空单元格不自动写入空字符串、0 或默认值 |
| YAML 结构化模式（D-90） | 仅当 `runner.yaml` 声明 `input_view`（白名单，当前 `uc-stack-v3`）时提供；**默认视图是原文 YAML**，结构化为可选切换。切换有解析护栏：原文解析失败、顶层不是映射、`roles` 不是列表时禁止切入并提示，不得静默转换。第一版覆盖角色列表（名称 / 镜像 / `replicas` / `podsPerInstance` / `launch` / `http.ports` + `servingPods` / `resources.requests|limits` / `script` + `files[路径]=正文` / `dependencies`）与方案关系（`service` / `gang` / `monitoring` / `environment.queue`），其余字段（含 `podDefaults` / `podOverrides` / `environment.nodeEnv` / storage / affinity）走**通用字段树**（增删键、类型切换、列表上移下移、**删除 = 恢复继承**、`null` 与删除区分）。编辑以 `StackChange{path,value}` 打在 YAML AST 上：**语义、注释、锚点 / alias、merge key、键序不得丢失**；未知字段不丢。每个字段挂问号 Popover（markdown，大白话 + 示例作 placeholder） | 不保证字节级格式（整份文档重序列化会重排缩进与引号）；不做 storage / affinity / leader-worker / node-env 等专用控件；不做 values 业务语义校验与拦截（`service.role`、`roles[].http.ports` 等仍归 Runner 预检）；不预填默认值；不按 Runner 名硬编码视图 |
| 部署描述的指引来源（D-90） | 结构化视图**不自己编指引**：① `runner.yaml.description`（「写 values 的要点 A–F」，唯一权威副本）整段渲染成默认展开的「怎么填」面板；② `runner.yaml.placeholder`（实测跑通的一份 values）解析成**示例值**——字段占位、资源键候选、「按示例补全这个角色」（只补没填的键，不覆盖已填内容）、工具栏「填入示例」；③ 工具栏「从部署 YAML 库选择」列出 D-89 的条目，回填最新版本原文（可继续改） | 字段文案（`stack-field-copy.ts`）只解释语义，不给具体值；不预填默认值到未编辑内容；不把 runner 的 description 改写成平台自己的说明 |
| 提交前提示（D-90） | 结构化视图按当前草稿给**非拦截**提示：缺 `service.role`、没有任何 `roles[].http.ports`、缺 `environment.queue`、角色缺镜像、启动命令指向的文件不存在、compute 角色缺加速卡——对应 runner 预检与 Genet 硬约束里「白等几小时 / POST 前被拒」两类最贵的错 | 不拦截提交、不替代 runner 的 values 预检、不做完整语义校验（范围 / 枚举 / 跨字段仍归 Runner） |
| 镜像选择器（D-90） | 角色镜像字段提供「从镜像仓选择」抽屉：仓库树 + 标签懒加载（按 image 分页）+ 截断提示；数据来自 `GET /api/v1/images` 与 `GET /api/v1/images/tags`（viewer+ 只读）。仓库名命中 `AG_HARBOR_EXCLUDE_REPOSITORIES`（默认 `*/cache`）的构建缓存仓库不展示、不占 limit，抽屉里提示「已隐藏 N 个构建缓存仓库」；一个仓库名同时是其他仓库前缀时，该节点仍可选择（#299）。`available:false`（未配置 / 鉴权失败 / 不可达等）时**退回手填**并给出原因，不阻断提交 | 不校验镜像存在性、不做 Harbor 写操作、凭据不经浏览器；不把镜像列表塞进 `enum_source`（它只服务 jsonl 参数） |
| 照上次配置 | `?from=<task_id>` 时用 `GET /tasks/{id}/manifest` 回填最近一次 Task 的 runner 组合与 `input` **原文**（§11.2 唯一允许的预填：填的是上一次的输入） | 不推导、不合并、不"智能补全" |
| Task `env` | 行编辑器（key / value / 删除 / + 一行），明文可回显可编辑；**Task 级填一次，注入全部 runner**（§12.4） | 不脱敏、不折叠（§12.4 裁决） |
| `secrets` | key 输入 + 下拉，选项来自 `GET /secrets`，只显示 **名称与说明**；无可选项时给"去登记"文案（仅 admin 可见） | 不回显值、不提供"新建 Secret"内联表单（登记是 admin 独立页） |
| 服务来源（① 卡，**部署 XOR 已有服务**，§10.1） | Segmented「平台部署 / 已有服务」显式互斥；平台部署 = deploy runner 下拉（runner 引用，Genet 部署描述原样作为其输入，平台不解析）+ 当前 runner 的版本 / input_format / clean 注入声明；已有服务 = `url` / `model_name` / `model_path` 三字段 | 两形态**互斥**（都填/都不填提交被拒），切换时**保留**各自草稿不清空；不提供第三种"既部署又手填"；**空白 YAML 显示中性"尚未填写"，不显示"语法有效 / 配置有效"**——语法有效与配置完整分开表达（#111） |
| `precheck` | `auto` / `off` 分段 + 显式对象（折叠区） | 不替用户判定"该不该开" |
| 提交检查区（④ sticky 页脚） | 三枚检查 chip：服务来源（已就绪 / 未完成 + 当前形态与 Runner）、Runner 输入（行数 + 问题数）、校验（通过 / 未通过 N 条 / 未校验）；「校验」secondary、「提交」primary，长页面 sticky 可达（#111） | 不重复堆叠已有错误摘要；chip 只做导航级提示 |
| dry-run | 提交按钮旁「校验全部配置」；`POST /tasks?dry_run=true` 与 `POST /tasks` 用**同一份 Manifest**，返回 `{valid, issues[]}`；前端即时语法/类型/required 校验只是编辑反馈 | 不把前端结果当作服务端校验；不在每次按键时请求 dry-run |

提交前流程：点「提交」→ 先 dry-run → 有 `VALIDATION_ERROR` 就地标红并滚到第一个错误（不弹 toast 堆叠）→ 无错再 `POST /tasks`（**不做幂等**：每次提交都创建新 Task，重复提交就是多个 Task，D-37）→ 成功跳 `/tasks/$id`，toast 显示 Task ID。
错误定位规则：`detail.path` 与表单控件一一对应（`service.url`、`env.ENDPOINT_API_KEY`、`runners[0].input`、`deploy`），jsonl 校验错误带 `line + field`，YAML 解析失败额外给 `line/col`，编辑器 `dispatch(setDiagnostics)`。

#### 4.2 详情页

- **Runner 导航**（`TaskWorkspace`）：左侧按「测试与检查 / 系统步骤」分组，节点带状态、角色、耗时和是否有结果；右侧始终是当前 Runner。运行中默认活动节点，失败默认失败节点，成功默认第一个 test 结果节点。严格串行的执行事实不变，但不再要求用户通过页面级双 Tab 找日志。
- **工作视图深链**：`?runner=N&view=result|logs|files|info`，缺省值省略，旧 `tab/node/attempt` 参数只迁移兼容。文件弹窗保留这两个参数，关闭后不丢失当前 Runner 与视图。
- **参数快照**：`input` 原文等宽只读 + 复制；并列展示 `runner` / `version` / `image_ref` / `image_digest` 冻结值。**不提供编辑**，改参数 = 新 Task。输入与 exports 在「执行信息」有固定入口，存储路径前缀不作为用户文件层级。
- **三种结果格式**：`result.html` → sandbox iframe；`result.csv` → 通用表格（前 100 行）；`result.json` → 通用指标表 + 指标/labels 搜索。多种格式同时存在时全部出现在同一个分段控件中，默认 HTML > CSV > JSON；只加载当前格式。平台不聚合、不计算、不判定达标。空态按 `SKIPPED` / `CANCELED` / 系统步骤分别给事实性说明。
- **当前 Runner 文件**：只调用 `/runners/{seq}/artifacts`，按 path 去重，移除 `runners/<runner>/` 展示前缀，支持文件名搜索、类型过滤与 50 条分页；没有“全部文件”入口。Task 整包由 bundle 下载承担。
- **JSON 文件树**：使用浅色 `surface` + 细边框和既有语义键值色，不使用日志终端黑底；JSON 解析失败回退同样用浅色文本面。日志/文本查看器继续保持终端风。
- **`waiting_reason`**：`QUEUED` 时卡片头显示中文枚举——`slot_waiting`（外接模式端点被其他 Task 独占）、`global_limit` 平台并发、`queue_full` 队列已满、`insufficient_resources` 资源不足、`gang_pending` gang 未满足；`PENDING` 显示"等待前序 runner"（串行管道，D-69）。带"看队列（P1）"链接，不提供插队（§6.9）；部署排队不在 waiting_reason 里，在 deploy 节点的 deploy-state 卡上呈现。

```tsx
// features/pipeline-timeline/PipelineTimeline.tsx —— 纯展示：节点是按钮，不是拖拽画布；严格串行单链
<ol className="flow" aria-label="runner 管道时间线">
  {deploy && <NodeBtn kind="deploy" tone={tone(deploy.status)} label="service-deploy"
                      meta={deployState?.phase === 'queued'
                        ? `排队中 · 已等待 ${fmt(deployState.waited_seconds)}`
                        : `${deployState?.pods?.length ?? 0} pod · ${deploy.duration}`} />}
  {runners.map((r) => (
    <NodeBtn key={r.seq} kind="runner" tone={nodeTone(r.status)} label={r.name}
             meta={r.waiting_reason ? WAIT_REASON_CN[r.waiting_reason] : r.duration}
             active={node === `runner:${r.seq}`} />
  ))}
  {clean && <NodeBtn kind="clean" tone={tone(clean.status)} label="service-clean"
                     meta={clean.duration} />}
</ol>
```

#### 4.3 日志查看

| 项 | 做法 |
|---|---|
| 定位 | 以 `task_id + attempt_no + runner_seq` 为唯一定位（Cache key `logs(taskId, n, seq, offset)`），切换节点/attempt 时 `AbortController.abort()` 上一路请求；不走"客户端拼文件 path"的形态 |
| 跟随 / 分页 | 首屏 `?tail=2000&follow=1`（`AG_LOG_TAIL_LINES`）；向上翻页与终态读取用 `?offset=&limit=`（单次 ≤ 64KiB，C-12）；**前端按 `X-Log-Offset` 续读到 EOF**：终态一次读全（≤2 MB，超过时面板明确提示并给完整文件入口，不静默停在第一块，见 #206）；运行中追历史积压在同一轮里连续读满块，不按 3s/块慢慢爬；`follow` 走 `text/plain` + `ReadableStream` 逐块追加，`task.finished` 或 Tab 隐藏时停跟 |
| 虚拟滚动 | 10k 行以上启用 `useVirtualizer`（固定行高 20px）；20k 行以上只保留"尾部跟随"，向上滚动触发向前分段加载。当前终态 ≤2 MB 一次读入（与产物文本预览同口径），虚拟滚动仍是待补项 |
| 高亮与宽行 | 行首模式匹配 restart/gap/ERROR 等；正文 `white-space: pre`，长行在终端内**横向滚动**，不强制 `break-all` 把宽日志折成难以扫读的多行；「展开」打开与产物文件同款的 `Dialog size="xl"` 大窗（高 `100vh-3rem`、宽至 1400px），日志在窗内独立滚动，**不再取消内嵌高度上限把整页撑长**（#203）；Esc / 遮罩 / × 关闭回到内嵌面板，跟随最新在窗内继续生效 |
| TQDM / 终端控制字符 | 展示前经 `lib/log-text.ts` 归一化：CRLF 仍视为换行；单独 `\r` 视为同一逻辑行的进度刷新，**只保留最后一次刷新**，面板标注折叠次数（否则会被误读成"比原文件少行"）；剥离 ANSI 颜色/光标序列与退格控制符。TQDM 行打 `data-log-progress=tqdm`。轮询增量按 offset 原文直接拼接，绝不在 `\r` 前臆造 `\n`。复制使用归一化文本，下载始终是原始文件 |
| 部署 Pod 日志 | deploy Runner 的日志视图分「Runner 日志 / 服务 Pod 日志」。Pod 页签来自 deploy runner 产物目录的 `pods.json`（name / role / node / restarts / 日志区间，§7.2），一个 Pod 一个页签，**不合并**；多容器再分容器页签；角标显示重启次数，restart/gap/collection stopped 显式标记 |
| 宣告 | 运行中页头 `.live-dot` + "追加中"；每份日志显示覆盖区间（`08:12:03 – 09:40:11`），与"测试期间仍在追加"文案（§8.1） |

#### 4.4 取消 / 重试

| 动作 | 前置 | 弹窗（shadcn `Dialog`，焦点陷阱 + Esc） |
|---|---|---|
| 重试（详情页头；**整 Task 新 attempt**，§7.8 / D-69） | Task 已终态 | **二次确认**：部署模式必须显示"**将重新部署**（新 attempt 全量重跑，不复用已部署服务）"，外接模式显示"将全量重跑"；底部"新 attempt `#n+1`，历史 attempt 保留只读"；`ATTEMPT_EXHAUSTED` 时按钮置灰并提示上限（默认 3） |
| 取消 Task | 非终态（含部署排队中） | 两栏：「将标记 SKIPPED（未开始）」与「将终止并标记 CANCELED（正在跑）」；部署模式额外说明"取消后会执行 service-clean（拆除已部署资源），clean 完成才落终态，可能不是即时生效" |
| 泄漏重放 `clean`（admin/operator，Task 终态后） | 存在部署且 clean 无成功记录 | 说明"将用落档导出重拉一次 service-clean Job（幂等）"；成功后刷新 clean 节点状态 |

确认后统一 `POST`（带 `X-CSRF-Token` 双提交，C-10），按钮进入 pending 态并禁用；成功不跳转，只让 SSE 把状态推回来（避免本地乐观更新与"先落库者为准"打架，§6.6 取消竞态）。

#### 4.5 全局导航与快捷键（2026-11-30）

| 能力 | 做法 | 边界 |
|---|---|---|
| 命令面板 `Ctrl / ⌘ + K` | 页头「搜索」按钮或快捷键打开顶部命令面板（Radix Dialog：焦点陷阱 + Esc + 关闭后焦点归还）。三组条目：**页面**（与左侧导航同源，管理台只对 admin 出现）、**Task**（输入里带 `t-YYYYMMDD-XXXX` 即给"打开 Task"；另列最近 6 个 Task，按名称 / ID / 提交人过滤）、**Runner**（输入非空时按名称 / 显示名 / 说明过滤目录，选中 = `/runners?open=`）。`combobox` + `listbox` 语义：↑↓ 移动、Enter 执行、Esc 关闭 | 已有别的模态（取消确认、抽屉）时不抢；匹配是大小写不敏感的 `includes`，不引 fuzzy 库、不做拼音；Runner 目录会话内缓存一次、最近 Task 缓存 30s，关闭即清空输入 |
| `/` | 概览页非输入态按下 → 聚焦页内查找框；查找框里 Esc 清空 | 焦点已在输入控件 / CodeMirror 里时不插手 |
| `Ctrl / ⌘ + B` | 折叠 / 展开侧栏（shadcn Sidebar 自带，cookie 持久） | — |
| 路由切换 | 主内容 150ms 淡入（`motion-safe:animate-fade-in`，按 pathname 作 key） | `prefers-reduced-motion` 下直接显示终态 |

### 5 样式与设计令牌

**结论：Tailwind CSS v4 + shadcn/ui 为实现基座，原型 CSS 不再作为实现依赖（K-2）。**

- **容器与状态表达纪律（2026-12-01 识图审计后新增）**：
  - **一卡一层**：卡片里不再嵌带边框/染底的块。结论、警告用 `Banner`（左侧 3px 语义色条，不染底不描边）；统计用一行等宽小字（不画竖线格子）；产物/事件分组用发丝分隔线。首屏带边框容器 ≤ 3 个（页面卡 + 日志终端 + 事件卡）。
  - **状态两形态**（`Badge`）：普通态（ok / info / primary / muted）= 色点 + 文字，**无底无框**；注意态（warn / err）= 柔和染底胶囊 + 图标。全屏同一状态的染底胶囊 ≤ 2 枚（页头 + 当前对象）；成功态逐行不重复标记。角色 / 输入格式 / 失败策略 / 版本这类**元信息不是状态**——纯文本或弱底 `Tag`，不用彩色徽标。
  - **每项事实只出现一次**：Attempt / 耗时 / 提交人 / 提交时间 / 状态在全页各出现一处（Attempt 在概览的切换器、耗时在页头副行或统计行、状态在页头徽标 + 当前对象行）。「Task 已结束，日志不再更新」每个日志面板至多一处。
  - **可点性词汇**：行可点 = 行尾常驻 `›` + hover 底色 + 手型（键盘走行内链接，`tr` 不加 tabIndex）；文字动作 = `secondary` 描边按钮（刷新 / 校验 / 复制 / 下载，图标按钮必须带文字）；`ghost` 只留给「返回」与次要行内操作；`↗` 只给真正跳离当前页的链接；展开/收起只用 chevron；蓝色只给可点元素与主操作，静态文本（版本号 / Endpoint / ID）不用链接色、不做胶囊。
  - **动作层级**：一屏至多一个实心主按钮；顶栏不放「新建 Task」（侧栏 + 命令面板已覆盖，避免在管理台等页面抢页内主操作）；失败日志类主动作 = 实心蓝，「修改并重新提交」= 次级；空值行不渲染；只有 1 页时不渲染翻页控件。
  - **弹层**：初始焦点落在面板（`initialFocus="panel"`，表单类传 `field`），不落在关闭按钮；遮罩 50–55% + 轻微 blur。
- **强调色纪律（#111~#117 UX 改造）**：**蓝色（`--color-primary`）是唯一的行动与交互强调色**——主按钮（shadcn `primary` variant = `bg-primary`，不再用墨黑）、Task ID / 链接与可点击资源、当前导航 / 选中页签 / 选中 Runner、输入框焦点环与关键节点选中态，全部同源；墨色（`--color-ink`）只保留给正文与框架（深色 toast 面）。语义色只表达状态：绿=成功/通过、红=失败/错误、琥珀=等待/警告、灰黑=普通信息与次要操作；不给卡片大面积染色、不用渐变、不用颜色代替文字状态。
- **字号层级（#117）**：`--text-sm` 14px（正文 / 表格内容）≥ `--text-xs` 13.5px（辅助说明 / 关键操作文字 / sm 按钮 / 徽标）≥ `--text-2xs` 12px（仅非关键元信息：时间戳、mono 引用、表头角标）；11px 档已取消。中文正文、表格内容与关键操作文字不低于 13.5px。
- **主题映射**：把原型 `tokens.css` 的色板 / 字号 / 圆角 / 间距搬进 shadcn 的 CSS 变量（`--background`、`--foreground`、`--primary`、`--muted-foreground`、`--border`、`--ring`…），放在 `globals.css`；业务组件只用语义变量，**禁止裸 hex**（保留原型的配色纪律）。
- **组件映射**：原型 card → `Card`；badge → `Badge`；表格 → `Table`（排序/多选可用 TanStack Table）；抽屉 → `Sheet`；弹窗 → `Dialog`；输入 → `Input` / `Textarea` / `Select`；页签 → `Tabs`；提示 → `Sonner`；事件时间线用 `Card` + `ul` 自研。
- **圣杯布局**：`AppShell` 用 Tailwind grid（`grid-cols-[240px_minmax(0,1fr)_288px]`），DOM 顺序 `main` 在前、两侧 `aside` 用 `col-start` 摆位；断点与原型一致（`>1024` 三列、`768–1024` 隐右栏、`<768` 堆叠）。
- **业务专有视图**（执行链路图、日志终端、指标表分组）用 Tailwind 原子类或局部 `*.module.css`；不再有全局 `hg-*` 覆盖层，也不引 CSS-in-JS。
- **shadcn 用法**：`pnpm dlx shadcn@latest add <component>`，生成物入库（可审计、可改）；`components/ui/` 只放基元，不放业务逻辑。升级走 diff review。
- **禁止**：用 shadcn 默认主题覆盖原型色板；引入第二套图标集（图标统一 `lucide-react`）。

**字体**：继续自托管 Albert Sans（拉丁）+ Noto Sans SC 子集（中文），`--font-sans` 指向它们——shadcn 默认字体栈对中文混排不友好。构建期重建流程（`web/scripts/subset-fonts.mjs`，产物入库）：

```bash
# 1. 采集真实 CJK：前端固定文案 + 后端错误/状态文案 + 已注册 Runner 的 yaml
node scripts/collect-glyphs.mjs \
  --from 'src/**/*.{ts,tsx}' --from 'design/prototype/index.html' \
  --from 'runners/*/runner.yaml' --from 'server/internal/copy/*.go' \
  --out .cache/glyphs.txt
pyftsubset NotoSansSC[wght].ttf --text-file=.cache/glyphs.txt \
  --flavor=woff2 --layout-features='*' \
  --output-file=src/styles/fonts/noto-sans-sc-var.woff2   # fonttools，CI 镜像内已装
# 3. 覆盖率校验：构建期对字符串字面量做比对，缺字只 WARN 不改行为
```

规则：`--font-sans` 以自托管的 Albert Sans / Noto Sans SC 打头，尾部留系统兜底——**不以 `-apple-system` 打头**（Windows 上不存在，Latin 会掉到 Segoe UI 与中文对不齐）；拉丁用 Albert Sans 可变字重（31KB，`preload`），中文子集目标 `≥99.5%` 覆盖固定文案，**数据驱动的中文（Runner 名、错误信息、用户填的 Task 名）允许回落**到系统栈——接受它而不打包 8MB 全量字体。CI 在文案 PR 上跑覆盖率检查；新增 Runner 或新错误码文案时必须重建（否则该页出现两种中文字形）。

### 6 性能与可访问性

| 项 | 默认值 / 做法 |
|---|---|
| 首屏 budget / 拆包 | entry JS ≤ 250KB gz（Tailwind + shadcn 基元）、CSS ≤ 60KB gz、字体 178KB（latin preload，中文 `swap`）、LCP < 2.5s；每个 route `lazyRouteComponent`，CodeMirror / `react-virtual` / `report.md` 渲染器各自独立 chunk，不进首屏 |
| 表格虚拟化阈值 | Task 列表 > 100 行、日志 > 10k 行；低于阈值渲染完整 DOM（否则滚动条跳动） |
| SSE 降级 | 见 §3 第 4 条；降级时页头显示"实时更新已降级为 5s 轮询"，不静默 |
| 键盘可达 | 全局 skip link（跳到主内容 / 跳到导航）；focus 环统一 `--ring`（3px，不用 `outline:none`）；可点击表格行用 `tabIndex=0` + `Enter/Space` 且整行有 `<a>` 语义兜底——**概览 Task 表的实现有意偏离**：行只做鼠标热区（点非交互区域进详情），键盘走名称链接，`tr` 不加 `tabIndex`（否则每行两个 Tab 站，密集表格里反而更慢）；Dialog/Sheet 用 shadcn 自带的焦点陷阱 + `Esc` + 关闭后焦点归位 |
| 快捷键 | 见 §4.5：`Ctrl / ⌘ + K` 命令面板、`/` 聚焦页内查找、`Ctrl / ⌘ + B` 折叠侧栏；快捷键一律在 `keydown` 上 `preventDefault`，并避开输入态（命令面板除外，它在任何焦点下都可用） |
| 状态表达 | 状态不只靠颜色：badge 一律"文字 + 色"，链路节点带 `aria-label`；弱化文字用 `--muted-foreground`（对应原型 `#667085`，4.9:1），中文正文不低于 13.5px；只中文不引 i18n 库，文案集中在 `lib/copy.ts`（同时作为子集采集源） |
| 动效 | 用 Tailwind `motion-safe:` 变体；全局 `@media (prefers-reduced-motion: reduce)` 关掉位移/缩放/animation |

### 7 构建与集成

```text
CI: pnpm --dir web build → web/dist
  → cp -r web/dist server/internal/webui/dist     （go:embed 不能跨模块目录，必须复制）
  → cd server && go build ./cmd/argusd        （//go:embed all:dist；Go 模块在 server/）
```

| 项 | 结论 |
|---|---|
| 模块布局 | **Go 模块在 `server/`**（`server/go.mod`），`web/`、`runners/`、`deploy/` 与它平级；`go:embed` 只能嵌包内相对路径，因此前端产物复制进 `server/internal/webui/dist`，`runners/` 由镜像 `COPY` 到 `/app/runners`（E-10） |
| embed | `server/internal/webui/embed.go`：`//go:embed all:dist` + `fs.Sub`；`dist/` 入 `.gitignore`，本地 `make web` 生成 |
| 缓存头 | `/assets/*`、`/fonts/*` → `public, max-age=31536000, immutable`（Vite 内容 hash）；`/index.html` 与所有 SPA fallback → `no-cache, must-revalidate`；`/api/*` → `no-store` |
| 同源 | 单二进制同时服务静态资源与 `/api/v1`；fallback 规则：`/api/`、`/metrics`、`/healthz`、`/readyz` 不 fallback，其余 404 返回 `index.html` |
| CSP | `default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'`（`style-src` 留 `unsafe-inline`：Radix 定位与 CodeMirror 依赖内联样式；不接受 `unsafe-eval`）；另加 `X-Content-Type-Options: nosniff`、`Referrer-Policy: same-origin`、HSTS（Ingress 层） |
| 开发代理 | `vite server.proxy['/api'] → http://localhost:8080`；**SSE 要单独处理**：代理段关闭压缩并在 `configure` 里 `proxyRes.headers['cache-control']='no-cache'`，否则 dev 下事件被 buffer |
| 版本 | `__APP_VERSION__` 由 `git describe --tags --dirty` 注入；`GET /api/v1/meta` 返回同值，页脚不一致时提示"前后端版本不一致" |

---

## D 部分 · 交付

### 8 镜像与 CI

```dockerfile
FROM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/pnpm-lock.yaml ./
RUN corepack enable && pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build                       # → /src/web/dist
FROM golang:1.24-alpine AS build
WORKDIR /src/server
RUN apk add --no-cache git ca-certificates
COPY server/go.mod server/go.sum ./
RUN go mod download
COPY server/ ./
COPY --from=web /src/web/dist ./internal/webui/dist
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" \
      -o /out/argusd ./cmd/argusd

FROM gcr.io/distroless/static-debian12:nonroot   # 无 shell、无包管理器
COPY --from=build /out/argusd /argusd
COPY runners/ /app/runners/                       # registry 扫描源（E-10），非 embed
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/argusd"]
```

| 项 | 结论 |
|---|---|
| 角色 | 同一镜像 `--role=all`（缺省）/ `api` / `controller` / `collector`；拆角色只是改 arg，小规模默认 `all` |
| 迁移 | **不进 entrypoint**（多副本会并发迁移），由 Helm pre-upgrade hook Job 执行，见 §11 |
| 版本号 | tag `vMAJOR.MINOR.PATCH`；镜像必打 `:git-<short-sha>`，仅在 git tag 构建时追加 `:vX.Y.Z`；**不打 `:latest`**（避免隐式漂移）；部署用 digest，记录到 `deploy/versions.lock`。内置 runner（service-deploy / service-clean / endpoint-probe）随平台镜像同版本发布 |
| 合规 | 镜像非 root、无 shell、无 build 工具；`docker scout`/`trivy` 扫 HIGH 以上阻断 |

CI 阶段（单流水线，按 `paths` 过滤触发）：

| 阶段 | 命令 | 门禁 |
|---|---|---|
| lint / openapi | `golangci-lint run`、`eslint --max-warnings=0`、`prettier --check`；`npx --yes @redocly/cli@latest lint server/api/openapi.yaml` + `tools/contract --mode spec` + `make sync-spec` 后 `git diff --exit-code` | 阻断（spec 是实现唯一源） |
| test / schema | `go test -race ./...`、`pnpm vitest run`；`runner.yaml` 校验（复用 registry 校验器）+ `result.json` 附录 A golden 校验 | 覆盖率 gate（views/05 §7.2）：`domain ≥85%`、`orchestrator ≥70%`、`executor/k8s ≥70%`、总体 ≥60% |
| build / image | `go build` + `pnpm build` + 体积 budget 检查；buildx 多架构（amd64/arm64）→ push → 打 digest | budget 超 10% 阻断；image 仅 `main` 与 tag 推送 |
| helm | `helm lint` + `helm template` + `ct lint` + `helm package` | 阻断 |

Runner 镜像流水线（独立 workflow）：`runners/*/` 变化触发矩阵，**上下文 = Runner 根目录**、`-f build/Dockerfile`（§5.5），tag 取该目录 `runner.yaml.version`（仅此一个 tag，不打 `:latest`、不打 `:sha-<12>`；CI 不设镜像字节级的钉死闸——同 `name@version` 的内容一致性由注册表指纹把关，execution §10，基础镜像漂移的重建不再卡死发版）；构建后冒烟：按 `runner.yaml.entry[0]` 检查 entry 文件存在且可执行（`docker run --rm --entrypoint test <image> -x <entry[0]>`，§5.6），**不在 CI 里跑真实测试**（那是 Runner 自己的 `tests/`）。合并到 `main` 才推送；PR 只构建不推送。平台 release 打 tag 时一条流水线一次构建平台与全部 Runner 镜像（Runner version 取各自
`runner.yaml.version`），发版镜像清单由本次 run 的实测 digest 生成；`runners/**` 合入 main
不再单独发镜像（`runner.yml` 只做 PR 构建验证与手工补发）。

> 控制面镜像的构建上下文是**仓库根**（要用 `server/`、`web/`、`runners/` 三个目录）；`.dockerignore` 排除 `design/`、`web/node_modules`、`.git`，避免几 MB 原型与依赖进构建层。

### 9 Helm chart

`deploy/charts/argus/`，values 骨架：

```yaml
image: { repository: registry.internal/argus/argusd, tag: "", digest: "", pullPolicy: IfNotPresent }
replicaCount: 1                    # P0 单副本；P1 起可 2（选主后 controller/collector 单活）
role: all                          # all | api | controller | collector
resources: { requests: {cpu: 500m, memory: 512Mi}, limits: {cpu: "2", memory: 2Gi} }
storage: { existingClaim: argus-storage, mountPath: /storage-root }
database: { host: "", port: 5432, name: argus, sslMode: require, existingSecret: argus-db }
oidc: { issuer: "", clientId: "", existingSecret: argus-oidc, roleClaim: groups, viewerGroups: [], operatorGroups: [], adminGroups: [] }
# v2（D-70）：无 genet 平台配置——Genet OpenAPI 地址与 Open API Key 由 Task 级 secrets 注入（Key 也可走平台默认绑定）
# service-deploy / service-clean runner（secret_env）；genet-local 地址在 dev values 里经 runner env 传入
bootstrap:                         # 结论：Profile / 集群由 DB 维护（§12.5 由 admin 管），values 只做首次 seed
  executionProfiles: []            # 例：[{name: k8s-npu, cluster: cluster-01, namespace: argus, mounts: [...]}]
  clusters: []                     # 集群名 → Secret 中的 kubeconfig key
sse: { heartbeatSeconds: 15, maxConnectionsPerTask: 5, replayWindowHours: 24 }   # maxConnectionsPerTask 为 P1 限流位，P0 不实现
retention: { days: 30, sweepCron: "0 3 * * *" }
networkPolicy: { enabled: true, egressAllow: ["10.0.0.0/8", "registry.internal/32", "{{ nfsServer }}/32"] }
```

| 对象 | 关键点 |
|---|---|
| Deployment | `strategy: RollingUpdate{maxUnavailable:0,maxSurge:1}`；`securityContext`: `runAsNonRoot`/`readOnlyRootFilesystem`/`allowPrivilegeEscalation:false`/`capabilities.drop:[ALL]`/`seccompProfile: RuntimeDefault`；`emptyDir` 只挂 `/tmp`；`startupProbe: /healthz`（30×2s，覆盖迁移等待）→ `readinessProbe: /readyz`（含 DB ping + 迁移版本匹配）→ `livenessProbe: /healthz`（**不含 DB**：DB 抖动不该重启进程） |
| Service | ClusterIP 8080；Ingress 注解：`proxy-buffering: "off"`、`proxy-read-timeout: "3600"`（SSE）、`proxy-body-size: 8m` |
| ConfigMap / Secret | ConfigMap 装非敏感配置（端口、并发上限、超时、保留期），`checksum/config` 注解触发滚动；Secret 用 `existingSecret` 引用（`argus-db` / `-oidc` / `-genet` / `-clusters`），chart **不生成任何明文** |
| ServiceAccount + RBAC | 见下表；`automountServiceAccountToken: true` 仅控制面需要 |
| PVC | `ReadWriteMany`（NFS CSI 或 `nfs:` volume），只挂控制面到 `/storage-root`；Runner Pod 由 Executor 以 **同 namespace 同 PVC 的 subPath** 挂 `/workspace/output` |
| NetworkPolicy | `default-deny` ingress+egress；放行 ingress：ingress-controller → 8080、Prometheus → 8080；放行 egress：kube-dns(53)、Postgres、Genet、镜像仓库、`egressAllow` 目标网段、NFS server（2049） |
| PSA / PDB | namespace 打 `pod-security.kubernetes.io/enforce: restricted`（控制面与 Runner Pod 都要在该档下可跑）；`PDB.minAvailable: 1` 保证滚动期间可用 |
| 选主 | controller 用 Lease `argus-controller`；collector 用 `argus-collector-leader` + **每 Job 一个** `arg-log-<hash>`（E-7.3），collector 因此可多副本分片 |

RBAC（最小集，`Role` 限定在 `execution.namespace`）：

| 资源 | 动词 | 用途 |
|---|---|---|
| `batch/jobs` | get, list, watch, create, delete | 创建/跟踪/取消 runner Job |
| `pods` / `pods/log` | get, list, watch, delete / get | 状态对账、按 deploy-state `label_selector` 发现部署 Pod、取消时兜底删 Pod；日志采集（`follow`） |
| `persistentvolumeclaims` | get | 渲染期校验 Profile 挂载的 PVC 存在（E-3.4） |
| `events` | list | 复核 Pod 的 `FailedMount` / `FailedScheduling` 事件（E-4.4） |
| `coordination.k8s.io/leases` | get, create, update | 选主 |
| `scheduling.volcano.sh/podgroups` | get, list, watch | 只读：gang 是否满足 |
| `scheduling.volcano.sh/queues` | get, list, watch | 只读：队列状态与 `deserved`/`allocated` |
| `scheduling.volcano.sh/jobs` | get, list, watch | 只读：Volcano Job 状态（E-11） |

**集群级资源**（`nodes`、`queues`、`podgroups`、`volcano jobs`）需要 `ClusterRole`（只读）；namespace 级资源用 `Role`。**不授予 `secrets`**：日志不脱敏（K-5），平台不需要读 Secret 明文，凭据只由 K8s 在 Pod 创建时注入。

### 10 配置与密钥

| 配置项（env / flag） | 默认值 | 说明 |
|---|---|---|
| `AG_LISTEN` / `--listen` / `--role` | `:8080` / `all` | 监听地址；角色 `all`/`api`/`controller`/`collector` |
| `AG_DB_DSN` | 必填 | Secret 注入；含 `sslmode=require` |
| `AG_DB_MAX_OPEN_CONNS` | `20` | 状态查询 P95 300ms 的关键参数 |
| `AG_STORAGE_ROOT` | `/storage-root` | NFS 挂载点，承载 `<task_id>/runners/<runner>/…` 产物树与报告 |
| `AG_OIDC_ISSUER` / `_CLIENT_ID` / `_CLIENT_SECRET` | 必填（oidc；oauth2 复用后两项） | 会话 cookie 流程；`_CLIENT_SECRET` 来自 Secret；`oauth2` 无 discovery，不使用 `_ISSUER` |
| `AG_OIDC_SCOPES` / `AG_OIDC_ROLE_CLAIM` | `openid profile email groups` / `groups` | 需要 `groups` 才能映射 `viewer/operator/admin` 三组；oauth2 下 scopes 为空时用 `base.profile` |
| `AG_OAUTH2_AUTHORIZE_URL` / `_TOKEN_URL` / `_USERINFO_URL` | 无（仅 oauth2 模式必填） | 无 OIDC discovery、不发 id_token 的企业 IdP（如 UniPortal）；缺失启动即失败 |
| `AG_OAUTH2_LOGOUT_URL` / `_SUBJECT_FIELD` / `_DISPLAY_FIELD` / `_GROUPS_FIELD` | 空 | 可选：登出端点（本期不参与流程）与 userinfo 字段映射；空 = 自动识别 / 用户标识即唯一组 |
| `AG_SESSION_COOKIE` / `_TTL` / `_KEY` | `ag_session` / `8h` / 必填 32B | `HttpOnly; Secure; SameSite=Lax; Path=/`；签名密钥轮换时新老共存 1 个 TTL |
| `AG_AUTH_MODE` | `oidc`（chart 默认；代码默认 `dev`） | `dev` 仅在 dev 环境允许，**其他环境启动即拒绝**；`oidc` / `oauth2` 二选一 |
| ~~`AG_GENET_BASE_URL` / `_TOKEN_FILE`~~ | - | **v2 移出平台配置（D-70）**：Genet OpenAPI 地址与 Open API Key 经 Task 级 `secret_env` 注入 service-deploy / service-clean runner；genet-local 地址在 dev values 经 runner env 传入 |
| `AG_DEPLOY_TIMEOUT` | `72h` | 部署总窗口（= service-deploy runner 的执行时限，K-6）；排队计入窗口，取消不受限。argusd 侧按 duration 解析；注入 deploy Job 的同名 env 是**整数秒** |
| `AG_CLUSTERS_DIR` / `_DEFAULT_CLUSTER` / `_EXECUTOR_NAMESPACE` | `/etc/argus/clusters` / 空 / `argus` | 一集群一 `.kubeconfig`；未指定时用默认集群（生产建议显式）；Job 与 PVC 所在 namespace |
| `AG_RUNNER_TIMEOUT` / `_MAX` | `4h` / `24h` | 默认 runner 超时；Manifest `runners[].timeout_seconds` 可覆盖，超上限拒绝 |
| `AG_ATTEMPT_MAX` | `3` | 单 Task attempt 上限（重试超限 `ATTEMPT_EXHAUSTED`，§12.7） |
| `AG_CONCURRENCY_MAX` / `TASK_MAX_RUNNERS` | `20` / `200` | 全局并发 runner 上限 / 单 Task runner 数上限（§12.7）；超出 `TASK_TOO_LARGE` |
| `AG_ARTIFACT_MAX_BYTES` / `LOG_SEGMENT_MAX_BYTES` / `RETENTION_DAYS` | `10GiB` / `200MiB` / `30` | 单 attempt 产物上限（`ARTIFACT_QUOTA_EXCEEDED`）；部署 Pod 日志分段；产物保留期（v2 `cleanup.policy` 取消，保留期只由本配置决定，D-70） |
| `AG_RESULT_MAX_BYTES` | `104857600`（100 MiB） | `result.json` 技术上限（仅防 OOM；K-10 不设业务限制）。接受纯数字或 `KiB/MiB/GiB/KB/MB/GB` 后缀；chart 渲染期归一并校验（#296） |
| `AG_SSE_HEARTBEAT` | `15s` | 心跳间隔；客户端 3× 判假活 |

**OIDC 参数**：只用标准 discovery（`<issuer>/.well-known/openid-configuration`），JWKS 缓存 10min；服务调用走 `Authorization: Bearer <JWT>`，`aud` 必须等于 `clientId`，`exp/nbf` 容许 60s 偏移；不实现密码模式、不实现 token 透传到 Runner。

**OAuth2 参数（`AG_AUTH_MODE=oauth2`）**：不拉 discovery、不验 id_token（因此**不接受非 PAT 的 Bearer JWT**；`ag_pat_…` 仍按 D-83 查库鉴权），三个端点手填；授权跳转只带 `response_type/client_id/redirect_uri/scope/state`（**不带** nonce/PKCE）；token 与 userinfo 均为 `POST application/json`，响应体上限 1MiB，只有 HTTP ≥500 算传输层失败。userinfo 支持 `data/user/profile/userInfo` 信封，并按可配字段（`AG_OAUTH2_SUBJECT_FIELD` / `_DISPLAY_FIELD` / `_GROUPS_FIELD`）归一化身份；角色仍走 `AG_ROLE_MAP`（未命中默认 `operator`，`*` 为通配）。登录成功只记 `subject/display/groups/role`，不记 token 与档案原文。

**角色默认值**：映射未命中时默认 `operator`（不再是 `viewer`）；`AG_ROLE_MAP` 形如 `ag-admins=admin,ag-ops=operator`，`*=admin` 仅用于临时/内网环境，正式环境应写明确名单并删除 `*`。

**多集群 kubeconfig**：Secret `argus-clusters` 的 key = `<cluster-name>.kubeconfig`，挂到 `CLUSTERS_DIR`。轮换流程：① 更新 Secret（`kubectl create secret ... --dry-run=client -o yaml | kubectl apply`）→ ② 控制面 fsnotify 感知后重建 `rest.Config` 与 client（**不重启**），并在 `clusters` 表写一条 `credential_rotated` 审计事件 → ③ 新 Task 用新凭据，已运行的 Job 不受影响。**不把 kubeconfig 写进数据库**（避免凭据入库），库里只存集群名、namespace、`kubeconfig_key` 与最近连通性检查结果。

### 11 数据生命周期

| 项 | 结论 |
|---|---|
| 迁移执行 / 规范 | Helm `pre-install,pre-upgrade` hook **Job**（镜像同 `argusd`，`command: ["/argusd","migrate","up"]`，`hook-delete-policy: before-hook-creation`），失败阻断升级；**不用 initContainer**（多副本会并发迁移）。规范：只前向，expand（加列/加表）与 contract（删列）分两个版本发布，保证"回滚镜像不需要回滚库" |
| 备份 | 平台不引入备份组件：PostgreSQL 走 DBA 既有备份/WAL；NFS 由存储侧快照。平台承诺的底线只有"库挂掉不影响已有产物可下载"（§12.5） |
| 服务清理 vs 文件保留 | **v2（D-70）：`cleanup.policy` 取消**——提交了 `deploy` 就必有 service-clean（finally 语义，成功/失败/取消/超时全路径执行）；产物保留由 `AG_RETENTION_DAYS` 决定，与 clean 结果无关（clean 失败只打 `cleanup_failed` 并进 §9.3 重放清单） |
| 保留清理 / 日志轮转 | controller 内 `retention-sweeper`（cron `0 3 * * *`）：只删**终态**且超期的 `<storage-root>/<task_id>/` 整目录（先写 `retention_purged` 事件，单次上限 200 个 Task，避免打满 NFS IO）；`<pod>.N.log` 分段随目录一起删，不做单文件删除（会破坏段落语义）。**清理不豁免任何 Task**（含 clean 失败的）；需长期保留时由 admin 记录并人工处理（P1 可加 `retention_exempt` 标记） |

### 12 可观测性

| 指标 | 类型 | labels | 说明 |
|---|---|---|---|
| `runner_duration_seconds` | histogram | `runner`,`status` | §12.6 必列（v1 的 `task_duration_seconds` 更名，runner 才是执行单位）；桶 `[10,60,300,900,3600,14400]` |
| `queue_depth` | gauge | `reason` | §12.6 必列；`reason` 取 `waiting_reason` 枚举 |
| `runner_failures_total` / `precheck_failures_total` | counter | `code` | §12.6 必列；`code` 只用附录 D（v2）枚举；后者是连续失败告警的输入 |
| `executor_errors_total` / `cleanup_failures_total` | counter | `op`（create/get/delete/log）、`kind`（service/job/pod） | §12.6 必列；执行与 clean 两处失败面 |
| `deploy_state_blocked_total` | counter | `reason` | §12.6 必列（v2 新增）：deploy-state `blocked` 分类计数 |
| `http_request_duration_seconds` | histogram | `route`,`method`,`code` | 补充：P95 300ms 的度量口径（`route` 用模板而非原始路径） |
| `sse_connections` / `sse_events_sent_total` / `collector_log_bytes_total` / `collector_gaps_total` / `retention_purged_total` | gauge / counter | `cluster`、`result` | 补充：SSE 健康度与采集缺口（§8.6 允许 gap，但必须可数）、clean 失败的可观测面 |
| `deploy_wait_seconds` | histogram | `cluster` | 补充：部署排队（K-6，可能数天；数据源 deploy-state 的 `waited_seconds`），用于看板与"排队过久"告警 |

**结构化日志字段**：`ts`、`level`、`msg`、`request_id`、`user`、`role`、`task_id`、`attempt_no`、`runner_seq`、`job_id`、`cluster`、`namespace`、`duration_ms`、`err.code`、`err.retryable`（§12.6）。平台自身日志不打印 secret 值或 `Authorization` 头；**runner / 部署 Pod 日志不脱敏**（K-5，平台不读 Secret，无法扫描）。

**告警草案**（走已有通道，不新建 Alertmanager）：

| 告警 | 表达式（示意） | for | 处置 |
|---|---|---|---|
| 清理失败 | `increase(cleanup_failures_total[15m]) > 3` | 5m | 查 service-clean 日志与 Job 残留；不影响 Task 结论；可用 `argus clean --task` 重放（§9.3） |
| Executor 不可达 | `rate(executor_errors_total{op="create"}[10m]) > 0.2` | 10m | 查 `clusters` 连通性检查、kubeconfig 是否过期 |
| Pre-Check 连续失败 | `increase(precheck_failures_total[30m]) >= 3` | 15m | 先看 Genet/服务侧：属 `service_unavailable`，不是平台故障 |
| 队列积压 / 采集缺口 | `queue_depth{reason="slot_waiting"} > 20`；`increase(collector_gaps_total[1h]) > 0` | 30m / 1h | 前者看平台并发上限与挂死 Task，后者看 collector 重启与 NFS 写入延迟 |
| Deploy 排队过久 | `max(deploy_wait_seconds) > 21600` | 15m | 看 deploy-state 的 phase 与水位（Genet 侧）；不是平台故障，但要让提交者知道"还要等" |

**原则：不引入新组件。** `/metrics` 由已有监控抓取，日志走 stdout 由集群已有采集器收；本 chart 不含 Prometheus、Loki、OTel Collector。

### 13 测试策略

| 层 | 工具 | 测什么 | 不测什么 |
|---|---|---|---|
| Go 单测 | `go test -race` | 状态机转移合法性（无 `failed→queued` 回路）、jsonl 输入结构校验（行号+字段名）、exports/consumes 组合期校验、`subPath` 路径安全、exports 词法校验、退出码→错误码归类 | 真实 K8s |
| Go 集成 | testcontainers-go + PostgreSQL 16 | 迁移（v2 表结构）、事务内状态写入、外接模式端点槽位互斥、游标分页、`events.seq` 单调、保留清理 | 前端 |
| 控制器 | envtest（真实 apiserver+etcd） | Job Spec 2.0 渲染字段（`args` 恒空、input/output 挂载、`argus.io/*` label）、对账（`unknown` 不得判失败，附录 B）、取消删 Job、Lease 选主 | 调度行为 |
| e2e | kind + in-cluster NFS server Pod（提供 RWX） | 提交 Task → service-deploy（genet-local：`queued→ready`、`DEPLOY_BLOCKED`、`DEPLOY_FAILED`）→ pre_check → tests → service-clean → 报告 全链路（串行管道）；`abort_task` 的 SKIPPED/CANCELED 区分；排队中取消（clean 兜底）；整 Task 重试新 attempt；`argus clean --task` 泄漏重放 | 性能 |
| 外部替身 | genet-local（假 Genet：install/get/uninstall/queue，httptest 注入 401/5xx/超窗）、fake OpenAI（`/v1/models`、`/v1/chat/completions`，可注入 429/5xx/慢响应） | pre_check 的"未就绪 vs 不可重试"判定 | 真实模型 |
| Runner 独立运行 | CI：在无平台的 runner 上 `docker run <image> <entry> --params-file … --url=…`（§5.10） | 产物自足（三选一产物至少其一，D-74）、`AG_OUTPUT_DIR` 可覆盖、元信息缺省为 `local` | 平台链路 |
| 契约 / OpenAPI | golden 文件（`result.json` 附录 A v2、`report.json`、Job Spec 附录 B v2、错误对象附录 D v2）+ `tools/contract` + Redocly + OpenAPI 静态副本同步检查 | spec ↔ 实现 ↔ 前端请求一致 | 语义正确性 |
| 前端 / e2e | Vitest + MSW；Playwright | Query key 失效粒度、SSE reducer（去重/乱序/回放）、错误码→呈现映射、指标分组；提交（部署 XOR 外接两形态）→ 详情（管道时间线）→ 日志跟随 → 取消/重试弹窗（"将重新部署"确认）、键盘 Tab 顺序、`prefers-reduced-motion` | 真后端、视觉回归（P1） |
| 压测 | k6 | `GET /tasks`、`GET /tasks/{id}` P95 < 300ms（§12.7），1k 并发的 SSE 长连接 | — |
| 故障注入 | chaos 脚本 | ①删 Job ②`kill -9` 控制面后重启对账 ③NFS 抖动（暂停 nfs-server 30s）④删部署 Pod | — |

故障注入的**验收口径**：删 Job → runner 最终进 `failed(EXECUTOR_UNAVAILABLE)` 或经复核 `failed(INTERNAL_ERROR)`（`detail.review=exhausted`），绝不"凭空 SUCCEEDED"；杀控制面 → 重启后 `running` 必须经 Executor 对账恢复，不得直接判失败（§12.5）；clean Job 未被调度时进入 §9.3 重放清单；NFS 抖动 → 日志出现 `--- [log gap:` 标记、`collector_gaps_total` 增长、Task 结果不受影响。

### 14 环境与灰度

| 环境 | 依赖 | 准入条件 | 回滚 |
|---|---|---|---|
| dev | kind 或单节点 k3s、genet-local（假 Genet）、容器 Postgres、`AG_AUTH_MODE=dev` | `make dev` 一条命令起全栈；P0 主流程能在 10 分钟内跑通 | — |
| test | 真 Genet sandbox、1 个 K8s 集群、小规格 NPU | §14.1 的 17 项 P0 验收全绿；e2e 与契约 golden 通过 | `helm rollback` |
| staging | 生产同构 NPU 集群、真实 Runner 镜像、真实 OIDC、只读账号 + 1 个可写 namespace | 单副本灰度 1 周，`cleanup_failures_total`/`precheck_failures_total` 无非预期增长；压测 P95 达标 | `helm rollback` + 镜像 digest 回退 |
| prod | 多副本、RWX NFS、OIDC 真实身份、多集群 kubeconfig | staging 连续 5 个工作日无 P1 缺陷；迁移 expand 已合入；备份演练通过 | 先回镜像（迁移向后兼容两版本），再按需 contract |

发布方式：`RollingUpdate{maxUnavailable:0, maxSurge:1}` + pre-upgrade 迁移 hook；灰度靠 `replicaCount` 与 Ingress 权重（可选），**不做按用户的 A/B**（内部工具用不上）。**红线**：`AG_AUTH_MODE=dev` 在 `staging`/`prod` values 中出现即启动失败；`image.tag` 与 `image.digest` 必须二选一，release 环境强制 digest。

### 15 P1 扩展点

| P1 能力 | P0 就该留的东西 | 前端位置 | P0 不做什么 |
|---|---|---|---|
| MCP Server / CLI（`argus`） | 只要 OpenAPI 完备 + Bearer JWT 可用即可，无需新接口；`GET /api/v1/meta` 提供 `version`/`api_version` 供客户端协商 | — | 不加"仅 Agent 可用"的端点（MCP/CLI 实现见 agent-integration 分册） |
| Task 对比 | `tasks.retry_of` 列 P0 建表时就加（nullable） | `/compare?tasks=a,b`：左选两个 Task，按"指标名 + labels + workload"对齐展示，**不判断可比性** | 不建指标索引表、不做图表 |
| 指标索引（跨 Task 查询） | P0 只存 `result.json`；P1 可写 **MongoDB**（`metrics` 集合：task/attempt/runner_seq/name/statistic/unit/value/labels），也可先用 PG `metrics_index` 表过渡 | 列表页加"指标筛选"列 | 不在 P0 建指标表（避免两处真相） |
| Matrix 展开 | 不预留服务端字段：展开由客户端生成 `runners[]` 后走同一 `POST /tasks`（API 不变，`dry-run` 已能校验） | 提交页 runner 列表的「展开矩阵」按钮（P1） | 不做服务端 `expand` 参数 |
| SSE 回放窗口 | `events.seq`（Task 内单调，bigserial per task）与 `events.at` 索引 P0 必需，`Last-Event-ID` 靠它 | — | 不做跨 Task 的事件订阅 |
| 跨 Task 续跑（仅外接模式） | `tasks.retry_of` 列 + 复用校验五元组（§7.7）在 P0 的表结构里已具备 | 详情页「续跑失败的 Task」按钮（P1） | P0 的 retry = 新 attempt 全量重跑（§7.8），无部分复用 |
| 看板 | `GET /queue-status` 与 `queue_depth{reason}` 指标 P0 就产出（详情页 `waiting_reason` 要用；P1 的 `/board` 复用同一数据源） | `/dashboard` 路由保留、导航按 flag 隐藏 | P0 不实现看板 UI |

**落地顺序**：先定 `server/api/openapi.yaml`（v2 契约：`/tasks`、`/runners` 路径 + `events` 信封 + `waiting_reason` 枚举）→ 前后端按同一契约实现最小 DTO 与请求客户端 → 前端用 MSW 做静态页和请求契约测试 → 后端按 `control-plane.md` / `execution.md` 实现 handler 与编排 → 最后接 Helm 与 CI。当前仓库不使用 oapi-codegen/openapi-typescript 生成门禁；`make sync-spec` / `pnpm --dir web sync-spec` 只同步静态 OpenAPI 副本，`tools/contract`、Redocly、Go/TypeScript 测试共同防止漂移。
