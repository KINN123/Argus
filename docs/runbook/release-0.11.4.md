# Argus v0.11.4

这一版是 **0.11.3 的部署测试反馈修复版**（#256）：容器从未启动（节点侧 containerd/runtime 故障，`Terminated.Reason=StartError` 等、ExitCode 128）被误归 `RUNNER_NONZERO_EXIT`（不可重试）——现在归 `EXECUTOR_POD_ERROR`（可重试，附录 D「换节点/重调度后可能成功」）。平台三件除上述修复外无行为变化。

## 镜像

完整镜像清单（平台 + 全部 Runner，含实测 index digest）由 release.yml 自动生成，见 GitHub Release
v0.11.4 的「镜像清单」段——清单是机器事实，runbook 不手工维护 digest 表。

本版 Runner 版本变化：**无**。全部 Runner 沿用各自 `runner.yaml.version`（镜像随发版重建，digest 以本版 Release 清单为准）。

## 1. 容器从未启动 → EXECUTOR_POD_ERROR（server，#256）

节点侧 containerd 偶发故障（sandbox 创建失败）时容器**从未启动**：`Terminated.Reason=StartError`（ExitCode 128）。`isPodAbnormalReason()` 未列这三个原因 → K8sReason 为空 → 被归 `RUNNER_NONZERO_EXIT`（不可重试）：归因错（节点运行时故障引去查 runner）+ 可重试性错（现场 StartError 失败 → 重提即 succeeded，t-20261208-TDWH / t-20261208-E6DJ）。

- `isPodAbnormalReason()` 补 `StartError` / `CreateContainerError` / `RunContainerError` → `EXECUTOR_POD_ERROR`（可重试），containerd 原文 message 与 `K8sReason` 保留。
- issue 的可选建议 2（exit_code==128 且无产物兜底）不采纳：保守起见只收能确定判定的 Pod Reason。
- 单测：StartError（含 runtime 原文保留断言）+ CreateContainerError / RunContainerError 两个变体。

## 升级注意

1. **chart 版本 0.11.3 → 0.11.4**。server 与 mockLlm 的 `tag` 跟随 0.11.4（`digest` 保持空，按 tag 部署）。
2. 无其它升级动作。升级后节点 runtime 故障（容器未启动）的失败会正确显示 `EXECUTOR_POD_ERROR` + `retryable=true`，重提 Task 可恢复。
