# Argus v0.7.0

这一版的主题是 **Task 结果工作区与可读产物目录**（#198，D-87）以及
**全站信息清晰度与操作指引**（#199）。Task 详情统一按 Runner 组织结果、日志、
文件和执行信息；新 Task 的实际落盘与 zip 不再要求用户理解
`attempts/1/runners/2` 这类内部编号，同时保留历史 Task 的读取与下载兼容性。

## 镜像（linux/amd64 + linux/arm64，原生构建、无 QEMU）

平台镜像：

| 镜像 | index digest |
|---|---|
| `ghcr.io/ucm-system/argus-server:0.7.0` | `sha256:8094cd3defd0cfd09aceda4e2b7acb6931d05a4cdbd7a27c3f48d78f119cba4c` |
| `ghcr.io/ucm-system/argus-web:0.7.0` | `sha256:22565aafd28400499c077d84afe0583392fa624d64d2420d4c5b90c970eb6743` |
| `ghcr.io/ucm-system/argus-mock-llm:0.7.0` | `sha256:4908c826d2c5c2fb6cde157518b3c2cd53a2f1a62912875a9757801e61df7e71`（上游 GPT-Zero `v4.0.1`，`mock-llm-upstream.ref` 钉版，本版无变化） |

### Runner 镜像（与平台版本**两套号**）

本版 `runners/**` **零变更**——8 个 Runner 镜像沿用各自 `runner.yaml.version`，无需重发：

| Runner | `runner.yaml.version` | 镜像 ref（GHCR） |
|---|---|---|
| `agentx` | 1.0.19 | `ghcr.io/ucm-system/argus-runner-agentx:1.0.19` |
| `aisbench-prefix` | 0.2.3 | `ghcr.io/ucm-system/argus-runner-aisbench-prefix:0.2.3` |
| `aisbench-sla` | 0.6.2 | `ghcr.io/ucm-system/argus-runner-aisbench-sla:0.6.2` |
| `endpoint-probe` | 1.0.5 | `ghcr.io/ucm-system/argus-runner-endpoint-probe:1.0.5` |
| `exist-deploy` | 1.0.4 | `ghcr.io/ucm-system/argus-runner-exist-deploy:1.0.4` |
| `genet-clean` | 1.0.3 | `ghcr.io/ucm-system/argus-runner-genet-clean:1.0.3` |
| `genet-deploy` | 1.0.4 | `ghcr.io/ucm-system/argus-runner-genet-deploy:1.0.4` |
| `mock-deploy` | 1.2.6 | `ghcr.io/ucm-system/argus-runner-mock-deploy:1.2.6` |

## 1. 统一 Task 结果工作区（#198）

- 左侧按 Runner 名称选择执行项，右侧统一查看结果、日志、文件与执行信息；深链使用
  `?runner=<名称>`，不再把 Attempt 或数字 Runner 目录作为用户导航。
- 成功 Task 默认打开主结果，失败 Task 直达失败 Runner 日志，运行中 Task 继续自动
  跟随活动 Runner 日志。
- `result.html` / `result.csv` / `result.json` 同处切换；JSON 指标支持搜索，CSV 支持
  通用表格预览。文件严格限定当前 Runner，支持搜索、类型过滤与分页。
- deploy Runner 区分 Runner 日志与服务 Pod 日志，保留 Pod / 容器切换、重启、日志
  缺口和 collection stopped 标记。
- 宽日志保留原始空白并横向滚动；TQDM 的单独 `\r` 刷新只保留最后可见版本，ANSI
  控制序列不进入展示，下载仍保留原始文件。

## 2. D-87：可读产物布局与 zip 结果提升（#198）

新 Task 使用以下相对 Task 根目录的布局，`<Runner 名-短哈希>` 既可读又能避免名称
归一化后的碰撞：

```text
input/<Runner 名-短哈希>/params.*
runners/<Runner 名-短哈希>/result.*
runners/<Runner 名-短哈希>/logs/stdout.log
exports/<Runner 名-短哈希>.exports.env
deploy-state.json
```

zip 将新结果提升到 `result/<Runner 名-短哈希>/result.*`，专属日志与 exports 不再
重复打包。读取端通过已落库的 `input_ref` 区分新旧布局：历史 Task 即使 `attempt=1`
也继续读取原 `attempts/...`，不会被误判成新目录。

## 3. 全站信息清晰度与操作指引（#199）

- 概览明确“终态成功率 = 成功 / 已结束 Task”；资源池不在源状态和降级 Banner 中重复
  展示同一错误。
- Runner 目录新增名称 / 说明搜索，区分可用与已退役数量，角色与失败策略中文化。
- 提交页区分“校验输入”与“校验全部配置”，直接解释 precheck auto / off 的行为。
- 管理台统一中文术语；集群与队列移除残留 seq，并为 Volcano 未安装、无权限和调度器
  不可达提供可操作的说明。
- 文档新增结果与日志指南，修正旧目录、CLI、MCP 日志端点和 retry / attempt 兼容语义；
  API 页明确 attempts 端点只用于历史兼容。

## 升级注意

- **zip 消费方需要适配新路径**：新 Task 的主结果位于顶层 `result/`；旧 Task 包和历史
  API 保持兼容。不要再为新 Task 拼接 `artifacts/attempts/1/runners/<seq>`。
- **日常重跑请创建新 Task**：控制台使用“修改并重新提交”，不会覆盖原 Task。旧 retry /
  attempt API 与 `AG_ATTEMPT` 仅为历史记录和自动化兼容保留。
- **digest 回填窗口**：tag 推送 → digest 回填 PR 合入之间，`values.yaml` 的 digest 仍指
  v0.6.1 镜像——该窗口内勿用生产 values 部署（`_helpers.tpl` digest 优先）。
- RBAC 无变化；mock-llm 上游 ref 无变化（仍 `v4.0.1`）；Runner 镜像零重发。
- 无数据库迁移；新增 Task 级 Runner API 别名，原 attempt 级端点保留历史兼容。
