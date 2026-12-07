# Argus v0.11.0

这一版的主题是 **「参数说明可读性」与「坏参数前置拦截」**（issue #233：`repeat_rate:"90"` 在每个并发点炸裸 traceback 的现场修复），顺带补上模型探针（model-probe）遗留对象的 GC 兜底——命名空间里 Completed 的 `argus-model-probe-*` 不再无限堆积。

## 镜像

完整镜像清单（平台 + 全部 Runner，含实测 index digest）由 release.yml 自动生成，见 GitHub Release
v0.11.0 的「镜像清单」段——清单是机器事实，runbook 不手工维护 digest 表。

本版 Runner 版本变化：
- `aisbench-prefix` **0.2.6 → 0.2.7**（issue #233 主修复，见下）；
- `aisbench-sla` **0.8.0 → 0.8.1**（参数说明重写随版本钉住，行为不变）；
- 其余 Runner 沿用各自 `runner.yaml.version`，本版无内容变化。

## 1. repeat_rate 裸百分数与坏参数前置拦截（#233，aisbench-prefix 0.2.7）

- `repeat_rate` 接受 `90`、`90%`、`0.9` 三种写法（比率 >1 只可能是百分数，归一成 0.9；带 `%` 的超界值如 `900%` 仍拒绝）。此前 `"90"` 会在每个并发点各炸一次裸 traceback、全部跑完才下结论。
- 解析期校验前置：`concurrency` 缺失/空数组、`repeat_rate` 超界/写错在拆组时**带行号**拒绝（exit 2 + `VALIDATION_ERROR`），不再白等最长 3 分钟可达性预检；正整数口径字段（input_len/output_len/data_num/prefix_num/dp/repeat/npu_num/concurrency 每项）真正拒绝 0（`prefix_num=0` 此前在工具里除零）。
- 工具侧参数错误改为一句话报错 + 退出码 2（`EXIT_USAGE`），Runner 立即标 `VALIDATION_ERROR`。
- 参数说明重写为「第一句大白话 + 填写格式」；`example` 全链路（runner.yaml → openapi → API → 前端）打通，结构化输入的 placeholder 显示示例值。

## 2. 参数说明按 markdown 渲染（web）

- 提交页结构化输入的「?」帮助改为点击开合的**浅色 Popover 面板**（原反色单行 tooltip 装不下整段说明），`**强调**`、`` `值` ``、列表正常渲染，并附「例 x / 缺省 x」；Runner 抽屉的参数表与「说明」同步渲染 markdown。
- `runner.yaml` 的 description 全量复审为白话口径（aisbench-prefix/sla 重写，其余 runner 已合规）。

## 3. model-probe 探针遗留 GC 兜底（server）

- `GET /models` 的目录探针 Job 故意不带 `argus.io/managed`（防 GC 误删运行中的探针），自清靠 `ttlSecondsAfterFinished` + 读完日志删 Job；TTL/级联偶发失灵时 Completed Pod 会无人认领地堆积。
- `executor.CollectGarbage` 按 `argus.io/component=model-probe` 补第 6 条判据：只清「终态满 1h 的 Job」与「所属 Job 已消失的非 Running Pod」，运行中的探针绝不碰（单测 + kind 真机合成遗留物验证）。

## 升级注意

1. **chart 版本 0.10.2 → 0.11.0**。server 与 mockLlm 的 `tag` 跟随 0.11.0（`digest` 保持空，按 tag 部署）。
2. **aisbench-prefix 用到 0.2.7 需在提交体写 `version: "0.2.7"`**（Task 钉 `name@version`，不写用默认引用）；`repeat_rate` 旧写法（`90%`/`0.9`）完全兼容，`"90"` 从本版起合法。
3. **web**：参数帮助的交互从 hover tooltip 变为点击开合的 Popover；说明面板按 markdown 渲染——若 runner 的 description 含 markdown，现在会被正式渲染而不是裸文本。
4. **运维**：升级后第一轮 GC（≤5 分钟）会清掉历史遗留的 Completed 探针 Pod；无需手工清理。
