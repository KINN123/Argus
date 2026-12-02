# Argus v0.5.0

这一版的主题是**执行期掌控与发版流水线的修正**：手动跳过单个 runner（D-84，运行中的也能跳）、
runner Pod 快照端点（未就绪时日志区说清「在等什么」）、已运行 Task 的输入参数可查看；同期
**runner 镜像发布流水线纠正**——runner 镜像从平台 release 拆出独立发布（tag = `runner.yaml.version`，
#158），并把全部 `runner.yaml` 的 `image:` 对齐到 GHCR 对应版本 tag；另有一批 Web 收口
（文件弹窗状态保留、提交页文字精简、登出改刷新登录状态）与两个 runner 侧阻塞级修复
（mock-deploy 缺 entry 文件导致服务镜像起不来、aisbench-prefix 单点除零）。

## 镜像（linux/amd64 + linux/arm64，全部原生构建、无 QEMU）

平台镜像（release.yml 只发这两个——runner 镜像自 #158 起拆到独立的 runner workflow）：

| 镜像 | index digest |
|---|---|
| `ghcr.io/ucm-system/argus-server:0.5.0` | `sha256:36c7adfa85cba256b33863d8cb5eb874ca38bff3130f1d17d8332ac0fc2272bf` |
| `ghcr.io/ucm-system/argus-web:0.5.0` | `sha256:f4e884564e09eac5097933bce3d54d8ed4e4bbedd132e55ad94d45a26054926a` |

### Runner 镜像（与平台版本**两套号**，#158）

Runner 镜像不再跟平台版本号走——tag = 各目录 `runner.yaml.version`，由 runner workflow
（`runners/**` 变化触发）独立发布。本版随 #170/#183/#184 的 runner.yaml 变更已全部发出：

| Runner | `runner.yaml.version` | 镜像 tag（GHCR） |
|---|---|---|
| `agentx` | 1.0.18 | `argus-runner-agentx:1.0.18` |
| `aisbench-prefix` | 0.2.2 | `argus-runner-aisbench-prefix:0.2.2` |
| `aisbench-sla` | 0.6.1 | `argus-runner-aisbench-sla:0.6.1` |
| `endpoint-probe` | 1.0.4 | `argus-runner-endpoint-probe:1.0.4` |
| `exist-deploy` | 1.0.1 | `argus-runner-exist-deploy:1.0.1` |
| `genet-clean` | 1.0.2 | `argus-runner-genet-clean:1.0.2` |
| `genet-deploy` | 1.0.2 | `argus-runner-genet-deploy:1.0.2` |
| `mock-deploy` | 1.2.2 | 与 exist-deploy 共用镜像（D-80），不单独发布 |

> **digest 已回填**：`imagetools inspect` 复核过，双架构齐（发版第 3/4 步完成）。

## 1. 手动跳过单个 runner（D-84）

`POST /tasks/{id}/runners/{seq}/skip`（operator+）：`pending|queued|preparing|running` →
`skipped(manual_skip)`，Task 继续推进。跳过的 runner 不计入 Task 成败；**不触发 abort_task
传播**——即使跳过的是 pre_check，后面的 runner 照常执行（用户显式决定高于 `on_failure`
策略）；`role: clean` 不可跳（收口动作）。`running` / `preparing` 的先 foreground 删 Job
再落终态（与 watchdog 超时同款）。UI：runner 详情卡「跳过」按钮 + 二次确认。

## 2. runner Pod 快照（#178）

`GET /tasks/{id}/runners/{seq}/pod`：Pod 未就绪时日志区不再显示红色错误——改为黄色等待态，
并给出 Pod 名 / 命名空间 / 节点 / 已等待时长 / 容器等待原因（如 `ImagePullBackOff`）/ 最近
事件（Warning 优先）。**降级是数据不是错误**：K8s 未接线 / 不可达 / 无权限一律 200 +
`available=false`。轮询在 `preparing` 也开——Pod 起来后日志自动跟上。

## 3. RUNNER_TIMEOUT 说清「到点的是哪个时限」（#160）

