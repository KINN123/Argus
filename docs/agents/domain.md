# Domain Docs

How the engineering skills should consume this repo's domain documentation when exploring the codebase.

## 布局结论：single-context

**Argus 是 single-context 仓库**：全仓库共用根目录一份 [`GLOSSARY.md`](../../GLOSSARY.md)，架构决定放 `docs/adr/`，当前设计裁决以 [`design/ARCHITECTURE.md`](../../design/ARCHITECTURE.md) 为准。

- 不使用 `GLOSSARY-MAP.md` 或按上下文拆分的术语表。
- 新文档、新代码使用 v2 术语；阅读历史决策时，按 `GLOSSARY.md` 的 v1 → v2 映射消歧。

## Argus 阅读路径

先读 `GLOSSARY.md`，再按 [`design/views/README.md`](../../design/views/README.md) 的角色阅读路径选择视图。动手前至少核对与改动相关的下列权威来源：

| 文件 | 回答什么 |
| --- | --- |
| [`GLOSSARY.md`](../../GLOSSARY.md) | 核心术语、v1 → v2 映射、命名消歧 |
| [`design/ARCHITECTURE.md`](../../design/ARCHITECTURE.md) | 设计裁决、系统约束与变更记录 |
| [`design/views/README.md`](../../design/views/README.md) | 4+1 视图索引、各角色阅读路径、全局枚举速查 |
| [`design/views/02-logical-view.md`](../../design/views/02-logical-view.md) | Task / runner 状态机、attempt 模型、接口与不变量 |
| [`design/views/03-data-view.md`](../../design/views/03-data-view.md) | 表结构、约束、索引与 JSON 形状 |
| [`design/views/07-api.md`](../../design/views/07-api.md) | REST 端点、错误模型、SSE 与鉴权 |
| [`server/api/openapi.yaml`](../../server/api/openapi.yaml) | 唯一机读 API 契约 |
| [`design/impl/`](../../design/impl/) | 控制面、执行层、Web 与交付的实现方案 |

状态机、数据表、API 三处必须同步改：按改动涉及范围更新 `design/views/02`、`03`、`07` 与 `server/api/openapi.yaml`，保持设计、机读契约和实现一致。

## 当前代码与规格的位置

```text
/
├── GLOSSARY.md          ← 全仓库唯一术语表
├── design/              ← 设计裁决、4+1 视图与实现方案
├── docs/agents/         ← Agent 工作约定
├── runners/             ← Runner 定义与实现
├── server/              ← 控制面与机读 API 契约
└── web/                 ← Web 前端
```

## Use the glossary's vocabulary

When your output names a domain concept (in an issue title, a refactor proposal, a hypothesis, a test name), use the term defined in `GLOSSARY.md`. Don't drift to synonyms the glossary explicitly avoids.

发现术语与 `design/ARCHITECTURE.md` 冲突时，以 ARCHITECTURE 为准，并按 `GLOSSARY.md` 的使用规约回写，不做静默修改。

## Flag ADR conflicts

If your output contradicts `design/ARCHITECTURE.md` or an ADR in `docs/adr/`, surface it explicitly rather than silently overriding it. 需要变更裁决时，按 ARCHITECTURE §15 记录，并同步受影响的视图、契约与实现。
