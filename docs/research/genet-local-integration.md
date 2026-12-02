# Genet × Argus 本地联调实录（2026-12-02）

> 环境：kind 集群 `kind-argus`（节点容器 4d22h 前重建），真 Genet（`.data/genet` 源码本地构建）
> + 假 ChartMuseum（静态 nginx）+ Argus（argusd in-cluster）。
> 本文回答三个问题：① Genet 怎么基于 Helm 部署、能不能自己接一个；② 对外接口的入参/返回值；
> ③ Argus genet-deploy 对接完善度（POD 信息 / POD 日志 / 就绪后继续跑）。
> 事实基线沿用 `docs/research/genet-lifecycle.md`（R-G 引用），本文只记**本轮实测**与**新发现**。

---

## 一句话结论

1. **Genet = 「固定 chart + values 深合并」的 Helm 异步封装**：一次部署 = 一次 Helm release，
   chart 名/版本由服务端配置钉死（`helm.ucPackages.stack.chart`），调用方只能给
   `releaseName + values(+templatePath) + image/modelPath/set`；202 受理后后台跑
   `helm upgrade --install`。**能自己接**：本轮把真 Genet 从源码构建并装进 kind，用
   「冒充 chart」（mock-llm 改名 `unified-cache-stack@0.0.1`）让它装我们的服务，全链路实测通过。
2. **接口实测形状**见 §3——入参最小集 `{releaseName, noWait:true, values}`，返回 `202 + HelmReleaseDTO
   (status=pending-install)`；主轮询 `GET /releases/{name}` 一次拿齐
   `status / callInfo.endpoint / pods[]`。
3. **对接基本完善，但 POD 日志是硬缺口**：部署→就绪→继续跑（precheck/test）→终态卸载全链路 ✅；
   POD 信息 ✅（Genet `pods[]` → deploy-state.json → `/deploy` API，旧缺口已修）；
   **POD 日志 ❌**——设计（execution §7.2）与读取端（`GET /deploy/logs`）都在，
   唯独**采集器（writer）没实现**（`PodLogSource.ListPods/StreamLogs` 全仓 0 调用方，
   argusd 启动即告警 `collector 角色在 MVP 未实现`），当前 `deploy/logs` 会把 runner 自己的
   `deploy.log/stdout.log` 误当成 Pod 日志返回（409 pod_ambiguous，available_pods=["deploy","stdout"]）。

---

## 1. 本地环境实录（本轮重部署，含与 README 的差异）

旧集群上的 Genet 随集群重建消失（`genet`/`genet-open-api`/`argus-svc` ns 均不存在）。
本轮按 `deploy/genet-local/README.md` 重装，**遇到 4 个新差异**，都已有解法：

| # | 差异 | 解法 |
|---|---|---|
| 1 | kubeconfig 丢失 `kind-argus` 上下文（容器还在跑） | `docker exec argus-control-plane cat /etc/kubernetes/admin.conf`，把 server 改写成宿主映射端口（`docker port` 查 6443→127.0.0.1:xxxxx），merge 进 `~/.kube/config` 并 `kubectl config rename-context kubernetes-admin@argus kind-argus` |
| 2 | github.com 不通（cert-manager.yaml 拉不到） | cert-manager 走 helm：`helm repo add jetstack https://charts.jetstack.io`（可达），镜像 quay.io 可达；`helm install cert-manager jetstack/cert-manager --version v1.16.3 --set crds.enabled=true` |
| 3 | `kind load docker-image` 报 `permission denied ... dockerDesktopLinuxEngine`（沙箱限制 kind.exe 连 docker pipe） | `docker save -o xx.tar` + `cmd /c "docker exec -i argus-control-plane ctr --namespace=k8s.io images import - < xx.tar"`（注意：`docker cp` 在本环境静默失败，rc=0 但文件不落地，别用它） |
| 4 | helm 写 `%APPDATA%\helm` 间歇性 Access denied | 全程加全局 flag：`helm --repository-config <dir>\repositories.yaml --repository-cache <dir>` |