`Failure.detail` 新增 `timeout_seconds`（到点的时限——来自提交体 `runners[].timeout_seconds`
或平台默认 `AG_RUNNER_TIMEOUT`）、`platform_max_seconds`（平台上界）、`source`；message 写明
「超过时限 10m 被平台终止」。提交页高级配置新增「runner 超时」输入（此前只能手写 manifest）。

## 4. 已运行 Task 的输入参数可查看（#167）

`RunnerExecution` 新增读时派生 `input_file`（`<input_ref>/params.<ext>`）；详情页「输入原文」
链接到文件 + 内联只读快照（折叠懒拉取、可复制）；文件查看弹窗对目录引用（`input_ref` 是
目录）兜底解析到目录下的文件。

## 5. 文件弹窗状态保留（#176）

`/tasks/:id` 与 `/tasks/:id/file` 合并成一条路由 + 页面 key 不随 `/file` 后缀变：打开/关闭
文件弹窗，产物分组的展开态、滚动位置、选中节点全部保留（此前全部丢失）。

## 6. 提交页收口（#173/#174）

删「（可选）」标签（必填已有 `*`）、实现细节 hint（探什么/缓存几分钟/无 clean 阶段）、
runner 元信息行（版本/格式/失败策略/独占——收进读屏与「参数与详情」）；「已有服务」说明行
只留动作按钮；登出改为「刷新登录状态」。

## 7. Runner 侧修复

- **mock-deploy@1.2.1**：补回目录内 `run.sh`——1.2.0 删掉它后注册表校验拒绝启动，
  **main 的服务镜像在 Linux 上起不来**（阻塞级，#169）；`TestRepoRunnersDirLoads` 用真实
  `runners/` 目录跑启动扫描，以后 PR 阶段拦住；三个 `run.sh` 补可执行位
- **aisbench-prefix@0.2.1**：每组只给 1 个并发点时趋势图除零，连带 result.json 落盘失败、
  指标全部丢失——现在单点按散点呈现，且 result.html 出问题不再连带 result.json（#159）
- **agentx@1.0.18**：description 明示「被测服务必须暴露 profiling 指标，mock 上只会等到
  超时」；RUNNER_TIMEOUT 的 detail 也会把到点的时限说清，两者配合排障（#160）

## 8. 发版流水线纠正（#158，架构裁决见 ARCHITECTURE 2.0.9 前的 #158 描述）

- runner 镜像从平台 release 拆出独立发布（tag = `runner.yaml.version`）——v0.2.0 起
  `argus-runner-*:<平台版本>` 的撞名口径废止
- 平台 release 收窄到 server / web；**不打 `:latest`**（W-8）
- runner workflow 带版本钉死闸：GHCR 同版本 tag 已存在且 digest 不同 → 拒绝发布
- `runner.yaml` 的 `image:` 全部对齐 GHCR 对应版本 tag（#183）；v0.4.0 的平台版本号
  runner tag（`aisbench-sla:0.3.0` 等）废止，升级时按上面的对照表换引用

## 升级注意

- **digest 已回填**：values.yaml 钉 argus-server 的 index digest（发版第 4 步）。回填窗口
  （tag 推送 → 回填 PR 合入）内 digest 仍指向 v0.4.0 镜像——该窗口内勿用生产 values 部署。
- **runner 镜像引用必须换**：v0.4.0 的平台版本号 runner tag（`aisbench-sla:0.3.0` 等）已废止
  且内容与本版不符；按上面对照表换成 `runner.yaml.version` 对应的 tag。引用
  `registry.dev.huawei.com` 的 runner 镜像已全部改指 GHCR。
- **migration 0005**：`task_runners_skipped_reason_ck` 放宽（加 `manual_skip`）——expand 阶段
  只放宽约束，回滚镜像不需要回滚库（03 §7）。
- **API 变更**：`RunnerExecution.input_file`（新增，兼容）、`Failure.detail` 的
  `RUNNER_TIMEOUT` 专有键（新增，兼容）、`SkippedReason` 枚举加 `manual_skip`（放宽）、
  新端点 `GET .../runners/{seq}/pod` 与 `POST .../runners/{seq}/skip`（07-api.md §5.1/§5.2）。
- **登出没了**：「登出」改为「刷新登录状态」（dev 部署没有 `/auth/logout`；平台不自建会话
  体系，用户裁决 2026-12-01）。
