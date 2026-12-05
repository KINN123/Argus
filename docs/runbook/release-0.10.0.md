# Argus v0.10.0

这一版的主题是 **Genet 部署链路的可靠性**（#224）：部署结束后服务 Pod 日志继续采集，直到 clean 结束才停止；取消的 Task 能真正停下 Job、跑完 clean 并落 `canceled`；部署页读得到 Pod 快照和真实日志。同时收录两个 Runner 的负载口径修订（#223 `agentx` 1.0.20、#221 `aisbench-prefix` 0.2.6）和 Web 端复制功能修复（#222）。

## 镜像（linux/amd64 + linux/arm64，原生构建、无 QEMU）

平台镜像：

| 镜像 | index digest |
|---|---|
| `ghcr.io/ucm-system/argus-server:0.10.0` | `sha256:cab4d3ea495f2db080113118b5f510a69d6ce65c1ad2b7a6363872d4403da10d` |
| `ghcr.io/ucm-system/argus-web:0.10.0` | `sha256:455724a68d8ec000050fb6334dcbecb48a805f9d77ff135a59e8846fe62a1e4c` |
| `ghcr.io/ucm-system/argus-mock-llm:0.10.0` | `sha256:1e5e2563718b6e39866eadb4b497f2a48908dd962ec6b685645d4fb45796667a`（上游 GPT-Zero `v4.0.1`，`mock-llm-upstream.ref` 钉版，本版无变化） |

### Runner 镜像（与平台版本**两套号**）

本版有两个 Runner 发布了新镜像：`agentx` 1.0.20（#223）与 `aisbench-prefix` 0.2.6（#221），
其余沿用各自 `runner.yaml.version`：

| Runner | `runner.yaml.version` | 镜像 ref（GHCR） | 本版变化 |
|---|---|---|---|
| `agentx` | 1.0.20 | `ghcr.io/ucm-system/argus-runner-agentx:1.0.20` | 新版本 |
| `aisbench-prefix` | 0.2.6 | `ghcr.io/ucm-system/argus-runner-aisbench-prefix:0.2.6` | 新版本 |
| `aisbench-sla` | 0.8.0 | `ghcr.io/ucm-system/argus-runner-aisbench-sla:0.8.0` | 无 |
| `endpoint-probe` | 1.0.5 | `ghcr.io/ucm-system/argus-runner-endpoint-probe:1.0.5` | 无 |
| `exist-deploy` | 1.0.4 | `ghcr.io/ucm-system/argus-runner-exist-deploy:1.0.4` | 无 |
| `genet-clean` | 1.0.3 | `ghcr.io/ucm-system/argus-runner-genet-clean:1.0.3` | 无 |
| `genet-deploy` | 1.0.4 | `ghcr.io/ucm-system/argus-runner-genet-deploy:1.0.4` | 无 |
| `mock-deploy` | 1.2.6 | `ghcr.io/ucm-system/argus-runner-mock-deploy:1.2.6` | 无 |

## 1. Genet 部署链路修复（#224）

**服务 Pod 日志采集**

- 采集目录改为 `runners/<deploy runner>/logs/`，与其它 runner 产物使用同一套可读布局。
  此前日志被写进 `attempts/<n>/` 旧目录，部署页按新布局找不到。
- deploy 结束后继续采集，直到 clean 结束才写入 `clean finished` 停止标记；clean 失败时同样停止并留下标记。
- argusd 重启后立即恢复采集。此前要等到下一次对账（最长 30 秒），期间结束的 clean 会漏采。

**取消**

- `cancelling` 状态下排队中的 clean 可以被派发。此前 clean 永远不会被派发，Task 卡在 `cancelling`。
- 取消后 controller 会删除非 clean 的 Job。此前只记录取消意图，被取消的 Job 会一直运行到自行结束。
- Task 等 clean 跑完才落 `canceled`，取消不会删除 clean 的 Job。等待有 2 分钟上限，超时后停掉剩余的 Job 并落 `canceled`。

**部署页**

- `/deploy` 按归档引用读取 Pod 快照。
- `/deploy/logs` 区分三种没有日志的原因：还没有 Pod 快照、有快照但日志尚未落盘、当前没有 Pod。
- 多容器 Pod 按容器分流，可用 `?container=` 选择；响应新增 `log_dir`。
- 前端 Pod 列表每 5 秒刷新，增加容器页签和空态提示。

**资源池**

- 未配置 `observe.k8s.poolNodeSelector` 时，`/pool` 返回 `selector_warning`，页面显示提示。

## 2. Runner：agentx 负载口径必填（#223，1.0.20）

- `concurrency` 与 `benchmark_duration_seconds` 改为必填，不再有默认值。
- 缺少这两项时，runner 解析输入即以退出码 2 失败，并列出缺少的项。

## 3. Runner：aisbench-prefix 负载口径必填与 work_path 缺省值（#221，0.2.6）

- 负载口径 8 项改为每行必填，不再有默认值：`concurrency`、`input_len`、`output_len`、
  `data_num`、`request_rate`、`repeat_rate`、`prefix_num`、`prefix_test`。缺少时 runner 以退出码 2 失败，并列出缺少的项。
- `work_path` 的缺省值 `/tmp/prefix-ws` 此前没有生效，已修复。
- `seed` 缺省为 0，表示纯随机；大于 0 时相同的输入得到相同的数据集。

## 4. Web：复制功能修复（#222）

- 输入原文、参数、YAML 等处的复制统一使用带兜底的复制通道。此前在 http 环境或权限被拒时会失败，却仍显示"已复制"。
- JSON 与 CSV 预览新增复制入口。

## 升级注意

1. **chart 版本 0.9.0 → 0.10.0**。`values.yaml` 中 server 与 mockLlm 的 `tag` 跟随 0.10.0，digest 由回填 PR 钉住。回填前请勿在生产 values 上滚动升级。
2. **Runner 镜像**：需要拉取 `agentx` 1.0.20 与 `aisbench-prefix` 0.2.6 两个新镜像。这两个 Runner 的负载口径参数不再有默认值，缺少这些参数的输入会在 runner 解析时失败，请补齐后重新提交。
3. **资源池**：生产环境请显式配置 `observe.k8s.poolNodeSelector`。不配置时池节点按"带加速卡的节点"自动识别，可能把其它业务的节点算进去。
4. **Genet 地址**：`genet.baseURL` 建议填集群内地址（如 `http://genet-backend.genet.svc:8080`）。runner 里的 curl 不带 CA，访问自签证书的 HTTPS 地址会校验失败。改为集群内地址后，请确认 runner Pod 的出口策略放行该端口。
5. **升级前处于 `cancelling` 的 Task**：新版本会派发 clean，等它结束后落 `canceled`，等待 clean 最长 2 分钟。
6. **API 追加字段**（向后兼容）：`/deploy` 的 `pods_generated_at`、`pods_message`；`/deploy/logs` 的 `log_dir`、`pods[].containers[]`、`entries[].container` 和查询参数 `container`；`/pool` 的 `selector_warning`。
