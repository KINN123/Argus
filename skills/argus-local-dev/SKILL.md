---
name: argus-local-dev
description: 本地 kind 环境操作与排障——Kustomize 与 Helm 路径分流、server 标准重灌、条件化集群排障、真 PG 集成测试、Playwright mock 模式。
---

# 本地 kind 环境与排障

## 先分清部署路径

完整的搭建、判据与原理以 [`docs/runbook/local-kind.md`](../../docs/runbook/local-kind.md) 为准；本文只保留日常速查。
标准示例使用 kind 集群 `argus`、context `kind-argus`；自定义了集群或 namespace 时同步替换，不假设某台机器的 kubeconfig 路径。

- **本地 server 调试的标准路径是 Kustomize**：`deploy/overlays/with-control-plane` 把控制面装进 `argus` namespace，
  Deployment 为 `argusd`。它不是 Helm release，不要用 `helm status/upgrade` 判断或修改这套对象。
- **Helm 是另一条独立部署路径**：chart 在 `deploy/charts/argus`，本地 values 是
  `deploy/charts/argus/values-kind.yaml`；安装/升级按 chart README 或 Makefile 的 `helm-install-local`。
  不要在同一套对象上混用 Kustomize 与 Helm 的管理命令。
- Kustomize 路径的控制面 Service 为 `argus`，容器端口 8080。需要宿主访问时：
  `kubectl --context kind-argus -n argus port-forward svc/argus 8080:8080`。
- 若按 runbook 使用宿主 Docker 容器 `argus-pg`，DSN 为
  `postgres://argus:argus@127.0.0.1:5432/argus?sslmode=disable`；容器不存在或端口被自定义时不要照搬。

## server 代码改后的标准重灌

顺序不能换：构建并导入节点 → apply → 恢复单副本 → restart → 等 rollout → 查健康。kind 节点看不到宿主镜像库，
所以导入不能省；旧 Pod 也不会因为同名镜像被覆盖而自动换层，副本已为 1 时同样需要 restart。

```powershell
# Kustomize 的 Deployment/Migrate Job 固定引用 argus-server:dev，必须导入这个完整名字。
pwsh deploy/docker/build-push.ps1 -Component server -Tag dev
docker tag ghcr.io/ucm-system/argus-server:dev argus-server:dev
pwsh -NoProfile -File deploy/kind/load-image.ps1 -Image argus-server:dev
kubectl --context kind-argus apply -k deploy/overlays/with-control-plane
kubectl --context kind-argus -n argus scale deploy/argusd --replicas=1
kubectl --context kind-argus -n argus rollout restart deploy/argusd
kubectl --context kind-argus -n argus rollout status deploy/argusd --timeout=180s
kubectl --context kind-argus -n argus exec deploy/argusd -- wget -qO- http://127.0.0.1:8080/healthz
kubectl --context kind-argus -n argus exec deploy/argusd -- wget -qO- http://127.0.0.1:8080/readyz
```

若功能仍像旧代码，按 runbook §0 对比运行中 Pod 的 `imageID` 与宿主 `argus-server:dev`，不要只看 rollout 成功。
这条 Kustomize 流程显式用 `load-image.ps1` 导入目标引用；Helm 的 `-KindCluster` 流程已由 `build-push.ps1` 导入 `kind-local`，两种方式都不要重复再跑 `kind load docker-image`。

**仅在 Git Bash/沙箱中直接运行 `kind.exe` 出现 pipe permission denied 时**，改用 `pwsh -NoProfile -File`
执行仓库的 PowerShell 脚本；这不是所有 Git Bash 环境都不能运行 kind，也不影响 `docker` / `kubectl` 的正常使用。

## 条件化排障（先确认现象，再执行处理）

- **Docker Desktop 重启后节点 NotReady，且日志是 `Kubelet stopped posting node status`**：检查节点容器新 IP 与
  `/etc/kubernetes/kubelet.conf` 的 `server:`。只有确认它仍指向旧 IP 时，才把旧 API Server 地址替换为新地址并重启
  kubelet；不要对正常节点直接改文件。修好后若 CoreDNS 仍是 `0/1`，并且明确报 `10.96.0.1:443` 连接超时，
  再执行 `kubectl --context kind-argus rollout restart ds/kube-proxy deploy/coredns -n kube-system`。
