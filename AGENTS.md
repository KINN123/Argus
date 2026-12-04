# AGENTS.md

Argus：面向 LLM 服务的云原生测试编排平台。控制面、Web、CLI/MCP 与 Runner 均已落地；**设计先行**指修改行为时先核对规格，不表示仓库仍处于原型阶段。

## 权威来源与阅读顺序

- 术语先读根目录 [`GLOSSARY.md`](GLOSSARY.md)。
- 设计裁决看 [`design/ARCHITECTURE.md`](design/ARCHITECTURE.md)；实现前按 [`design/views/README.md`](design/views/README.md) 的路径阅读：状态机看 `02`，表结构看 `03`，API 看 `07`，实现方案看 `design/impl/`。
- 唯一机读 API 契约是 [`server/api/openapi.yaml`](server/api/openapi.yaml)。本仓没有独立 `schemas/` 目录，不要再引用或新建一套平行契约。
- `web/public/openapi.yaml` 是静态分发副本，用 `make sync-spec` 同步；`web/public/llms.txt` 是 Agent 文档入口。
- 状态机、数据表、API 三处必须同步修改；代码、规格与机读契约不一致时，不要只在某一处静默改语义。

## 开发流程

- 分支与合入按 [`CONTRIBUTING.md`](CONTRIBUTING.md)：不直接提交或推送 `main`，走分支 + PR。
- 改动后运行与变更面相匹配的检查；OpenAPI 至少跑契约工具与 lint，前端至少跑构建，脚本至少做语法检查。
- 通用 README、runbook 与技能写可复现步骤，不记录个人绝对路径、临时 Task ID、密钥 preview、固定事故现场或某台机器的私有工具配置。历史证据只留在明确标注的 release/research/验收快照中。

## Issue tracker

Issues 位于 **GitHub `ucm-system/Argus`**，通用读写路径使用 `gh` CLI，详见 [`docs/agents/issue-tracker.md`](docs/agents/issue-tracker.md)。

- Triage 标签约定见 [`docs/agents/triage-labels.md`](docs/agents/triage-labels.md)。已实现的问题按 `completed` 关闭；`wontfix/not planned` 只用于决定不做或维持既定行为。
- 关闭前核对 Issue 的验收条件、后续评论和当前实现。代码合入但真机/E2E 证据仍缺失时，不要把“部分完成”当成可关闭。
- 评论、关闭、建票和改依赖都是外部写操作；按用户授权范围执行，不批量清扫开放 Issue。

## Domain docs

本仓是 single-context：共用根目录 `GLOSSARY.md`，架构裁决在 `design/ARCHITECTURE.md`，补充 ADR 放 `docs/adr/`（有相关内容时）。详见 [`docs/agents/domain.md`](docs/agents/domain.md)。

## Repo skills

动手型技能在 [`skills/`](skills/README.md)：提交 Task、开发 Runner、本地 kind 环境与发版。执行对应操作前先读相应 `SKILL.md`。

技能是“权威文档 + 可执行捷径 + 通用排障”，不是个人 shell 历史。与权威源冲突时以 `design/`、`server/api/openapi.yaml` 和当前脚本为准，并在同一 PR 修正技能。
