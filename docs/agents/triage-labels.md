# Triage Labels

Argus 在 `ucm-system/Argus` 使用五个 canonical triage 角色，角色名与实际 GitHub label 相同：

| Label | Meaning |
| --- | --- |
| `needs-triage` | 新票默认入口，待维护者评估 |
| `needs-info` | 等报告人补充信息；补齐后回到 `needs-triage` |
| `ready-for-agent` | 规格已完整，可交给 AFK agent 直接实现 |
| `ready-for-human` | 需要人工实现或人工判断 |
| `wontfix` | 明确决定不做，不会继续处理 |

When a skill mentions a role (e.g. "apply the AFK-ready triage label"), use the corresponding label string from this table.

## 关闭结论：completed 不等于 wontfix

`completed` 是 GitHub 的 issue 关闭原因，不是本仓库的 triage 标签；`wontfix` 才表示“不做”。

| 情形 | 处理 |
| --- | --- |
| 已完成、已修复，或核实需求本来就已经实现 | 说明依据，以 `completed` 关闭；**不要添加 `wontfix`** |
| 明确拒绝、超出范围或决定不处理 | 说明原因，添加 `wontfix` 后关闭 |

例如，已实现的工单使用 `gh issue close <number> --reason completed`，不能因为工单不再需要开发就标成 `wontfix`。

## Wayfinder 标签

| 标签 | 用途 |
| --- | --- |
| `wayfinder:map` | 探索地图本体（一张图一个 issue） |
| `wayfinder:research` | 地图工单：查证一个问题 |
| `wayfinder:prototype` | 地图工单：做一次性原型验证 |
| `wayfinder:grilling` | 地图工单：拷问人做决策 |
| `wayfinder:task` | 地图工单：具体实施任务 |

规则：`wayfinder:*` 票只带 `wayfinder:*` 标签，**不带 triage 标签**——它们是决策而不是实施工作；除上面这些之外，不再强制任何标签。
