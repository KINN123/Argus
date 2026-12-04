# Argus · 本地 kind 环境运行手册

> 从裸机到一次 Task 跑完的操作手册 + 真踩过的坑。每条都实跑验证过，不凭记忆写。
> **2026-12-02 按 v2 口径整体重写**（原 TestPlane v1 手册的集群/对象/键名全部过时）：
> kind 集群 `argus`、namespace `argus`、Deployment `argusd`、环境变量 `AG_*`
> （`server/internal/config/config.go`：v2 更名一次切换，不保留兼容）、术语 Task / runner。
>
> 分工：[`deploy/README.md`](../../deploy/README.md) 记环境事实与一次性搭建；
> [`skills/argus-local-dev/SKILL.md`](../../skills/argus-local-dev/SKILL.md) 记日常速查；
> 本文只记**操作动作 + 坑 + 判据**（为什么是坑）。验收结论见
> [`scripts/e2e/acceptance-matrix.md`](../../scripts/e2e/acceptance-matrix.md)。

---

## 0 标准重灌动线（改了 server/ 代码后唯一正确的顺序）

五步，顺序不能换：**先建镜像 → 再灌进节点 → 再 apply 清单 → 再拉起副本 → 最后看健康**。
`kind` 的节点看不到宿主的 docker 镜像库，所以"灌"这一步永远不能省。

```powershell
# 1 构建。Kustomize 的 Deployment/Migrate Job 引用 argus-server:dev，不是 Helm 的 kind-local。
pwsh deploy/docker/build-push.ps1 -Component server -Tag dev

# 2 重打成清单的完整引用并导入节点；load-image 走 docker save → ctr import。
docker tag ghcr.io/ucm-system/argus-server:dev argus-server:dev
pwsh -NoProfile -File deploy/kind/load-image.ps1 -Image argus-server:dev

# 3 应用清单（基础设施 + 控制面；只想要基础设施用 -k deploy/k8s）
kubectl --context kind-argus apply -k deploy/overlays/with-control-plane

# 4 确保副本是 1，并重启以使用同名 tag 的新镜像层
kubectl --context kind-argus -n argus scale deploy/argusd --replicas=1
kubectl --context kind-argus -n argus rollout restart deploy/argusd

# 5 看健康（三条都要过）
kubectl --context kind-argus -n argus rollout status deploy/argusd --timeout=180s
kubectl --context kind-argus -n argus exec deploy/argusd -- wget -qO- http://127.0.0.1:8080/healthz
kubectl --context kind-argus -n argus exec deploy/argusd -- wget -qO- http://127.0.0.1:8080/readyz
```

**判据**（四条全中才算重灌成功）：

1. `get pods` → `argusd-xxxx 1/1 Running`；
2. `logs deploy/argusd` 里有 `orchestrator: scheduler started (ns=argus, ...)`；
3. `/healthz` 与 `/readyz` 都返回 `ok`（`readyz` 含 DB ping + 存储可写 + 迁移版本）；
4. 节点里镜像是最新的：`docker exec argus-control-plane crictl images | Select-String argus-server`，
   且**运行中的 Pod 用的就是它**：

   ```powershell
   kubectl --context kind-argus -n argus get pod -l app.kubernetes.io/name=argusd `
     -o jsonpath='{.items[0].status.containerStatuses[0].imageID}{"\n"}'
   docker images argus-server:dev --format '{{.ID}}{{"\n"}}'
   # 两个 digest 要一致；不一致 = Pod 还跑着旧镜像（这就是"改了代码但功能没变"的头号原因）
   ```

> 第 4 步不能漏。`kubectl apply`/`rollout` 只保证"新 Pod 用新镜像"，但若之前有人把副本缩到 0，
> apply 一个 `replicas:1` 的 Deployment 也会拉起来——两条路径都要确认**只有一个** controller，
> 否则两个 controller 同时 dispatch，Job 会被建两遍。

**要用不可变引用（digest）时**：本地 `argus-server:dev` 是可变标签，不能凭它回答“回滚到底跑了哪份代码”（W-8）。
验收/预发应使用已发布镜像的 index digest（release job summary 或 `docker buildx imagetools inspect` 获取），
overlay [`deploy/overlays/digest`](../../deploy/overlays/digest/kustomization.yaml) 用于替换清单引用。
本地未推送的 `argus-server:dev` 没有可假设的 registry RepoDigest，不要用空的 `.RepoDigests` 拼部署命令。

跑迁移（表结构变了才需要；正常启动不迁移）：

```powershell
kubectl --context kind-argus apply -f deploy/components/control-plane/migrate-job.yaml
kubectl --context kind-argus -n argus wait --for=condition=complete job/argusd-migrate --timeout=180s
kubectl --context kind-argus -n argus logs job/argusd-migrate    # 期望 schema_version=N
kubectl --context kind-argus -n argus delete job argusd-migrate
```

---

## 0.1 日常起停（一台机器上反复做的事）

```powershell
# 起（Docker Desktop 先起来）
docker start argus-pg                            # PG 容器；--restart unless-stopped，通常不用管
& .\.tools\kind.exe get clusters                 # argus 在不在
kubectl --context kind-argus get nodes           # Ready 才算起

