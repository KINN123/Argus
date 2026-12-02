# Argus v0.6.0

这一版的主题是**部署 POD 日志采集落地**（#190 / #191）：collector 以「一 Pod 一文件、
测试期间持续追加」把 Genet 渲染的服务 Pod 日志落进产物目录（重启/终止/停止标记、
`/dev/shm` 保留点与集群级只读 RBAC），读取端 `/deploy/logs` 修掉「把 runner 自身
日志当 Pod」的误判；同期 **runner 资源模型加 `resources.shm`**（全 runner 8Gi、
AgentX 32Gi/16Gi）、**genet-deploy 解析 roles 模板脚本体**（`AG_MODEL_PATH` /
`AG_SERVED_MODEL_NAME`，genet-deploy → 1.0.4）、Web 四项体验（日志面板展开、
result.json 终端黑底、部署描述原文走文件查看器、切 Pod 不闪），以及常驻 mock
换代 GPT-Zero（D-85，#188/#189）。

## 镜像（linux/amd64 + linux/arm64，全部原生构建、无 QEMU）

平台镜像：

| 镜像 | index digest |
|---|---|
| `ghcr.io/ucm-system/argus-server:0.6.0` | `sha256:fe6d76ea454417f816a1f5366f783bdccb1e384fac4c2cc97b7a878c29fb2fc1` |
| `ghcr.io/ucm-system/argus-web:0.6.0` | `sha256:1f9dc50bcecb22e5632c1c9c35a8ead1364cb3a5b45a323b6b75bda3082a1e40` |
| `ghcr.io/ucm-system/argus-mock-llm:0.6.0` | `sha256:ff0176cc38369c929de93c78ef7020f6d336146fd581ecfd4333aff5a14f3471`（上游 GPT-Zero `v4.0.1`，`mock-llm-upstream.ref` 钉版） |

### Runner 镜像（与平台版本**两套号**，#158）

tag = 各目录 `runner.yaml.version`，由 runner workflow 独立发布。本版全部 runner
声明 `resources.shm`（AgentX 另加码内存），**版本全线 bump**（内容 sha 钉死规则）：

| Runner | `runner.yaml.version` | 镜像 tag（GHCR） | 资源变化 |
|---|---|---|---|
| `agentx` | 1.0.19 | `argus-runner-agentx:1.0.19` | memory 8Gi → **32Gi**，shm **16Gi** |
| `aisbench-prefix` | 0.2.3 | `argus-runner-aisbench-prefix:0.2.3` | + shm 8Gi |
| `aisbench-sla` | 0.6.2 | `argus-runner-aisbench-sla:0.6.2` | + shm 8Gi |
| `endpoint-probe` | 1.0.5 | `argus-runner-endpoint-probe:1.0.5` | + shm 8Gi |
| `exist-deploy` | 1.0.4 | `argus-runner-exist-deploy:1.0.4` | + shm 8Gi |
| `genet-clean` | 1.0.3 | `argus-runner-genet-clean:1.0.3` | + shm 8Gi |
| `genet-deploy` | 1.0.4 | `argus-runner-genet-deploy:1.0.4` | + shm 8Gi，roles 模板解析 |
| `mock-deploy` | 1.2.6 | `argus-runner-mock-deploy:1.2.6` | 独立镜像（D-85，#189），+ shm 8Gi |

## 1. 部署 POD 日志采集（#190，collector M1）

- 发现：deploy-state.json 的 `label_selector`（兜底 `app.kubernetes.io/instance`），
  每 30s LIST 重发现；一 Pod 一文件 `attempts/<n>/runners/<deploy_seq>/logs/<pod>.log`
  （多容器 `<pod>.<container>.log`），follow + timestamps 持续追加。
- 标记：容器重启续写同文件并插 `container restarted`；流断写 gap（宁标缺口不伪造）；
  Pod 消失写 terminated；clean 完成或 Task 终态写 collection stopped（§7.2/§8.6）。
- `pods.json` 每 30s 原子写；单文件 200MiB 滚段（`AG_LOG_SEGMENT_MAX_BYTES`）。
- 读取端修复：`GET /tasks/{id}/deploy/logs` 的 `available_pods` 不再把 runner 的
  `deploy.log/stdout.log` 当 Pod（issue 现象修复）；`deployLogPods` 的 ready/restarts
  从 pods.json 取事实。
- RBAC：新增集群级只读 `argus-deploy-pod-view`（pods get/list + pods/log get，
  无 watch/exec）——**升级必须重新 apply `deploy/k8s/rbac.yaml`**。

## 2. `resources.shm`（runner 资源模型）

`resources.shm`（可选 K8s quantity）→ memory-backed emptyDir 挂 `/dev/shm`
（docker `--shm-size` 语义）。**是卷不是算力**：不进 requests/limits；不声明 =
K8s 默认 64Mi。`/dev/shm` 同时进平台保留挂载点集合（runner 自声明冲突挂载 → 提交期 400）。

## 3. genet-deploy 解析 roles 模板（→ 1.0.4）

新版 unified-cache-stack 把模型路径/服务名藏在 `roles[].files` 脚本体里。runner 在
顶层键缺省时做 best-effort 提取（解析失败不影响部署）：`MODEL_PATH=` 赋值 →
`vllm serve` 首参回退（`$MODEL_PATH` 引用用赋值解析）→ `AG_MODEL_PATH`；
`--served-model-name` 优先于 Genet 的 release 名兜底 → `AG_SERVED_MODEL_NAME`。

## 4. Web 体验

- runner 日志与 Deploy 日志面板新增「展开/收起」（展开后 `min-h-[70vh]`）。
- `result.json` 的 JSON 树统一终端黑底（与文本类产物一致，可折叠交互保留）。
- 「部署描述原文」改为文件查看器链接（与「输入原文」同形态，读落档 `params.yaml`）。
- Deploy 日志切 Pod 页签不再闪（stale-while-revalidate：旧内容降透明度过渡）。

## 5. 常驻 mock 换代 GPT-Zero（D-85，#188/#189）

平台常驻 mock 换 GPT-Zero 上游直链（`mock-llm-upstream.ref` = `v4.0.1`），
`mock-llm:18080` 契约收窄、模型名解耦；mock-deploy 预填 `AG_MODEL_PATH` 并恢复
独立镜像独立版本线（D-80「同镜像」约束解除）。

## 升级注意

- **RBAC 必须重新 apply**：`kubectl apply -f deploy/k8s/rbac.yaml`（新增
  `argus-deploy-pod-view`）——不 apply 则 collector 列服务 namespace 的 Pod 被
  拒（实测 `pods is forbidden`），`/deploy/logs` 无数据。
- **Runner 版本对照表**（上方）——内容 sha 钉死：从 #189 的存量环境升级时
  `exist-deploy` 必须 1.0.3 → **1.0.4**、`mock-deploy` 1.2.5 → **1.2.6**
  （1.0.3/1.2.5 的 sha 已被存量注册表占用，同版本不同内容启动即拒，实测）。
- **collector 无独立进程**：controller 内嵌（`internal/logcollect`）；§7.3 的
  Lease 选主/多副本续采（M2）未包含。
- **API 变更**：`ResourceRequest.shm`（新增，兼容）；`/deploy/logs` 的
  `available_pods` 内容修正（同一端点语义变准确）；无移除。
- **digest 窗口**：tag 推送 → digest 回填 PR 合入之间，values.yaml 的 digest 仍指
  v0.5.0 镜像——该窗口内勿用生产 values 部署（`_helpers.tpl` digest 优先）。
