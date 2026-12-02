---
name: argus-local-dev
description: 本地 kind 环境操作与排障——集群/端口/kubeconfig 现状、server 代码改后重灌动线、Git Bash 沙箱坑、NetworkPolicy/PSA restricted、port-forward 断连、真 PG 集成测试、Playwright mock 模式。
---

# 本地 kind 环境与排障

## 环境现状（2026-11-14 实测，v2 名词）

- kind 集群名 **argus**（容器 `argus-control-plane`）；kubeconfig **不在默认 config**：
  `KUBECONFIG=D:/Project/TestPalne/.data/kubeconfig-argus.yaml`
- 控制面 `svc/argus`，容器端口 **8080**：`kubectl port-forward svc/argus 8080:8080 -n argus`
- 部署形态是 **kubectl apply 清单，不是 helm release**（chart 是唯一对外部署形态，kind 只调试）
- dev Postgres：docker 容器 `argus-pg`，宿主 5432；
  `postgres://argus:argus@127.0.0.1:5432/argus?sslmode=disable`；psql 走
  `docker exec argus-pg psql -U argus -d argus`

> `docs/runbook/local-kind.md` 已按 v2 口径整体重写（2026-12-02）：坑的**原理与判据**以它为准，
> 本文只记日常速查与沙箱特有坑，两边不重复维护。

## server 代码改后重灌动线（顺序不能换）

```powershell
# 1 构建（Git Bash 里 docker.exe 正常；build-push.ps1 的 -Push 是 switch，传值会污染 tag）
pwsh deploy/docker/build-push.ps1 -Tag dev
# 2 打成本地清单引用的 tag
docker tag ghcr.io/ucm-system/argus-server:dev argus-server:dev-logo
# 3 灌进 kind 节点（kind 节点看不到宿主镜像；这步永远不能省）
pwsh -NoProfile -File deploy/kind/load-image.ps1 -Image argus-server:dev-logo
# 4 拉起新副本
kubectl --kubeconfig .data/kubeconfig-argus.yaml rollout restart deploy/argusd -n argus
# 5 重连 port-forward（restart 必断），再 /healthz /readyz 验活
```

**Git Bash 沙箱坑**：`kind.exe` 直接跑会 pipe permission denied——kind/load-image 一律
`pwsh -NoProfile -File`；`docker.exe`、`kubectl.exe` 正常。

## 排障判据（都是实翻过的车）

- **Docker Desktop 重启后 kind 节点 NotReady（`Kubelet stopped posting node status`）**：容器重新拿了 IP（如 `.2` → `.5`），
  kind 更新了 admin/controller-manager/scheduler/bootstrap 四个 kubeconfig，**唯独漏了 `/etc/kubernetes/kubelet.conf`**
  的 `server:`——kubelet 一直连旧 IP 的 6443。修法：`docker exec argus-control-plane sh -c 'sed -i "s#https://<旧IP>:6443#https://<新IP>:6443#" /etc/kubernetes/kubelet.conf && systemctl restart kubelet'`
  （新 IP 用 `hostname -I` / `crictl inspect kube-apiserver | grep advertise-address`）。随后 **CoreDNS 会 `0/1`**（连 ClusterIP
  `10.96.0.1:443` 超时，kube-proxy 端点缓存过期）：`kubectl rollout restart ds/kube-proxy deploy/coredns -n kube-system` 即好。
- **DNS 通 + connect timeout**：先查 NetworkPolicy（`argus-default-deny` 全拒，端口要显式放行，
  参考 `mock-llm-allow-ingress`），再怀疑**对端进程僵死**——Pod Running + endpoint Ready ≠ 服务活着
  （mock-llm 僵死 44h 才被发现，`rollout restart` 即好；它还没有 liveness probe。2026-12-01 再次僵死 27h，同款）。