- **DNS 已解析但连接超时**：先查 NetworkPolicy；`argus-default-deny` 要求显式放行端口（可参考
  `mock-llm-allow-ingress`）。若 Pod Running、endpoint Ready 但对端持续无响应，还要查对端进程是否僵死；
  确认后只重启对应 Deployment，不把 Running/Ready 当作进程健康的充分条件。
- **port-forward 报本地端口 bind 失败**：优先换一个本地端口，例如
  `kubectl --context kind-argus -n argus port-forward svc/argus 18080:8080`；或只结束自己启动的残留
  port-forward 进程。
- **临时 Pod 被 PSA restricted 拒绝**：临时 Pod 也要满足 runAsNonRoot、seccomp、capabilities drop 等完整
  securityContext，不要为排障降低 namespace 的 PSA 级别。`argus` 中未纳管的裸 Pod/Job 可能被 argusd 对账回收；
  能复用现有 Runner Pod 时用 `kubectl exec`，否则按 runbook 使用独立 namespace。
- **事后向存储目录放文件但产物清单不更新**：产物清单来自 finish 时写入的 DB 索引，不是每次请求都活扫目录。
  需要新产物就走正常 Task/Runner 执行与采集链路，不直接修改产物索引。
- **argusd 启动即拒 `entry file must exist / must be executable`**：Runner 目录中的 `entry[0]` 文件必须存在，
  Linux 上还要有可执行位。Windows 新建入口脚本后若 Git 没记录 `+x`，用 `git update-index --chmod=+x <path>` 修正索引。
- **Runner Pod `ErrImagePull`，且 `runner.yaml.image` 指向节点不可达的仓库**：本地镜像必须以该完整引用存在于
  kind 节点中，不能只导入另一个名字的镜像。已核实的本地构建/导入入口是：

  ```powershell
  pwsh deploy/docker/build-push.ps1 -Component runner:<name> -Tag kind-local
  docker tag ghcr.io/ucm-system/argus-runner-<name>:kind-local <runner.yaml 中的完整 image>
  pwsh -NoProfile -File deploy/kind/load-image.ps1 -Image <runner.yaml 中的完整 image>
  ```

  若构建时直接用 `-KindCluster argus`，脚本只导入它自己打出的引用；`runner.yaml` 引用不同名称时仍需补齐上面的
  同名 tag 与导入。本地管道所需的 deploy / clean / pre_check 镜像同样按各自 `runner.yaml` 核对，不写死数量。
- **首次启用 chart 内置 mock-llm**：按当前脚本构建并导入
  `pwsh deploy/docker/build-push.ps1 -Component mockllm -Tag kind-local -KindCluster argus`（远程上游上下文需要网络）。
  `mock-deploy` 的 `model_name` 留空会取 `/models` 首项；不要把某个 mock 实现的模型列表写成平台默认值。
  需要显式指定时在 deploy.input 填 `model_name`。
- **改了 Runner 内容但 retry 仍用旧行为**：Task 钉的是 `name@version`，retry 不重解析同版本内容。
  任何 `runner.yaml` / `run.sh` 内容变化都按 `argus-develop-runner` 升版本，不能靠原地覆盖同名镜像解决。

## 测试与联调

- 注册表与结果契约的本地单测不需要集群：

  ```bash
  cd server && go test ./internal/registry ./internal/report -count=1
  ```

- **需要真 PG 的集成测试**：仅在测试库已创建并完成迁移时设置 `AG_TEST_DATABASE_URL`。例如使用上述本地 PG：

  ```bash
  cd server && AG_TEST_DATABASE_URL='postgres://argus:argus@127.0.0.1:5432/argus?sslmode=disable' \
    go test ./internal/api -run '<Name>' -count=1
  ```

- **Playwright mock 测试**：命令以 `web/package.json` 的 scripts 为准，不在技能里钉用例数：

  ```bash
  pnpm --dir web install
  pnpm --dir web test:fast
  pnpm --dir web test
  ```

  未设置 `PLAYWRIGHT_BASE_URL` 时，`web/playwright.config.ts` 会让框架启动 `pnpm dev` 并默认注入
  `VITE_USE_MOCK=1`；配置使用系统 Chrome。由于 `reuseExistingServer: true`，不要让一个手动启动、未注入 mock 的
  dev server 占用 5173 后被测试复用。真后端用例只按 `web/README.md` 的 `tests/real-api.spec.ts` 命令运行。