# 停
& .\.tools\kind.exe stop cluster  --name argus   # 保留数据，可 start 回来
& .\.tools\kind.exe start cluster --name argus

# 彻底重建（存储挂载变更后必须重建）
#   kind 配置是**模板 + 渲染**：deploy/kind/argus.yaml 里有 __STORAGE_HOST_PATH__ 占位符，
#   先渲染出 .data\kind-argus.yaml，再用它建集群（详见 deploy/README.md）
& .\.tools\kind.exe delete cluster --name argus
pwsh deploy\kind\render.ps1                       # 可选 -StoragePath D:\data\argus-storage
& .\.tools\kind.exe create cluster --config .data\kind-argus.yaml --wait 180s
kubectl --context kind-argus apply -k deploy/k8s
# 重建后镜像要重新灌（节点没了，containerd 里的镜像也一起没了）
```

**判据**：`get nodes` 的 `STATUS=Ready`；`docker exec argus-pg pg_isready -U argus -d argus` 打出 `accepting connections`。

---

## 1 坑：kind 节点里的时区 / apt / yum

| 现象 | 原因 | 处理 |
|---|---|---|
| 节点里 `date` 是 UTC，日志时间戳差 8 小时 | `kindest/node` 是 Debian，默认容器时区 UTC | **不要**靠节点时区：平台的时间戳取 apiserver / DB（06 §7.1），Pod 里要本地时区就 `TZ=Asia/Shanghai` + 镜像自带 tzdata（我们的镜像都装了） |
| 想在节点里 `apt-get install` 调试工具 | `kindest/node` 里没有 apt（被裁掉），`kubectl exec` 进节点更不该装东西 | 用 `kubectl run --rm -it --image=alpine:3.20 --restart=Never ...` 起临时 Pod；节点侧只剩 `crictl`、`ctr` |
| `docker exec argus-control-plane apt-get ...` 报 command not found | 同上 | 同上；真要动节点就换镜像重建，别在节点里打补丁（不可复现） |

---

## 2 坑：hostPath / PVC 权限

| 现象 | 原因 | 处理 |
|---|---|---|
| PVC `Pending`，`describe pvc` 看不到 provision | PV 与 PVC 的 `storageClassName` 不一致 | 两侧都写 `storageClassName: ""`，PV 再用 `claimRef` 预绑到 `argus/argus-storage` |
| Pod `Permission denied` 写 `/storage-root` | Pod UID 与宿主目录属主不一致 | Pod 必须 `runAsUser: 10001` + `fsGroup: 10001`（`/storage-root` 属主 10001:10001，06 §3.2）；`storage-smoke-job.yaml` 是可照抄的模板 |
| `chown` 在容器里失败 / 静默无效 | Docker Desktop 的 Windows 绑定挂载是 drvfs，属主/权限语义不完整 | chown 只当优化；靠 `fsGroup` + 目录预创建 + Runner 自己 `mkdir -p` 兜底。实际观测：drvfs 上目录是 `0777 root:root`，任何 UID 都能写 |
| 节点里 `/storage-root` 是空的 | `extraMounts` 只在 `kind create` 时生效 | 改 `deploy/kind/argus.yaml` 后必须 `kind delete cluster` + 重建 |
| 重建集群后产物不见了 | 宿主目录其实还在，是 PVC/PV 没了 | 数据在 `<仓库根>\.data\storage`；`apply -k` 重建 PVC（PV `Retain`，重绑同一路径即可） |
| Windows 路径写成反斜杠 | kind 的 `hostPath` 走 docker `-v`，反斜杠会被当转义 | 用正斜杠：`<仓库根>/.data/storage`，不要写死某台机器的盘符或克隆位置 |

---

## 3 坑：PSA restricted 拦 Pod

**现象**：`Error creating: pods "..." is forbidden: violates PodSecurity "restricted:latest": ...`

namespace `argus` 打了 `pod-security.kubernetes.io/enforce: restricted`（06 §2），任何 Pod 都要满足：

```yaml
spec:
  securityContext:            # Pod 级
    runAsNonRoot: true
    runAsUser: 10001          # 控制面与 Runner 都是 10001
    runAsGroup: 10001
    fsGroup: 10001
    seccompProfile: { type: RuntimeDefault }
  containers:
    - securityContext:        # 容器级
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities: { drop: ["ALL"] }
      volumeMounts:
        - { name: tmp, mountPath: /tmp }   # 只读根必须有可写的 /tmp + HOME=/tmp
