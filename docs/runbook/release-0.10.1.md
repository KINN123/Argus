# Argus v0.10.1

这一版的主题是 **0.10.0 现场跟进**（#227）：修掉升级后仍然"服务 Pod 日志尚未落盘"的根因（集群只读 Role 缺 `pods/log get` + 采集器静默重试），采集器与部署页把失败原因说清楚；`GENET_API_KEY` 改为平台默认绑定，用户提交不再手填；Runner 镜像支持部署侧 values 改写（内网仓库），CI 与发版口径简化。同时收录两个 Runner 的稳健性修订（`genet-deploy` 1.0.5、`genet-clean` 1.0.4）。

## 镜像（linux/amd64 + linux/arm64，原生构建、无 QEMU；平台与 Runner 全部由 v0.10.1 tag 一次构建）

平台镜像：

| 镜像 | index digest |
|---|---|
| `ghcr.io/ucm-system/argus-server:0.10.1` | `sha256:729afe3987761fa4d3f3f035f1fded25eec4a6f0182f03b275b6e9e77dd104e3` |
| `ghcr.io/ucm-system/argus-web:0.10.1` | `sha256:5b835c57926cccb4c6d06a94dd737ca19a02c6deffa2d605c9c4ccf78b2acda1` |
| `ghcr.io/ucm-system/argus-mock-llm:0.10.1` | `sha256:3a23684e64b3368b06ae40fcf3ce73fa59b791864497be5e6e2892df5481ec18`（上游 GPT-Zero，`mock-llm-upstream.ref` 钉版，本版无变化） |

### Runner 镜像（与平台版本**两套号**，随 v0.10.1 tag 一次构建）

本版有两个 Runner 发了新镜像：`genet-deploy` 1.0.5 与 `genet-clean` 1.0.4（#227），
其余沿用各自 `runner.yaml.version`：

| Runner | `runner.yaml.version` | 镜像 ref（GHCR） | 本版变化 |
|---|---|---|---|
| `agentx` | 1.0.20 | `ghcr.io/ucm-system/argus-runner-agentx:1.0.20` | 无 |
| `aisbench-prefix` | 0.2.6 | `ghcr.io/ucm-system/argus-runner-aisbench-prefix:0.2.6` | 无 |
| `aisbench-sla` | 0.8.0 | `ghcr.io/ucm-system/argus-runner-aisbench-sla:0.8.0` | 无 |
| `endpoint-probe` | 1.0.5 | `ghcr.io/ucm-system/argus-runner-endpoint-probe:1.0.5` | 无 |
| `exist-deploy` | 1.0.4 | `ghcr.io/ucm-system/argus-runner-exist-deploy:1.0.4` | 无 |
| `genet-clean` | 1.0.4 | `ghcr.io/ucm-system/argus-runner-genet-clean:1.0.4` | 新版本 |
| `genet-deploy` | 1.0.5 | `ghcr.io/ucm-system/argus-runner-genet-deploy:1.0.5` | 新版本 |
| `mock-deploy` | 1.2.6 | `ghcr.io/ucm-system/argus-runner-mock-deploy:1.2.6` | 无 |

## 1. 服务 Pod 日志：根因修复 + 不再静默（#227）

**根因**：chart 的集群只读 Role（`<release>-view`）没有 `pods/log get`。服务 Pod 落在 Genet 的
命名空间，命名空间级 Role 管不到；采集器能列出 Pod 却打不开日志流，而旧版开流失败只静默重试，
界面表现为"日志文件尚未落盘"、日志里毫无线索。

- **授权**：chart 的 `<release>-view` ClusterRole 补 `pods/log` `get`（`rbac.clusterRead`，06 §4.4）。
  自建 RBAC 的部署需手动补同项授权。
- **采集器**：解析部署时用 SelfSubjectAccessReview 自检一次并打 WARN；每个容器的开流失败原文与
  起始时间写进 `pods.json`（`log_error` / `log_error_since`）；同一错误持续 30 秒补一条告警；
  以真实开流结果为准——补上权限后运行中的任务自动开始采集，"没有权限"的提示自动消失。
- **读取端**：`/deploy/logs` 的 `message` 说明真实原因（没有读取 Pod 日志的权限——带修复指引、
  日志流打不开——带 Kubernetes 原话、Task 已结束无法补采、只有采集标记没有可读内容、采集器还没跟上），
  新增 `collector_error` 字段；`pods[].containers[]` 列出采集器已发现但尚未落盘的容器。
- **前端**：不再按 Pod 角色拼出不存在的 `<pod>.main.log`；采集器错误显示为横幅；没有日志行时
  不再显示"最后更新"（空响应不算刷新）。

## 2. `GENET_API_KEY` 平台默认绑定（#227）

- 管理员登记同名凭据引用（`POST /admin/secrets`，`name=GENET_API_KEY`，位置在 Runner 命名空间）后，
  Task **不必再填 `secrets`**：提交时按环境变量名自动绑定，deploy 与配对的 clean 同时生效。