其余步骤与 README 一致：cert-manager → `genet-backend:dev`（`deploy/genet-local/backend.Dockerfile`，
构建约 8 分钟，goproxy.cn 可达）→ ns `genet`+`genet-open-api` → `helm install genet
.data/genet/helm/genet -n genet -f deploy/genet-local/values-min.yaml` → `build-chartrepo.ps1`
→ 种 `genet-openapi-keys` 空 Secret → `POST /api/admin/apikeys?user=dev-user` 建 key
（绑定 ns=`argus-svc`，scope=write，poolType=exclusive；exclusive 池本地无节点只产生
observe 级告警，不拦截）→ `argus-genet` Secret（ns argus）→ argus-config 的
`AG_GENET_BASE_URL=http://genet-backend.genet.svc:8080` → rollout restart argusd。

**E2E 提交新要求（本轮实测，openapi.yaml 尚未跟上）**：`deploy` 块必须显式
`runner: genet-deploy` + `version: 1.0.2`（在-cluster 注册表的名字/版本），只有 `provider` 会
400 `deploy.runner 与 deploy.version 必填`。**且必须带 Task 级 secrets**，否则 deploy/clean
runner 直接退出码 2 `缺少 GENET_API_KEY`：

```yaml
task:
  name: genet-local-e2e
  deploy:
    runner: genet-deploy
    version: 1.0.2
    input: |
      replicaCount: 1
      image:
        repository: ghcr.io/ucm-system/argus-mock-llm
        tag: kind-local
  precheck: auto
  runners: []          # 平台注入 deploy(1) → precheck(2) → clean(3)
  secrets:
    GENET_API_KEY: argus-genet/api-key   # ns argus 的 Secret，ref 形态 <name>/<key>
```

---

## 2. 问题①：Helm 部署机制（实测确认）

- **固定 chart**：`POST /api/open/helm/uc-packages/stack/releases` 请求体没有 chart 字段，
  chart=`charts/unified-cache-stack@0.0.1` 全部来自 Genet 配置（响应里回显）。装"自己的服务"
  唯一正路 = 假 ChartMuseum 上放改名冒充件（`make-chartrepo.ps1`），本轮再次验证。
- **异步**：202 响应体 `status` 恒 `pending-install`；本轮实测 POST→ready 仅 ~2s（本地单节点）。
- **values 深合并**：只给 `replicaCount: 1` 时响应 `values` 回显 chart 全量默认值+覆盖项；
  `image.repository/tag` 覆盖生效（Pod 用了覆盖镜像）。
- **namespace**：请求体不可传；Genet 按 API Key 绑定值自建 ns 并打身份标签
  （`genet.io/managed=true`、`genet.io/subject-id=<key id>`，实测 `argus-svc`）。
- **endpoint 发现**（问题①的"能不能接"关键）：Service 命名规则 5 分支兜底有效——
  `<release>-unified-cache-stack`（标准 Helm 命名）即被选中，`endpoint.status=ready`，
  `url=http://<svc>.<ns>.svc.cluster.local:18080`。**不要求** router/pod0/engine 等特定后缀。
- **同名幂等**：重复 POST → 400 `already has protected metadata; install cannot replace an
  existing release`（runner 的 GET-first 逻辑因此成立）。
- **卸载**：`DELETE ?keepHistory=false` 200 `{"message":"Helm release 已卸载"}`；
  GET 随后 404。⚠️ 竞态实锤：DELETE 200 后立刻查 `/pods` 仍返回 1 个 Pod（终止中），
  ~10s 后才变 0——genet-clean 的"双确认循环"正是为此设计，E2E 里工作正常。

## 3. 问题②：接口入参/返回值（实测形状）

**拉起** `POST /api/open/helm/uc-packages/{stack|pd}/releases`，Bearer 鉴权：

```jsonc
// 入参（最小集；values/templatePath/templateId 不能全空，否则 400）
{ "releaseName": "arg-smoke-001",      // ^[a-z][a-z0-9-]{0,52}$，调用方自造（幂等键）
  "noWait": true,                      // 恒真：排队期不能让 helm --wait 超时误判 failed
  "timeoutSec": 300,
  "values": "replicaCount: 1\nimage:\n  repository: ...\n  tag: ...\n" }
// 返回 202：
{ "name":"arg-smoke-001", "requestedName":"arg-smoke-001", "namespace":"argus-svc",
  "packageType":"stack", "chart":"charts/unified-cache-stack", "chartVersion":"0.0.1",
  "revision":0, "status":"pending-install", "updatedAt":"0001-01-01T00:00:00Z" }
```