```

**别做的事**：为了迁就 dev 去把 namespace 的 PSA 降成 `baseline`/`privileged`。降了以后 Runner Job 在 prod 会被同一档拦下，问题只是延后暴露。临时调试可以用 `kubectl run --overrides` 或另起一个 namespace。

---

## 3.1 ConfigMap 必填项（缺了集群内跑不起来）

`deploy/k8s/configmap.yaml`（`argus-config`）里这几行**不是可选优化**，删了就会有功能直接不可用。
键名以代码实际读取的为准（`server/internal/config/config.go` 是唯一事实源，v2 统一 `AG_` 前缀）。

| 键 | 值（dev） | 缺了会怎样 |
|---|---|---|
| `AG_STORAGE_ROOT` | `/storage-root` | 控制面写不了产物（readyz 会报"存储不可写"） |
| `AG_STORAGE_PVC` | `argus-storage` | Runner Job 产物挂载落不到 PVC（渲染缺省也取 `argus-storage`，D-41，但显式写出来才看得见"部署值"） |
| `AG_RUNNERS_DIR` | `/app/runners` | 注册表扫空 → `GET /runners` 空列表，提交直接 `RUNNER_NOT_FOUND` |
| `AG_NAMESPACE` | `argus` | Job 落到错误的 namespace（默认值恰好也是 argus，但别赌默认） |
| `AG_CLUSTER_NAME` | `cluster-01` | 与启动 seed 的 clusters 行对不上 |
| `AG_K8S_IN_CLUSTER` | `true` | Pod 内去找 kubeconfig，controller 降级（`k8s: no in-cluster config …`），Task 卡 queued |

> **v1 的 Deploy mock 键已删**（`AG_MOCK_ENDPOINT_URL` / `MODEL_NAME` /
> `DEPLOY_MOCK_MODEL_NAME` / `DEPLOY_MOCK_DURATION_SECONDS` / `DEPLOY_MOCK_FAIL` /
> `DEPLOY_MOCK_BLOCKED`，2026-12-02 #184 + grep 复核）：v1 mocks 路径随 v2 runner 化下线，
> 代码不读。部署 mock 走内置 `mock-deploy` runner + chart `mockLlm` 块的常驻 mock-llm 服务
> （D-85 起实现为 GPT-Zero，`mock-llm:18080`，模型名留空自动取 `/models` 首项）。

改完 ConfigMap 必须 `rollout restart`（原生清单没有 Helm 的 `checksum/config` 注解，
env 不会热更新）：

```powershell
kubectl --context kind-argus apply -k deploy/overlays/with-control-plane
kubectl --context kind-argus -n argus rollout restart deploy/argusd
kubectl --context kind-argus -n argus exec deploy/argusd -- env | Select-String 'AG_'
```

---

## 4 坑：镜像灌进集群（crictl 看不到 / 拉不到）

| 现象 | 原因 | 处理 |
|---|---|---|
| `crictl images` 里没有刚 build 的镜像 | buildx 产物在宿主 containerd/docker 里，不在 kind 节点 | Kustomize 按 §0 重打 `argus-server:dev` 并用 `load-image.ps1` 导入；Helm 才用 `build-push.ps1 ... -KindCluster argus` 导入 `kind-local`，最后用 `crictl images` 确认 |
| `kind load` 报 `content digest sha256:... not found` | buildx 默认给镜像加 provenance/SBOM attestation，导出的 manifest list 里有节点侧没有的 digest | `docker build --provenance=false --sbom=false ...` 重建；或兜底 `docker save <img> \| docker exec -i argus-control-plane ctr -n k8s.io images import -` |
| Pod `ErrImagePull`，节点上没有 `runner.yaml.image` 的完整引用 | 本地构建镜像名与 Runner 声明不一致，或尚未导入 | 本地构建后**多打一个 tag**，名字等于 `runners/<name>/runner.yaml` 里的引用，再用 `load-image.ps1` 导入（见 `deploy/README.md`） |
| 改了镜像重新 load，Pod 还是跑旧的 | `imagePullPolicy: IfNotPresent` + 同名同 tag，旧 Pod 仍握着旧镜像层 | 按 §0 重打并导入清单所引用的完整名字，`rollout restart deploy/argusd`，再比较运行中 Pod 的 imageID 与宿主镜像 |
| `docker build` 找不到 `server/go.sum` 之类 | 构建上下文是**仓库根**，路径要写全 | 用 `-f deploy/docker/server.Dockerfile .`（末尾那个 `.` 是仓库根） |

### 4.1 重打镜像的标准动线（tag 不变时最容易踩）

完整五步见本文 [§0 标准重灌动线](#0-标准重灌动线改了-server-代码后唯一正确的顺序)。这里只强调最容易漏的两点：

```powershell
pwsh deploy/docker/build-push.ps1 -Component server -Tag dev
docker tag ghcr.io/ucm-system/argus-server:dev argus-server:dev
pwsh -NoProfile -File deploy/kind/load-image.ps1 -Image argus-server:dev
kubectl --context kind-argus apply -k deploy/overlays/with-control-plane
kubectl --context kind-argus -n argus rollout restart deploy/argusd
kubectl --context kind-argus -n argus get pods      # 看新的 ReplicaSet 起来
```

**不 restart 就等于没换**：导入只覆盖节点 containerd 里的镜像，旧 Pod 仍握着旧层。

### 4.2 `argusd-migrate` Job 卡 Running（真实踩过）

**现象**：Job 几分钟还没 `Completed`，`logs` 里打的却是服务启动日志
（`API 监听` / scheduler started），说明容器跑的是**服务**而不是迁移。

**原因（模式）**：迁移 Job 的入口参数没到位——migrate 子命令被当成"无子命令 + 默认 CMD
`--role=all`"走了服务分支；服务常驻 → Job 永远不结束。v1 时刻的真实根因是"当时的镜像里
`migrate` 子命令还没实现"，同类问题（改了入口没重灌镜像）都会长这个样。

**处理**：重打镜像 → 删掉旧 Job（`kubectl -n argus delete job argusd-migrate`）→
重新 `apply -k deploy/overlays/with-control-plane`。正常输出：

```json
{"level":"INFO","msg":"数据库迁移完成","schema_version":N}
```

**判据**：`kubectl -n argus get job argusd-migrate` 的 `COMPLETIONS=1/1`，
耗时秒级。跑完记得删 Job（同名 Job 不会重跑，留着只会让下次 apply 以为"已完成"）。

排查时先看**入口到底传了什么**，别看栈：

```powershell
kubectl -n argus get pod -l app.kubernetes.io/name=argusd-migrate `
  -o jsonpath='{.items[0].spec.containers[0].command}{"\n"}{.items[0].spec.containers[0].args}{"\n"}'
# 期望 command=/argusd（镜像入口）、args=["migrate","up"]
```

