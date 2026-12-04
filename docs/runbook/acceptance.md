# Argus · 历史 P0 验收记录（2026-11-05 TestPlane v1 快照）

> **历史证据，不是当前能力状态。** 本页保留 TestPlane v1 当时的 Run/Task/Tester 术语、环境、计数与结论，
> 用于追溯，不应作为 Argus v2 的验收清单或操作入口。当前架构与术语见 `design/ARCHITECTURE.md`、`GLOSSARY.md`，
> 当前测试入口见 `design/views/05-development-view.md` 与各 workflow。
>
> 当时的明细矩阵保存在 [`scripts/e2e/acceptance-matrix.md`](../../scripts/e2e/acceptance-matrix.md)；其中旧证据同样需要按快照阅读。
> 本文只保留当时的验收口径和一行一项的历史快照，不再持续回填“当前状态”。

## 口径

- 验收项来自 `design/ARCHITECTURE.md` §14.1 的 **17 项 P0 验收**；
- 每项的证据形态见 `design/IMPLEMENTATION.md` §9；MVP 状态总览见 §15.1；
- 状态图例：**做过**（有可复跑证据）/ **🟡**（形态通、真依赖未接）/ **⬜**（未做；必须写明是否 MVP 明确排除）；
- 复跑方式见 [`scripts/e2e/README.md`](../../scripts/e2e/README.md)（脚本都支持 `-BaseUrl` 与 `-DryRun`）。

## 历史快照（2026-11-05，明细与证据在矩阵）

| # | 验收项 | 状态 |
|---|---|---|
| 1 | Run 提交与完整状态链 | 做过（`run-local` 31/31） |
| 2 | Task 独立提交 | ⬜ **MVP 明确排除**（`IMPLEMENTATION §15.2`，非缺陷） |
| 3 | Genet 适配三项 | 做过（正常 9/9、blocked 7/7、500 4/4；超窗由单测覆盖） |
| 4 | Pre-Check 注入与阻断 | 做过（failure-injection 5/5） |
| 5 | Registry 发现与校验 | 做过（发现）；非法 `tester.yaml` 仅单测覆盖 |
| 6 | Tester 契约（入口/argv/输出/result.json） | 做过 |
| 7 | Tester 独立运行 | 做过（probe-check 5/5） |
| 8 | K8s Executor（超时/取消） | 做过（cancel 10/10、timeout 17/17） |
| 9 | 状态机与重启恢复 | 做过（restart-drill 13/13） |
| 10 | Attempt 与重试 | ⬜ **MVP 明确排除**（`retry_on` 不在 MVP） |
| 11 | 失败策略（abort_run） | 做过（5/5 场景一致） |
| 12 | Run 编排全链路 | 做过（五类终态均实测） |
| 13 | 报告结构 | 做过 |
| 14 | 产物持久化 | ✅（artifact-persistence 28/28：Pod 删除后与控制面重启后 sha256 一致） |
| 15 | 失败隔离 | 做过（mixed-result 11/11） |
| 16 | Web UI | 做过（Playwright 3 passed） |
| 17 | API 契约与错误码 | 做过（契约 80/80：spec 17 + live 63；白名单 0） |

> 快照时间：2026-11-05；镜像 `sha256:093622d5…`；环境：kind `testplane`（v1.33.1）+ 真 Genet（`genet` ns）+ fake-genet（宿主 `:18091`）+ Volcano 演示夹具。
>
> **改本文前先问一句**：这条信息该不该进矩阵？该进就只改矩阵，本文保持"快照 + 指针"角色。
