# Argus v0.6.1

这一版的主题是 **Runner /tmp 上限可配**（#194，D-86）：runner Job 的 `/tmp`
emptyDir 上限从 argusd 编译期常量 256Mi 改为 `AG_RUNNER_TMP_SIZE_LIMIT` 可配
（默认 20Gi）——2026-12-02 SHW5 实测 agentx 解 2.1GB 语料 9 分钟写满 256Mi 被
kubelet Evicted，运维不该为了调它换二进制。同期 **发版说明规范化**（#195）：
`release.yml` 在 tag push 收尾自动建 draft Release 并机器生成完整镜像清单，
`skills/argus-release` 把 Release Note 规范写成红线（v0.6.0 手写清单翻车的修订）。

## 镜像（linux/amd64 + linux/arm64，原生构建、无 QEMU）

平台镜像：

| 镜像 | index digest |
|---|---|
| `ghcr.io/ucm-system/argus-server:0.6.1` | `sha256:b8395841f1f11f7e7aa4baf118fbd1343edea24bb7b1a716cb3317811681ea27` |
| `ghcr.io/ucm-system/argus-web:0.6.1` | `sha256:75f9e50c9704b284d9c7cbe282910ecc09ffc0359350fb9ac206e5f11eb3e356` |
| `ghcr.io/ucm-system/argus-mock-llm:0.6.1` | `sha256:a5e98df20f254dea810f2300d730d99a07b6aff3cd4741e4cbd7093b964ae9fb`（上游 GPT-Zero `v4.0.1`，`mock-llm-upstream.ref` 钉版，本版无变化） |

### Runner 镜像（与平台版本**两套号**，#158）

本版 `runners/**` **零变更**——8 个 runner 镜像沿用 v0.6.0 版本线，无需重发：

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

## 1. Runner /tmp 上限可配（#194，D-86）

- 背景（SHW5 实测）：agentx runner 解 2.1GB 语料在 `/tmp` 落中间文件，9 分钟
  写满 256Mi 的 emptyDir，kubelet 以 Evicted 驱逐 Pod。上限原是 `render.go` 的
  编译期常量；chart 顶层 `tmpSizeLimit` 只作用于控制面 Pod，运维无法不换二进制调整。
- 渲染：runner Job 的 `/tmp` emptyDir 上限由 `AG_RUNNER_TMP_SIZE_LIMIT` 决定，
  **默认 20Gi**；覆盖优先级：显式 override（executor.Options）> 进程 env > 默认。
- 非法 quantity 渲染期拒绝（与 cpu/memory、`resources.shm` 同口径，§3.4），
  不静默回退。
- chart：`config.runnerTmpSizeLimit` → ConfigMap `AG_RUNNER_TMP_SIZE_LIMIT`；
  顶层 `tmpSizeLimit` 加注释明确**只作用控制面**自己的 `/tmp`，与本项无关。
- 设计同步：execution §2.1、views/06 §3.3、control-plane C-11、ARCHITECTURE
  2.0.11 变更记录 + D-86 决策（编号避开已占用的 D-79~D-85）。

## 2. 发版说明规范化（#195）

- `release.yml` 新增 `release-notes` job：tag push 收尾聚合 merge job 的实测
  index digest、解析 tag 处 `runners/*/runner.yaml` 的顶层 `version`（口径同
  runner.yml），机器生成「完整镜像清单」，并自动建 **draft Release**（主题 /
  主要变更 / 镜像清单 / 升级注意 四段骨架）；发版人补全 TODO 后 publish。
- `skills/argus-release` 新增 Release Note 规范红线：清单必须完整且是完整 ref、
  Runner 版本一律取 `runner.yaml.version`、平台镜像必须带 index digest、正文
  自包含、带 TODO 不许 publish。

## 升级注意

- **`config.runnerTmpSizeLimit` 默认从 256Mi 放大到 20Gi**：节点磁盘紧张的环境
  请显式调小（values `config.runnerTmpSizeLimit`，或进程 env
  `AG_RUNNER_TMP_SIZE_LIMIT`）；非法 quantity 会在渲染期直接报错（不静默回退）。
- **digest 回填窗口**：tag 推送 → digest 回填 PR 合入之间，`values.yaml` 的
  digest 仍指 v0.6.0 镜像——该窗口内勿用生产 values 部署（`_helpers.tpl` digest 优先）。
- RBAC 无变化；mock-llm 上游 ref 无变化（仍 `v4.0.1`）；Runner 镜像零重发。
- API 无变更；无数据库迁移。