---

## 5 坑：与别人共用这台机器

| 现象 | 处理 |
|---|---|
| 不知道动了谁的集群 | 所有 kubectl 命令显式使用目标 context（本手册示例为 `kind-argus`）；操作前先用 `kubectl config current-context` 与 `get nodes` 核对，不列举或猜测别人机器上的集群名 |
| 5432 起不来 | 别人可能占了端口；`Get-NetTCPConnection -State Listen -LocalPort 5432` 确认，换 5433 并同步 DSN（Secret `argus-db` 的 `dsn` 键） |
| 误删别人的容器 | 别用 `docker system prune` / `docker rm -f $(docker ps -aq)`；只按名字删 `argus-pg`、`argus-control-plane` |
| 8080 冲突 | 控制面在集群内监听 8080，宿主不映射；用 `kubectl port-forward svc/argus 8080:8080 -n argus`，冲突就换左边那个本地端口 |

---

## 6 排障动线（从外到内）

```powershell
# 1 集群在不在
kubectl --context kind-argus get nodes
# 2 对象状态
kubectl --context kind-argus -n argus get all,pvc,pv
kubectl --context kind-argus -n argus get events --sort-by=.lastTimestamp | Select-Object -Last 20
# 3 Pod 为什么起不来
kubectl --context kind-argus -n argus describe pod <pod>
kubectl --context kind-argus -n argus get pod <pod> -o jsonpath='{.status.containerStatuses[*].state}{"\n"}'
# 4 镜像到底在不在节点
docker exec argus-control-plane crictl images
docker exec argus-control-plane crictl ps -a
# 5 存储链路
kubectl --context kind-argus apply -f deploy/k8s/storage-smoke-job.yaml
# 6 DB
docker exec argus-pg pg_isready -U argus -d argus
docker exec argus-pg psql -U argus -d argus -c '\dt'
```