**主轮询** `GET /api/open/helm/releases/{name}`（200）：

```jsonc
{ "name": "...", "namespace": "argus-svc", "packageType": "stack",
  "chart": "...", "chartVersion": "0.0.1", "chartDigest": "sha256:...",
  "revision": 1,
  "status": "deployed",                       // helm 轴
  "updatedAt": "2026-12-02T14:38:09.711+08:00",
  "description": "Install complete",
  "values": "<合并后的最终 values 全文>",       // 排障/复现用
  "manifest": "<渲染后的 K8s YAML>",
  "callInfo": {                               // endpoint 轴
    "endpoint": { "status": "ready",          // pending | ready | blocked
      "source": "cluster", "url": "http://arg-smoke-001-unified-cache-stack.argus-svc.svc.cluster.local:18080",
      "host": "...", "port": 18080, "curlExample": "...", "portForwardCommand": "..." },
    "serviceName": "arg-smoke-001-unified-cache-stack", "namespace": "argus-svc",
    "port": 18080, "clusterURL": "<同 url>", "model": "arg-smoke-001" },
  "pods": [ { "name": "...-6df8fb4794-7mjjt", "namespace": "argus-svc",
    "phase": "Running", "status": "Running", "ready": true,
    "nodeName": "argus-control-plane", "podIP": "10.244.0.41", "hostIP": "172.18.0.5",
    "container": "mock-llm", "image": "ghcr.io/ucm-system/argus-mock-llm:kind-local",
    "createdAt": "...", "labels": {...} } ] }
```

其余实测端点：`GET /releases/{name}/pods` → `{"items":[<上同 pod 形状>]}`；
`GET /releases?light=true` → `{"items":[...]}`；`DELETE /releases/{name}` → 200/404（幂等判据）；
`GET /operation-history?pageSize=` → 异步 install/uninstall 审计（含 admission observe 告警）。
完整接口表与状态机见 `genet-lifecycle.md`，本轮无契约漂移。

## 4. 问题③：genet-deploy 对接完善度

### 4.1 全链路 E2E（Task `t-20261202-SS89`，总耗时 9s）

| seq | runner | 结果 | 证据 |
|---|---|---|---|
| 1 | genet-deploy 1.0.2 | ✅ exit 0 | GET 404 → POST 202 → 轮询 2s → `deployed + endpoint ready` → exports 四件套；deploy-state.json 归档 `attempts/1/deploy-state.json` |
| 2 | endpoint-probe 1.0.4 | ✅ exit 0 | 消费 `AG_SERVED_URL/AG_SERVED_MODEL_NAME`，`/chat/completions` 首包通过——**"就绪后继续往下运行"成立** |
| 3 | genet-clean 1.0.2 | ✅ exit 0 | `AG_DEPLOY_REF=argus-svc/arg-d462ff0e0af5` → DELETE → 双确认（GET 404 + pods==[]）→ Genet 侧复查 404 |

Task 详情里 `deploy` 投影：`phase=ready, genet_status=deployed, release_name, namespace,
label_selector, spec_digest, queue{position:null}, waited_seconds=2`；
`endpoint{url, key, source=genet-deploy, deploy_ref, model_name}` 落库。

> 历史阻塞复核：README「已知阻塞 #1 真 Genet 终态卸载没接上」——本轮 genet-clean 在管道里
> 正常执行并删干净，**已不成立**（当时应是 clean runner 尚未并入管道的版本）。

### 4.2 POD 信息 ✅（两级都有）

1. **Genet 侧**：`GET /releases/{name}` 与 `/releases/{name}/pods` 返回全部 Pod
   （name/phase/ready/nodeName/podIP/hostIP/container/image/labels）。
2. **Argus 侧**：runner 每轮把 `pods[]` 写进 deploy-state.json；`GET /tasks/{id}/deploy` 从
   归档副本读出 `pods[{name,node,ready,restarts,role}]`。`.data/issue-deploy-pods.md` 记录的
   "pods 恒空"缺口在当前代码已修（`api/deploy.go` 读 `readDeployStatePods`）。

### 4.3 POD 日志 ❌（唯一硬缺口，设计/读取端齐、写入端缺）

