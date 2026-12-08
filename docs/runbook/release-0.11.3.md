# Argus v0.11.3

这一版是 **0.11.2 的部署测试反馈修复版**（#253）：deploy/clean 失败归类读 deploy-state.json——#236 的失败码贯通补全 deploy 侧。平台三件除上述修复外无行为变化。

## 镜像

完整镜像清单（平台 + 全部 Runner，含实测 index digest）由 release.yml 自动生成，见 GitHub Release
v0.11.3 的「镜像清单」段——清单是机器事实，runbook 不手工维护 digest 表。

本版 Runner 版本变化：**无**。全部 Runner 沿用各自 `runner.yaml.version`（镜像随发版重建，digest 以本版 Release 清单为准）。

## 1. deploy/clean 失败归类读 deploy-state.json（server，#253）

#236 的失败码贯通只认测试 runner 的产物契约 result.json；deploy runner 的产物契约是 deploy-state.json（§9.2），其 failure{code,reason,message}（DEPLOY_FAILED / DEPLOY_BLOCKED）到不了平台记录——0.11.2 实测（genet-deploy 1.0.6 values 预检触发，Pod 日志与 deploy-state.json 都写明 DEPLOY_FAILED，平台只剩「Error (exit code 2)」）。

- `ClassifyRunnerFailure` 按 role 分派产物契约：deploy/clean 读 deploy-state.json（复用 server 侧 deploystate.Parse，含五值 phase 枚举与字段校验）；test/pre_check 走 result.json 原路径不动。
- 保守口径同 #236：文件缺失 / 解析不过 / 无 failure / 码不在附录 D → 回退 outcome 相位归因，超时 / Pod 错误语义不被覆盖。
- 连锁修正：DEPLOY_BLOCKED（retryable=true）被 runner_runs.error_code 记下后，outcome.go 的部署分支不再死代码——blocked/超窗 → service_unavailable（可重试）恢复 execution.md:429 的映射；DEPLOY_FAILED → failed。

## 升级注意

1. **chart 版本 0.11.2 → 0.11.3**。server 与 mockLlm 的 `tag` 跟随 0.11.3（`digest` 保持空，按 tag 部署）。
2. **部署失败码可见**：genet-deploy 需 **1.0.6**（0.11.2 已随版发布；更旧版本的 deploy-state.json 仍是正确 schema，但 values 预检是 1.0.6 才有）。server 升到 0.11.3 后，deploy 失败的 Task 终态会按 D-47 映射：DEPLOY_FAILED → failed；DEPLOY_BLOCKED → service_unavailable（可重试）——此前一律 failed。