---

## 7 Task 失败时最常见的几个提交/判定错误（都不在集群侧）

Task 提交成功但第一个 runner（pre_check 注入的 `endpoint-probe`）秒失败、后续全
`skipped/upstream_abort` 时，**先查库里的错误**，不要在 kind 上转圈：

```powershell
docker exec argus-pg psql -U argus -d argus `
  -c "select seq,name,runner,version,status,status_reason,error from task_runners `
      where task_id='<task_id>' and attempt_no=1 order by seq;"
```

### 7.1 `secret_env` 的 v2 形状（不传明文，只传引用）

v2 的 Task 级敏感变量是 **`{name, secret_ref}` 对象数组**（附录 B），不是 v1 的
`KEY=secret/key` 字符串数组：

```yaml
secret_env:
  - name: ENDPOINT_API_KEY
    secret_ref: argus-secret-endpoint/api_key   # `secretName/key` 或 `secretName:key` 二选一
```

- 执行层渲染成 `valueFrom.secretKeyRef`（凭据不落明文，§12.4）；引用的 Secret 要在
  **Job 所在 namespace（argus）** 里存在：

  ```powershell
  kubectl --context kind-argus -n argus create secret generic argus-secret-endpoint `
    --from-literal=api_key=dummy-dev-key `
    --dry-run=client -o yaml | kubectl --context kind-argus apply -f -
  ```

- 只写了 `name` 没写 `secret_ref` **不算错误**：执行层跳过该变量并记
  `secret_env_unbound` 告警（不 fail）——看到告警先查是不是漏了 `secret_ref`。

### 7.2 判断「这是不是 Pre-Check」：唯一判据是 `tasks.resolved.precheck.injected`

**别用 `seq == 1`，也别用 runner 的 `role` 字段，单独看任何一个都会判错。**

| 看起来能判 | 为什么不行 |
|---|---|
| `seq` 最小 | `precheck: "off"` 的 Task 里第一个真实 runner 也是最小 seq；注入行不保证占哪个位置 |
| runner 的 `role: pre_check` | `endpoint-probe` 本身就是 `role: pre_check`，用户完全可以**手动**把它当普通测试提交（此时它不是平台注入的 Pre-Check） |

正确判据（`server/internal/store/precheck.go` 同款口径）：读 Task 的冻结解析结果
`tasks.resolved` 里的 **`precheck.injected`**（布尔）；注入的执行行在
`resolved.runners[]` 里带 `injected: true`（含注入的 deploy / clean 行）：

```powershell
docker exec argus-pg psql -U argus -d argus `
  -c "select resolved->'precheck'->>'injected' as injected from tasks where id='<task_id>';"
# t / f；注入行的 seq 去 task_runners 里对（attempt 内从 1 递增，含注入的 deploy / precheck / clean）
```

同样的坑也会坑到断言：拿 `role` 写 e2e 断言，会把"手动的 probe Task"误判成"Pre-Check 失败"。

---

## 8 已知偏差与待补

不再维护文内清单（v1 时代的偏差表已随 v2 全部解决或取消，待补项过期）：
实现与设计的偏差一律走 [GitHub Issues](https://github.com/ucm-system/Argus/issues)
（`needs-triage` 起步，wayfinder 地图标签见 `docs/agents/triage-labels.md`），
设计缺口回写 `design/`（AGENTS.md 纪律：`design/` 是唯一规格来源）。