- **设计**：execution.md §7.2——平台 collector 用 deploy-state 的 `label_selector` 发现 Pod，
  一 Pod 一文件写到 deploy runner 产物目录 `runners/<deploy_seq>/logs/<pod>.log`，测试期间
  持续追加、重启/gap 标记、200MiB 分段、pods.json；clean 完成或 Task 终态才停。
- **实现**：`ports.PodLogSource`（`executor.ListPods/StreamLogs`，含 follow/previous）已实现
  并过编译期断言，但**全仓 0 调用方**；argusd 启动即
  `Warn: collector 角色在 MVP 未实现（日志采集由 executor/logcollect 负责）`——
  而 `executor/logcollect` 包不存在。读取端 `GET /tasks/{id}/deploy/logs` 与 bundle
  `logs/deploy/<pod>.log` 都会因"盘上无文件"而永远拿不到 Pod 日志。
- **实测的连带 bug**：`listDeployPods` 把 runner 产物 `logs/` 目录下**任何** `.log` 都当 Pod
  日志——返回 `409 pod_ambiguous, available_pods=["deploy","stdout"]`；`?pod=deploy` 会把
  **runner 自己的 deploy.log**当 Pod 日志返回。collector 落地时应过滤这两类平台/runner 自身文件
  （或约定 Pod 日志文件名必须含 Pod 名）。
- **发现依据本轮补齐**：runner 写的 `label_selector=helm-release-name=<release>` 要成立，
  被测 chart 必须真的打这个标签——Genet 原生 chart 有，我们的 mock chart 原本没有
  （只有 `app.kubernetes.io/instance=<release>`）。已给 `deploy/charts/mock-llm` 补上
  （`templates/deployment.yaml` Pod 模板 labels + `_helpers.tpl` 元数据 labels，**不进 selector**），
  重新冒充打包后实测：`kubectl -n argus-svc logs -l helm-release-name=arg-demo-logs3` 正常取到日志。
  collector 实现时建议 selector 兜底链：`helm-release-name` → `app.kubernetes.io/instance`。

**"持续打印对应 POD 日志？"的答案**：设计调研时（2026-12-02 上午）不能——采集循环没实现；就绪→precheck/test 期间
Pod 日志只会留在集群里（`kubectl logs` 可取，Pod 回收即失）。
**同日已按 issue #190 实现 M1 并在本地集群实测通过**（`server/internal/logcollect` +
orchestrator 接线 + RBAC `argus-deploy-pod-view`）：
E2E `t-20261202-KS68` 全链路验证——deploy ready 后 `<pod>.log` 持续追加（含 precheck 探活的 503→200 全程），
`pods.json` 带段区间，clean 完成后文件尾落 `--- [collection stopped: clean finished at …] ---`，
`GET /deploy/logs` 返回真 POD 日志（409 误判消失，pods[] 与 `/deploy` 一致），bundle 含 `logs/deploy/<pod>.log`。
落地路径（已实现）：selector 兜底链 `helm-release-name=<release>` → `app.kubernetes.io/instance=<release>`；
集群级只读 RBAC（pods get/list + pods/log get，不给 watch/exec）。

## 5. 环境交接（当前状态）

- 真 Genet 在跑：ns `genet`（backend + chartrepo），ns `genet-open-api`（keys Secret），
  服务落地 ns `argus-svc`（空，Genet 首次用时自建）。
- argusd 已切真 Genet：`AG_GENET_BASE_URL=http://genet-backend.genet.svc:8080`，
  `argus-genet` Secret（key `gk_64bc83f6...`，id `ak_1796193398764306478_0520ca9ec0e2`）。
- 宿主 port-forward（会话存活期内有效）：`18083 → genet-backend:8080`、`18090 → argus:8080`。
- 本轮 E2E 任务：`t-20261202-E85M`（首跑，缺 secrets 失败——保留作反面教材）、
  `t-20261202-SS89`（全绿）。
- mock chart 的 `helm-release-name` 标签修复已进 `deploy/charts/mock-llm`；冒充件在
  `.data/packages/unified-cache-stack`（不入库），刷新命令
  `pwsh deploy/genet-local/make-chartrepo.ps1 -RepoRoot <仓库根>`。
- 提醒：`make-chartrepo.ps1` 会重启 genet-backend——port-forward 会断，重连后再调 API。