- **port-forward 抢 8080 bind 失败**：先 `powershell "Get-Process kubectl | Stop-Process"` 清干净再起一个。
- **argus ns PSA restricted**：临时 Pod 必须带完整 securityContext（runAsNonRoot+seccomp+caps drop），
  且 kubectl run 的 --overrides 不可靠；**裸 managed Pod/Job 会被 argusd 对账回收**——
  临时探针直接 `kubectl exec` 进存活的 runner Job pod。
- **产物清单是 DB 行不是活扫描**：task finish 时 collector 写 artifacts 表；事后往存储目录投文件
  不会出现在清单里（演示补录要手 INSERT）。
- **registry 版本钉死**：同 name+version 不同内容启动即拒（见 `argus-develop-runner`）。
- **argusd 启动即拒 `entry file must exist / must be executable`**：Runner 目录里 `entry[0]` 的文件必须存在且
  （Linux 上）有可执行位，`TestRepoRunnersDirLoads` 会在 CI 拦——Windows 上开发时 `core.filemode` 可能没记 `+x`，
  新建 `run.sh` 后 `git update-index --chmod=+x` 再提交。
- **本地 kind 的 runner 镜像**：`registry.dev.huawei.com` 内网 registry 本机解析不到。按 `deploy/README.md` 的约定
  **本地构建后多打一个 tag = runner.yaml 里的引用名，再 load-image**：
  `build-push.ps1 -Component runner:<name> -Tag kind-<name>` → `docker tag ghcr.io/ucm-system/argus-runner-<name>:kind-<name> <runner.yaml 里的 image>` → `load-image.ps1 -Image <同上>`。
  管道骨架 5 个必须有：genet-deploy / genet-clean / exist-deploy / mock-deploy（1.2.5 起
  独立镜像）/ endpoint-probe。
- **mock-llm**：kind 里跑的是 chart 内置的 **GPT-Zero**（自建镜像 `ghcr.io/ucm-system/argus-mock-llm`，
  发版期从上游 `Potterluo/GPT-Zero` 钉 ref 构建——ref 在 `deploy/docker/mock-llm-upstream.ref`，D-85）。
  首次灌镜像（需外网拉上游仓）：
  `pwsh deploy/docker/build-push.ps1 -Component mockllm -Tag kind-local -KindCluster argus`。
  `/v1/models` 返回 gpt-3.5-turbo / qwen3-32b / deepseek-v3 / claude-3-opus / deepseek-r1。mock-deploy
  **1.2.3 起不预填模型名**（留空 = 自动取 /models 首项），零输入可跑，对任何 mock 实现都成立
  ——**别再给预设钉默认模型名**：模型列表属于 mock 实现，钉 `mock-llm`（≤1.2.2）或
  `deepseek-r1`（#187）都在换实现时 `DEPLOY_FAILED: model_name=… 不在 /models 列表里`。
  要指定模型：提交时在 deploy.input 里给 `model_name`。**别用 Task env** 给模型名，
  会撞 #171（exports 凭据保护误拦公开参数）。
- **runner.yaml 改内容必须同步升 version**：Task 钉的是 `name@version`，retry 不重解析
  runner——#187 只改默认值没升版本，结果"服务修好了 retry 依旧失败"，部署侧只能自行
  patched 1.2.3；同版本不同内容还会撞注册闸。改完连 description 一起升（发版 skill 同款口径）。

## 测试与联调

- **Go 集成测试要真 PG**：`cd server && AG_TEST_DATABASE_URL='postgres://argus:argus@127.0.0.1:5432/argus?sslmode=disable' go test ./internal/api/ -run <Name>`
  （Docker Desktop 得起着，argus-pg 随它自启）。
- **Playwright（97 用例）**：一律让测试框架自起 dev server（注入 `VITE_USE_MOCK=1`），别手动
  `pnpm dev` 后复用——mock 注入缺失会打到真代理。装依赖用 `npx -y pnpm@latest`（本机 pnpm 版本
  与 store 不匹配会 ERR_PNPM_UNEXPECTED_STORE）。
- **改了 server 端口/Service 名**：mock-deploy 按 `mock-llm.argus.svc.cluster.local:18080` 探测，
  Service 名固定 mock-llm。
