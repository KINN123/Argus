# Argus v0.12.0

这一版是**失败归因收口 + 控制台可用性**的合并版：部署窗口按 role 贯通（72h 不再被 24h 截断）、
失败码落库归因补齐（Pod 异常优先、deploy-state 归档带 reason/retryable）、控制台一批可达性与
失败兜底修复，并重估了 Runner 资源。

## 镜像

完整镜像清单（平台 + 全部 Runner，含实测 index digest）由 release.yml 自动生成，见 GitHub Release
v0.12.0 的「镜像清单」段——清单是机器事实，runbook 不手工维护 digest 表。

本版 **Runner 版本变化（7 个，镜像随本版 tag 重建）**：

| Runner | 版本 |
| --- | --- |
| aisbench-prefix | 0.2.8 → **0.3.0** |
| aisbench-sla | 0.8.2 → **0.8.3** |
| genet-deploy | 1.0.6 → **1.0.8** |
| genet-clean | 1.0.4 → **1.0.6** |
| endpoint-probe | 1.0.5 → **1.0.7** |
| exist-deploy | 1.0.4 → **1.0.6** |
| mock-deploy | 1.2.6 → **1.2.8** |

## 1. 部署总窗口按 role 生效（server，#264 / K-6）

deploy 行的执行时限受列 CHECK 限制只能 ≤24h，而部署窗口默认 72h——之前 GC 的「运行中 > 25h」
规则会在窗口到点前把健康排队的部署 Job 删掉并记成 `RUNNER_TIMEOUT`（Task `failed`）。

- GC 规则 4 按 role 取年龄上限：`role=deploy` 用部署总窗口（`AG_DEPLOY_TIMEOUT`）+ 1h 余量，
  且修复状态时按快照归类 `DEPLOY_BLOCKED(detail.reason=timeout)` → `service_unavailable`。
- executor 侧兜底补齐：K8s 强制 `activeDeadlineSeconds` 时容器被 SIGKILL（`phase=failed` /
  `K8sReason=DeadlineExceeded`），现在同样按快照收口成部署超窗。
- `AG_DEPLOY_TIMEOUT` 注入 deploy Job 的顺序提前到 runner.yaml `env.default` 之前
  （`put` 先到者胜），operator 改配置不再被 runner 的 default 静默盖掉。

## 2. 失败码落库归因补齐（server，#260 / #262）

- Pod 侧异常终止（`K8sReason`）优先于退出码判定；runner 自报的失败码在附录 D 内时**原样采纳**
  （不再被相位兜底改写成 `DEPLOY_BLOCKED` 或丢成 `RUNNER_NONZERO_EXIT`）。
- deploy-state 归档：副本无条件落盘；DB 摘要走 `Parse + Project`，`failure` 带 `detail.reason`
  与附录 D 的 `retryable`；坏快照不再冻结 DB 摘要（走宽松解析，只合并合法标量）。
- 快照没有 failure 时显式清掉 `tasks.deploy.failure`（jsonb `||` 之前清不掉旧值）。

## 3. 控制台（web）

- **提交页**：外壳不再被 `scrollIntoView` 顶走（页头消失 / 提交区被裁 / 底部空白，#261/#263）；
  窄屏提交区收成紧凑动作条；参数说明改「悬停即开」（触屏与键盘仍可点开）。
- **失败兜底**：新增错误边界（单页出错不连坐外壳）；刷新失败保留旧数据、换查询失败不保留；
  请求加期限（不再永远停在骨架屏）；空响应体不再静默变成 `undefined`。
- **可达性**：抽屉换 Radix（焦点陷阱 / 恢复 / 背景 aria-hidden）；跳链真的落焦点；
  弹窗初始焦点可见；字段错误与控件关联；每页恰好一个 `h1`。
- **交付**：首页不再加载 CodeMirror；`/api` 页契约按需加载；`web/tests` 纳入类型检查；
  PR 门禁补上外壳结构不变量。

## 4. Runner 资源重估（#283）

- aisbench 双 runner 内存 2Gi → **8Gi**（真机 OOM 实证），`/dev/shm` 8Gi → 2Gi。
- genet-deploy 256Mi → 512Mi。
- 5 个 runner 的 `run.sh` `VERSION` 串与 `runner.yaml` 对齐（`endpoint-probe` 会把它写进
  `result.json`，不对齐会报旧版本号）。

## 升级注意

1. **chart 版本 0.11.4 → 0.12.0**。server 与 mockLlm 的 `tag` 跟随 0.12.0（`digest` 保持空，按 tag 部署）。
2. **节点必须能调度 8Gi Guaranteed Pod**（requests == limits）：aisbench-prefix / aisbench-sla 的
   内存上限从 2Gi 提到 8Gi，资源不足的节点会 Pending。
3. **部署窗口行为变化**：deploy 行不再在 24h/25h 被截断，默认窗口 72h（`AG_DEPLOY_TIMEOUT`）。
   注意探针类 deploy（exist-deploy / mock-deploy）也吃这个窗口——挂住的探针会占并发槽更久。
4. **失败码归因变化**：Pod 异常优先、runner 自报码原样采纳、部署超窗归 `DEPLOY_BLOCKED`
   （可重试 → `service_unavailable`）。**历史数据不回填**：只改写入路径，已落库的旧行保持原值。
5. **shm 不足的失败现象是 SIGBUS 不是 OOMKilled**（`/dev/shm` 是 memory-backed 卷），
   排查 DataLoader / 多进程 IPC 崩溃时先看这个。
