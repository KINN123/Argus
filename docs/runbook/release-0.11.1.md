# Argus v0.11.1

这一版是 **0.11.0 的部署测试反馈修复版**（#236/#237/#238 三连修）：runner 自报失败码贯通到平台记录、`hard_fail` 形参错位修正、`TYPE_MISMATCH` 报错补可操作提示。平台三件除上述修复外无行为变化。

## 镜像

完整镜像清单（平台 + 全部 Runner，含实测 index digest）由 release.yml 自动生成，见 GitHub Release
v0.11.1 的「镜像清单」段——清单是机器事实，runbook 不手工维护 digest 表。

本版 Runner 版本变化：
- `aisbench-prefix` **0.2.7 → 0.2.8**（hard_fail 形参错位修正 + 冒烟新增带码失败路径断言）；
- `aisbench-sla` **0.8.1 → 0.8.2**（同款 hard_fail 修正 + run.sh 滞留的 VERSION 串对齐）；
- 其余 Runner 沿用各自 `runner.yaml.version`，本版无内容变化。

## 1. runner 自报失败码贯通（server，#236）

失败路径此前不读 result.json，runner 自报的 `error.code ∈ 附录 D` 一律被吞成 `RUNNER_NOO_EXIT`——0.11.0 的「坏参数带行号一句话报错 + VALIDATION_ERROR」在失败路径上用户不可见（实测 t-20261207-S452）。

- 新增 `report.Validator.ClassifyRunnerFailure` 轻量归类入口：result.json 存在且可解析、`status=failed`、标识与执行记录一致、码 ∈ 附录 D 才采纳；**不做**三选一存在性与 schema 校验——超时 / 容器错误 / 内部错误的相位归因不被产物内容覆盖。
- `orchestrator` 的 failed 相位在 `failureFromOutcome` 之前接线；timeout 相位明确不接。

## 2. hard_fail 形参错位修正（runners，#237）

`hard_fail()` 函数体声明 `(message, note, code, retryable)` 而带码调用点按 `(message, code, note, retryable)` 传参，`error.code` 落成中文提示语（#236 修好贯通后才暴露）。prefix 与 sla 同修（sla 三处调用点约定还互相打架，一并按新约定重写）；顺带把 sla run.sh 滞留的 `VERSION="0.8.0"` 串对齐。prefix 离线冒烟扩到 96 断言（新增「工具 exit 2 → VALIDATION_ERROR」「服务不可达 → ENDPOINT_UNREACHABLE」两条带码失败路径回归）。

## 3. TYPE_MISMATCH 可操作提示（server，#238）

string 参数收到数值/布尔时（如 `repeat_rate` 写裸数字 `90`），TYPE_MISMATCH 消息追加「该参数声明为字符串，请把值加引号写成字符串（如 "90"）」。schema 不变（union 需要改 openapi 契约，超出 bug 修复面）。

## 升级注意

1. **chart 版本 0.11.0 → 0.11.1**。server 与 mockLlm 的 `tag` 跟随 0.11.1（`digest` 保持空，按 tag 部署）。
2. **aisbench-prefix 0.2.8 / aisbench-sla 0.8.2**：部署测试方验证「失败码可见」需把提交体的 `version` 指到新版本（旧版本镜像的 result.json 仍是中文 code，且旧 server 不读它）。
3. 无其它升级动作：探针遗留 GC（0.11.0 引入）与本版无交互。
