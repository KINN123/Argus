# Argus v0.9.0

这一版的主题是 **Runner 输入的编辑体验**（#215、#216）：提交页「已有服务」的模型路径
改为联想输入框（输入即过滤、键盘可选、候选外可手填），Runner 输入支持
**结构化 / JSONL 原文双模式**无损切换，参数带问号说明、记录可展开成表格逐行编辑，
部署 YAML 也可在展开区直接编辑。同一版刷新了 **Agent 指南与契约文档**（#217，
含 oauth2 模式接受 `ag_pat_…` PAT、`canceled` 不可重试两条口径澄清），
并把 **mockLlm 资源配额调大**（#218，此前 50m/32Mi 的 requests 在真实负载下不够用）。

## 镜像（linux/amd64 + linux/arm64，原生构建、无 QEMU）

平台镜像：

| 镜像 | index digest |
|---|---|
| `ghcr.io/ucm-system/argus-server:0.9.0` | `sha256:143b0709469871a5ca18c651d4ea40eae10c7c4895c14cc084c5e654b226c6aa` |
| `ghcr.io/ucm-system/argus-web:0.9.0` | `sha256:f4fecbe667db1494f4e2fb56440a583c956c3ec7a2f1126190803e527895df8b` |
| `ghcr.io/ucm-system/argus-mock-llm:0.9.0` | `sha256:7e5c48eb6a17c0ddd7b336a0288e50a36ab6265758c4c46429637463ad187113`（上游 GPT-Zero `v4.0.1`，`mock-llm-upstream.ref` 钉版，本版无变化） |

### Runner 镜像（与平台版本**两套号**）

本版 `runners/**` 无变化，全部沿用各自 `runner.yaml.version`：

| Runner | `runner.yaml.version` | 镜像 ref（GHCR） |
|---|---|---|
| `agentx` | 1.0.19 | `ghcr.io/ucm-system/argus-runner-agentx:1.0.19` |
| `aisbench-prefix` | 0.2.5 | `ghcr.io/ucm-system/argus-runner-aisbench-prefix:0.2.5` |
| `aisbench-sla` | 0.8.0 | `ghcr.io/ucm-system/argus-runner-aisbench-sla:0.8.0` |
| `endpoint-probe` | 1.0.5 | `ghcr.io/ucm-system/argus-runner-endpoint-probe:1.0.5` |
| `exist-deploy` | 1.0.4 | `ghcr.io/ucm-system/argus-runner-exist-deploy:1.0.4` |
| `genet-clean` | 1.0.3 | `ghcr.io/ucm-system/argus-runner-genet-clean:1.0.3` |
| `genet-deploy` | 1.0.4 | `ghcr.io/ucm-system/argus-runner-genet-deploy:1.0.4` |
| `mock-deploy` | 1.2.6 | `ghcr.io/ucm-system/argus-runner-mock-deploy:1.2.6` |

## 1. 已有服务：模型路径联想输入（#215）

- `/models` 有模型时，原生 select 改为输入即过滤的 Combobox：聚焦列出候选，
  按关键字过滤（大小写不敏感、空格分隔多关键字），↑↓/Enter/Esc/Tab 键盘操作，
  点选回填，候选外路径可直接手填。
- 候选浮层挂在字段下方（Popover Portal），不被卡片 `overflow-hidden` 裁掉，
  空间不足时自动翻转，不遮挡输入框。
- `/models` 不可用时同一输入框退化为普通手填；目录异步到达不会替换控件、丢焦点。
- 兼容路径（无 exist-deploy 时的 service 三元组）同步改造；移除
  「自定义模型路径」复选框与「手动输入…」模式。

## 2. Runner 输入双模式与展开编辑（#216）

- Runner 输入支持**结构化 / JSONL 原文双模式**：schema 驱动多记录结构化编辑，
  与原文模式切换无损；JSONL 原文软换行。
- 参数带问号说明（hover 看字段含义）；记录可展开成表格逐行编辑；
  原始 JSONL 与部署 YAML 均可在展开区直接编辑。
- 布尔参数未填写时删除字段（此前会写成空字符串并触发类型错误）。
- JSON 文件树改浅色预览。

## 3. 文档与契约刷新（#217）

- Agent 指南、仓库技能、`design/` 与 `openapi.yaml` 全量对齐当前行为。
- 契约口径澄清（对齐既有行为，server 侧仅注释无逻辑变化）：
  - `AG_AUTH_MODE=oauth2` 不再表述为「只接受 Cookie」：非 PAT 的 Bearer JWT 仍 401
    （没有 JWKS 可验签），但 `ag_pat_…` PAT 按哈希查库鉴权，可以使用；
    Web 的「访问令牌」入口仅在 `oidc` 模式显示。
  - `POST /tasks/{id}/retry` 前置收窄为「终态且非 `canceled`」：`canceled` 是终局，
    不可重试（02 R9、§7.6）。
  - Runner 镜像示例改为 `ghcr.io/ucm-system/argus-runner-…`。

## 4. Helm：mockLlm 资源配额调大（#218）

- mockLlm requests `50m/32Mi` → `500m/500Mi`，limits `500m/128Mi` → `1000m/1000Mi`：
  此前配额过小，GPT-Zero 在并发压测下容易被限流/OOM。

## 升级注意

1. **chart 版本 0.8.0 → 0.9.0**；`values.yaml` 的 server / mockLlm `tag` 跟随 0.9.0，
   digest 在 tag 构建完成后由回填 PR 钉住。回填前请勿在生产 values 上滚动升级。
2. **Runner 镜像无新版**：本版 `runners/**` 无变化，无需重新拉取 Runner 镜像，
   已有部署不受影响。
3. **mockLlm 资源**：helm upgrade 后 mockLlm Pod 按新 requests/limits 重建，
   集群资源紧张时先确认 500m/500Mi 的余量。
4. **提交页交互变化**：「自定义模型路径」复选框与「手动输入…」模式移除，
   统一为一个联想输入框；依赖旧交互的截图 / 培训材料需更新。
