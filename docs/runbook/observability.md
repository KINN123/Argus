# 观测与排障（`/metrics` 指标清单 + Task 打包下载）

面向值班与排障：**怎么判断"是平台问题还是环境问题"**，以及**怎么把一次失败的 Task 打包带走**（人看 / 丢给 AI 分析）。
指标清单与包内布局以代码为唯一事实源（`server/internal/api/metrics.go` / `bundle.go`），
2026-12-02 按实测逐项核对重写。

## 1. `/metrics`（Prometheus 文本 exposition）

不需要鉴权（与 `/healthz`、`/readyz` 同级），端口同控制面 8080。
**前缀混用是现状**：审计组已更名 `argus_*`，其余仍是 `testplane_*`（v2 品牌更名只做了一半，
改齐是独立事项，别在这里"顺手统一"——看板/告警按本表接）。

### 请求与调度（`testplane_*`）

| 指标 | 类型 | 用途 |
|---|---|---|
| `testplane_http_requests_total{method,code}` | counter | 请求量与错误率（按 method + 状态码分组；**没有** path 维度、没有延迟直方图） |
| `testplane_tasks_total{status}` | gauge | Task 数量按状态（8 值全量预置，含 0 序列） |
| `testplane_attempts_active` | gauge | 进行中的 Attempt 数（preparing/running） |
| `testplane_endpoint_leases` | gauge | 端点租约数（互斥槽位占用） |
| `testplane_queue_waiting{reason}` | gauge | 排队中的 Task 数，按 `waiting_reason`（`slot_waiting/global_limit/queue_full/insufficient_resources/gang_pending` 全量预置） |
| `testplane_up` / `testplane_metrics_scrape_timestamp_seconds` | gauge | 进程存活 / 采样时间戳 |

DB 采样失败时输出 `# testplane_db_metrics_error 1`，**只**影响 DB 类指标（tasks/attempts/leases/queue），HTTP 与审计组照常输出——`/metrics` 永不 500。

### 审计拒绝（接入层 401/403/CSRF，`argus_*`）

拒绝类审计是**异步有界**的（容量 1024，满了丢弃不阻塞请求；401 按 `(来源 IP, 1min)` 聚合）。

| 指标 | 类型 | 含义 / 看什么 |
|---|---|---|
| `argus_audit_rejected_written_total` | counter | 成功落库的拒绝审计条数（聚合后的条数，不是请求数） |
| `argus_audit_rejected_dropped_total` | counter | 队列满被丢弃的条数。**持续 > 0 = 有人在刷接口或 DB 太慢**，两边都要查 |
| `argus_audit_rejected_failed_total` | counter | 落库失败（DB 错误）；配合日志里的 `dropped=true` 采样定位 |
| `argus_audit_rejected_suppressed_total` | counter | 被 401 聚合窗口压掉的条数（`suppressed_count` 的累计） |

> v1 手册里的 `testplane_http_request_duration_seconds`、`testplane_jobs_created/deleted_total`、
> `testplane_reconcile_runs_total` 在 v2 代码里**不存在**（从未实现或已删）——别按它们配看板。

### 典型判读

| 现象 | 先看哪 | 结论方向 |
|---|---|---|
| `/readyz` 503 | Pod 日志里 `readyz` 的拒绝原因 | DB 不可达 / 迁移版本不匹配（不是 K8s 问题：liveness 不含 DB，不会重启） |
| Task 卡在 `queued` | `GET /api/v1/queue-status` 的 `volcano` 块 + `testplane_queue_waiting{reason}` | 队列满/配额不足 = 等资源；队列空还在排 = 卡平台槽位（`AG_MAX_GLOBAL_CONCURRENCY`） |
| Job 堆积不回收 | `kubectl -n argus get jobs` 看 `AGE` + `AG_JOB_GC_ENABLED` | GC 被关/无权限；终态 Job 至少留 `GCTerminalAge=1h`（代码常量，不可配——给读日志留窗口，不是故障） |
| 登录失败但 IdP 正常 | Pod 日志 `oidc` / `callback`；`oidc.redirectURL` 是否与 IdP 登记逐字节一致 | 九成是 redirect_url 或 `session.secure` 配错（HTTPS 才能 `secure=true`） |
| 审计表疯狂增长 | `argus_audit_rejected_suppressed_total` / `dropped_total` | 有人在刷 401；考虑在 Ingress 层限流 |

## 2. 把一次 Task 打包带走

```bash
# 细粒度：看清单再挑
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/tasks/$TASK/artifacts" | jq
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/tasks/$TASK/files?path=<path>" -o out.bin

# 一次性：打包（zip）
curl -sS -H "Authorization: Bearer $TOKEN" \
     "$BASE/api/v1/tasks/$TASK/bundle" -o "task-$TASK.zip"
unzip -l "task-$TASK.zip"
```

包内固定布局（D-56；`server/internal/api/bundle.go` 实测）：

```
MANIFEST.json                    ← 永远第一个条目；看 counts / files[] / missing[]（缺什么、为什么缺）
report.json  report.md  metadata.json
events.jsonl                     ← 全量状态事件（按 seq），敏感键已打码
artifacts/index.json + artifacts/<path>
exports/<attempt>/<file>         ← exports 落档（.exports.env）
logs/attempts/<n>/runners/<seq>.log
logs/deploy/<pod>.log            ← 实时窗口（Pod 被 GC 回收后就没了，MANIFEST 会写进 missing）；
                                    多容器 Pod 每个容器一个文件 logs/deploy/<pod>.<container>.log
```

**排障顺序建议**：先看 `MANIFEST.json` 的 `counts` 与 `missing` → 再看 `report.json` 的
`counts/failures` → 最后才翻日志（日志量最大）。
给 AI 分析时，直接把这一个 zip 丢进去即可——它自带"缺了什么"，不需要额外上下文。

## 3. 对象存储（P1，可选）

D-56 的裁决（v2 沿用）：**唯一真源是 PVC 文件系统**，S3 兼容存储（MinIO / rustFS 等）只作为
**P1 的可选镜像**，不做依赖、不改任何端点契约。要接的时候只增加"把 PVC 内容镜像出去"的
旁路作业，`/bundle`、`/files`、`/artifacts` 的行为不变。
