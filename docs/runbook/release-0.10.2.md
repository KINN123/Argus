# Argus v0.10.2

这一版的主题是 **发版流水线收敛后的第一个版本**（#230：打一次 tag 即产出平台与全部 Runner 镜像、values 按 tag 部署不再回填 digest），并把 #231 新合入的 `sleep` 空跑 Runner（1.0.0）的镜像随本版首发。平台三件（server / web / mock-llm）代码与 0.10.1 一致，仅随 chart 版本重新出镜像。

## 镜像

完整镜像清单（平台 + 全部 Runner，含实测 index digest）由 release.yml 自动生成，见 GitHub Release
[v0.10.2 的「镜像清单」段](https://github.com/ucm-system/Argus/releases/tag/v0.10.2)——清单是机器事实，runbook 不手工维护 digest 表。

本版 Runner 版本变化：`sleep` 1.0.0（**新增**，首次随发版产出镜像）；其余 Runner 沿用各自 `runner.yaml.version`，本版无内容变化。

## 1. 发版流水线收敛（#230）

- 打 `v*` tag 后一条流水线一次构建平台三件 + 全部 Runner 镜像（双架构，Runner version 取各自 `runner.yaml.version`），Release 镜像清单的 digest 全部为本次构建实测值。
- `runners/**` 合入 main 不再单独发镜像（`runner.yml` 只做 PR 构建验证与手工补发）；发一个版本 = 一个发布 PR + 一个 tag。
- `values.yaml` 的 server / mockLlm `digest` 置空：values 按 tag 部署；要钉 digest 的部署从 Release 镜像清单取值填 `image.digest`（digest 优先于 tag）。

## 2. 新增 sleep 空跑 Runner（#231，1.0.0）

- `runners/sleep`（`role: test`）：睡满 `duration_seconds` 后直接成功——用于占位与编排调试（验证 Task 状态机、超时/取消链路、runner 串行编排，或在两个有副作用的 runner 之间拉开时间间隔）。不发请求、不碰服务端点、不产出业务指标（空 metrics 满足 D-74 三选一产物契约）。
- 镜像 `argus-runner-sleep:1.0.0` 随本版首发，无需额外发布动作。

## 升级注意

1. **chart 版本 0.10.1 → 0.10.2**。server 与 mockLlm 的 `tag` 跟随 0.10.2（`digest` 保持空，按 tag 部署；要钉 digest 从 Release 镜像清单取）。
2. **sleep Runner**：如需使用，提交体 `runners[]` 写 `runner: sleep`、`version: "1.0.0"`；镜像已随本版自动构建并入库，无需额外操作。
3. **对发版人的流程提示**（#230）：发版 = 一个发布 PR + 一个 tag；镜像清单在 Release 页自动生成（平台与 Runner 的 digest 都是本 run 实测值），不再回填 digest、不再有回填 PR。