- `POST /tasks` 的 202 应答与 dry-run 应答带 `default_secrets`（被自动绑定的变量名）。
- 任务详情的 `secret_env[]` 以 `source: "platform"` 标记默认绑定项，且只回显引用名、不回显
  Secret 位置（07 §2.3 口径）；显式 `secrets` 始终优先。
- 提交期校验提前到位：注入的 deploy/clean 行与 precheck 行的必填凭据没有来源时直接 400
  `SECRET_REQUIRED`（附登记方法），不再等到 runner 运行才失败；登记项位于其它命名空间时一并说明。

## 3. Runner 镜像部署侧改写 + CI/发版口径简化（#227）

- **内网换仓库不再 fork `runner.yaml`**：新增部署侧改写（不参与 Runner 内容指纹，
  `RUNNER_VERSION_PINNED` 口径不变）——values `runners.imagePrefixMap`（整批换仓库前缀，
  最长前缀优先）与 `runners.imageOverrides`（按 Runner 名整体指定）；
  对应环境变量 `AG_RUNNER_IMAGE_PREFIX_MAP` / `AG_RUNNER_IMAGE_OVERRIDES`。
- **runner.yml 简化**：只发布 `:<runner.yaml.version>` 一个 tag；去掉 `:sha-<12>` 内容 tag、
  CI 侧版本钉死闸（基础镜像漂移曾让内容未变的重建永远过不了闸、卡死发版——2026-12-04 实例）
  与"回传镜像信息"摘要。同 `name@version` 的内容一致性仍由注册表在 argusd 启动时把关。
- **release.yml**：发版镜像清单里的 Runner 镜像逐一**验证存在**并带 index digest——
  Runner 版本没发出来会直接卡住发版，而不是让清单里躺着拉不到的镜像。

## 4. Web：Runner 输入默认视图改为原始 JSONL（#227）

- 提交页的输入编辑器默认显示原始 JSONL（展开弹窗一致）；结构化表格变为可选切换，
  切换仍有解析护栏（非法原文拒绝切入）。提交契约不变（D-88 修订）。

## 5. Runner：genet-deploy 1.0.5 / genet-clean 1.0.4（#227）

- **取消即退**：runner 作为容器 PID1 装 TERM/INT trap，轮询/验证循环的睡眠可被信号打断——
  Job 被删除（取消）时立即退出，不再挂满 gracePeriod。
- **日志修正**：`curl rc=0`——`genet_request` 在命令替换子 shell 里执行，退出码写父级变量传不出来，
  连接失败也标 rc=0；改为经文件回传，两个 runner 同修。
- `AG_DEPLOY_TIMEOUT` 的声明描述修正：超窗写 `DEPLOY_BLOCKED(reason=timeout)`
  （原文误写 `DEPLOY_FAILED`）。

## 升级注意

1. **chart 版本 0.10.0 → 0.10.1**。`values.yaml` 中 server 与 mockLlm 的 `tag` 跟随 0.10.1；
   `digest` 字段已置空——values 按 tag 部署（2026-12-05 起发版不再回填 digest）。要钉 digest
   的部署，从本版 GitHub Release 的镜像清单取 index digest 填 `image.digest`（digest 优先于 tag）。
2. **RBAC（本次升级的关键）**：用 `helm upgrade` 让 chart 重建 `<release>-view` ClusterRole
   （已含 `pods/log get`）。自建 RBAC / 手工 apply 过 ClusterRole 的部署，请手动补：
   `pods` `log` 子资源的 `get`。缺了它服务 Pod 日志不会被采集（argusd 启动后与采集过程中都会
   打 WARN，部署页的空态会说明原因）。授权后运行中的任务自动开始采集，无需重启。
3. **凭据**：登记同名凭据引用后用户提交不再需要 `secrets`：
   `POST /api/v1/admin/secrets {"name":"GENET_API_KEY","namespace":"<Runner 命名空间>","secret_name":"...","key":"..."}`。
   已有显式 `secrets` 写法的 Task 不受影响。登记项必须位于 Runner 命名空间（Secret 只能同命名空间引用）。
4. **Runner 镜像**：需要拉取 `genet-deploy` 1.0.5 与 `genet-clean` 1.0.4 两个新镜像。
5. **内网镜像仓库**：拉不到 ghcr.io 时在 values 配 `runners.imagePrefixMap` /
   `runners.imageOverrides`，**不要 fork `runner.yaml`**（改 yaml 会改变内容指纹，
   同版本被 `RUNNER_VERSION_PINNED` 拒掉）。
6. **CI/发版口径变化**：Runner 镜像只发布 `:<runner.yaml.version>` 一个 tag；升级脚本里若有
   按 `:sha-<12>` 引用 Runner 镜像的部署清单，请改为版本 tag 或 values `imageOverrides` 钉 digest。
7. **API 追加字段**（向后兼容）：`POST /tasks` 202 与 dry-run 应答的 `default_secrets`；
   任务详情 `secret_env[].source`；`/deploy/logs` 的 `collector_error`、
   `pods[].containers[].log_error` / `log_error_since`。
