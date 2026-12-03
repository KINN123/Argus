# Argus v0.8.0

这一版的主题是 **Runner 结果可读性**（#212）：aisbench-prefix / aisbench-sla 的人读报告
按「结论 → 对比 → 明细」重排，聚合表升格为 `result.csv`，并新增 `metrics_info` 支持
PD 分离时从多个 metrics 端点采命中率（逐端点 + 合计）。同一版还收了一批
**日志 / 产物 / 提交流程的可读性修复**（#204、#205、#207、#209、#211）。

## 镜像（linux/amd64 + linux/arm64，原生构建、无 QEMU）

平台镜像：

| 镜像 | index digest |
|---|---|
| `ghcr.io/ucm-system/argus-server:0.8.0` | `sha256:8a8a7b7db110dfa0ba05b354fdcc0807810d41ebf146d6fb86249c3c21292ec3` |
| `ghcr.io/ucm-system/argus-web:0.8.0` | `sha256:aec1433b1fca8f6bd76b668d1ee5ee71d1319215d6231430f751ceb77af5ec63` |
| `ghcr.io/ucm-system/argus-mock-llm:0.8.0` | `sha256:a3253b003f18d5e5f9dac38bbb9119559471e59fe160c23b17d29dda7f3a7588`（上游 GPT-Zero `v4.0.1`，`mock-llm-upstream.ref` 钉版，本版无变化） |

### Runner 镜像（与平台版本**两套号**）

本版 `runners/**` 更新了两个 Runner（#212），其余沿用各自 `runner.yaml.version`：

| Runner | `runner.yaml.version` | 镜像 ref（GHCR） |
|---|---|---|
| `agentx` | 1.0.19 | `ghcr.io/ucm-system/argus-runner-agentx:1.0.19` |
| `aisbench-prefix` | **0.2.5** | `ghcr.io/ucm-system/argus-runner-aisbench-prefix:0.2.5` |
| `aisbench-sla` | **0.8.0** | `ghcr.io/ucm-system/argus-runner-aisbench-sla:0.8.0` |
| `endpoint-probe` | 1.0.5 | `ghcr.io/ucm-system/argus-runner-endpoint-probe:1.0.5` |
| `exist-deploy` | 1.0.4 | `ghcr.io/ucm-system/argus-runner-exist-deploy:1.0.4` |
| `genet-clean` | 1.0.3 | `ghcr.io/ucm-system/argus-runner-genet-clean:1.0.3` |
| `genet-deploy` | 1.0.4 | `ghcr.io/ucm-system/argus-runner-genet-deploy:1.0.4` |
| `mock-deploy` | 1.2.6 | `ghcr.io/ucm-system/argus-runner-mock-deploy:1.2.6` |

## 1. Runner 结果可读性（#212）

### aisbench-prefix 0.2.5

- `result.html` 只留「**结论速览 + 阶梯对比**」：组行带上写明该组参数（输入/输出长度、
  预埋率 `repeat_rate`、前缀数、dp、形态），表内带 HBM 与 **External** 命中率列。
  去掉「行 = 并发、列 = 组」的透视表与并集趋势图——各组的并发阶梯本来就可以不同。
- 修两处报告缺陷：按阶段循环追加组条目导致同组表重复渲染；趋势图 x 取「组内点序」
  在组间阶梯不同时没有共同语义。
- 聚合 CSV 从 `aisbench_result.csv` **升格为 `result.csv`**（平台 CSV 页/打包 `result/`
  直接认，上游列序不变；每点的 `points/g*-c*/aisbench_result.csv` 原样保留）。
- 新增 `metrics_info`（完整 URL 列表，PD 分离填各 P 节点）：逐端点 + 合计都上报，
  `result.json` 的 `hit_rate` 带 `labels.endpoint`，`result.html` 出「按 metrics 端点」表。

### aisbench-sla 0.8.0

- `result.html` 重排为「结论卡 → 判定口径与负载形态 → 探测阶梯 → 趋势 → 降级与警告」：
  SLA 阈值直接印在表头、越线单元格标红；趋势图 **x 改为并发升序**（旧版按探测顺序，
  二分点往回跳导致假锯齿）；补上负载形态与 HBM/External 两列命中率。
- 新增 `result.csv`（与阶梯表同列同序、一行一个探测点，平台直读）。
- 新增 `metrics_info`：逐端点指标 + 聚合那条并存，`sla_summary.json` 的
  `points[].hit_rate_by_endpoint` 带明细，`result.html` 出逐端点表。

## 2. 日志：展开改固定视口弹窗 + 终态续读到 EOF（#205、#207）

- 「展开」不再把整页撑高，而是打开固定视口大窗（高 `calc(100vh-3rem)`，窗内独立滚动），
  保留跟随最新 / 上滚暂停 / 复制 / 下载；Deploy 日志的 Pod / 容器页签与「先看最新 40 行」都在窗内。
- 终态日志按 `X-Log-Offset` **续读到 EOF**（≤2 MB），运行中追历史积压同一轮连续读满块；
  超过 2 MB 明确提示并给完整文件入口。

## 3. CSV 预览可读性（#211）

- 单元格改为单行 + `max-w` 截断 + `title`，数字不再按字符折行；表头 sticky。
- 产物弹窗的 CSV 容器改为 `min-h-0 flex-1`，横向 / 纵向滚动条都在可视区域内。
- 两个 CSV 视图都显示「N 列 × M 行」，>8 列时提示可横向滚动。

## 4. 提交 Task 的时序修复（#209）

Runner 目录未就绪（`deployRunnerName === null`）时禁用「提交 Task / 校验全部配置」，
避免把默认「平台部署」误判成「已有服务」、报 `task.service.url 必填` 并停在 `/submit`。

## 5. Helm：主 Service/PDB selector 收窄（#204）

`service.yaml`、`pdb.yaml` 的 selector 补 `app.kubernetes.io/component: control-plane`：
mock-llm Pod 不再混入 argus 的 endpoints（此前导致全站 5s/504），PDB 也不再被稀释。

## 升级注意

1. **chart 版本 0.7.0 → 0.8.0**；`values.yaml` 的 server / mockLlm `tag` 跟随 0.8.0，
   digest 在 tag 构建完成后由回填 PR 钉住。回填前请勿在生产 values 上滚动升级。
2. **Runner 镜像两套号**：`aisbench-prefix:0.2.5` 与 `aisbench-sla:0.8.0` 需要重新拉取
   （node 上已缓存旧版时用 `load-image` / `crictl pull` 更新）。Runner 版本号与平台
   `v0.8.0` 互不引用，别按平台 tag 给 Runner 打号。
3. **产物名变化**：aisbench-prefix 的聚合 CSV 由 `aisbench_result.csv` 改为 `result.csv`
   （平台 CSV 页按 `result.csv` 渲染；历史 Task 不受影响）。依赖旧文件名的脚本请改。
4. **PD 分离服务**：给 `aisbench-prefix` / `aisbench-sla` 的输入加
   `metrics_info: ["http://P1:8090/metrics", ...]` 才能拿到逐端点命中率；没配时仍按
   被测服务 `host:port` 采集。URL 里**不要带凭据**（user:pass@），Runner 会直接拒绝。
5. **日志预览**现在会把终态日志读完（≤2 MB）；超大日志请走 `stdout.log` 下载。
