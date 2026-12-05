# 05 · 开发视图（Development View）

> **覆盖范围：** 当前仓库的模块边界、目录结构、构建入口、测试门禁与版本纪律。
> **不覆盖：** Task/Runner 状态机（02）、表结构（03）、HTTP 契约（07）、部署拓扑（06）。
> 本视图描述现行开发方式；业务裁决以 `design/ARCHITECTURE.md` 为准，机读契约只有 `server/api/openapi.yaml`。

## 1 技术栈与仓库边界

| 层 | 当前实现 | 说明 |
|---|---|---|
| 控制面 | Go 1.25、PostgreSQL、Kubernetes client | `argusd` 单二进制，角色为 `api/controller/collector/all` |
| Web | Node 22、pnpm 12、React + TypeScript + Vite | 构建产物嵌入 `argusd`，与 API 同源服务 |
| Agent 接口 | `argus` CLI + stdio MCP Server | 都是 REST 薄 adapter，不另造业务语义 |
| Runner | 独立目录、容器镜像、输入文件 + 环境变量 | 平台不 import Runner 代码，不解析其测试算法 |
| 部署 | Helm chart；kind/kustomize 仅本地调试 | 生产与共享环境使用 `deploy/charts/argus/` |
| 契约 | OpenAPI 3.1 + Go 契约工具 + Redocly | 没有独立 `schemas/` 目录 |

## 2 代码结构

```text
Argus/
├── server/
│   ├── api/openapi.yaml        # 唯一机读 API 契约
│   ├── cmd/argusd/             # 控制面入口
│   ├── cmd/argus/              # CLI；argus mcp 启动 MCP Server
│   ├── internal/
│   │   ├── api/                # 路由、鉴权接入、handler、SSE、错误映射
│   │   ├── auth/               # OIDC/OAuth2、会话、PAT、RBAC
│   │   ├── config/             # 环境变量与启动校验
│   │   ├── domain/             # 领域类型、状态机、输入与结果规则
│   │   ├── store/              # SQL、事务、CAS、事件与迁移访问
│   │   ├── orchestrator/       # 提交校验、管道组装与推进、重试、clean
│   │   ├── executor/           # Job 渲染、观测、挂载、取消、日志与 GC
│   │   ├── k8s/                # Kubernetes / Volcano 只读视图
│   │   ├── registry/           # Runner 目录扫描、校验与版本钉死
│   │   ├── report/             # 结果校验、报告、产物与索引
│   │   ├── logcollect/         # 日志跟随、分段、重启与 gap
│   │   ├── deploystate/        # deploy-state.json 解析
│   │   ├── artifactpath/       # 产物路径与布局
│   │   ├── mcp/                # MCP 工具、REST client、SSE 等待与 hints
│   │   └── webui/              # go:embed 前端静态产物
│   └── migrations/             # 只前向 SQL 迁移
├── web/                        # React SPA、Playwright、静态契约副本
├── runners/                    # 一个目录一个 Runner；build/ 提供 Dockerfile，构建上下文是 Runner 目录
├── deploy/                     # Docker、Helm、kind/kustomize
├── tools/contract/             # 设计 ↔ OpenAPI ↔ live API 契约检查
├── design/                     # 架构裁决、4+1 视图、实现方案与原型
└── skills/                     # 面向 Agent 的操作捷径
```

## 3 分层与依赖规则

1. **只有 `store` 执行 SQL**。其它包通过仓储方法表达意图，不拼接 SQL、不绕过事务与状态机。
2. **`domain` 保持纯规则**。不依赖 HTTP、数据库、Kubernetes 或文件系统；状态枚举、转移和输入校验可单测。
3. **`api` 是薄入口**。负责鉴权、RBAC、请求/响应和错误映射；业务推进走 orchestrator/store，不直接操作 K8s Job。
4. **`orchestrator` 管业务事实与推进**。Runner 串行、取消、整 Task 重试、exports 和 clean finally 都在这里闭环。
5. **`executor` 管 Kubernetes 物理事实**。渲染、Pod/Job 观测、日志和挂载失败不直接改 Task 业务状态，由编排层归类后落库。
6. **Registry / report / logcollect 各有单一职责**。Runner 注册只读目录扫描；结果与报告不反向参与调度；日志允许标记 gap，不伪造连续。
7. **CLI 与 MCP 不 import 服务端 handler**。它们通过 REST 与同一错误信封工作；`server/internal/mcp` 只复用客户端、SSE 等待和提示映射。
8. **Web 不藏私有 API**。页面能力必须有对应 REST 端点；TypeScript 请求契约由 Playwright/MSW 与服务端契约测试共同约束。

## 4 接口与生成物的边界

当前仓库**不使用** `oapi-codegen`、`openapi-typescript`、`sqlc` 或独立 JSON Schema 文件作为门禁：

- API shape 以 `server/api/openapi.yaml` 为唯一机读契约，Go handler/DTO 与 TypeScript 客户端按它实现。
- `tools/contract` 校验设计端点、OpenAPI、错误模型和 live API；Redocly 负责 OpenAPI lint。
- Manifest、Runner、result 的业务校验由 Go 代码和 Registry/Report/API 测试覆盖。
- `web/public/openapi.yaml` 是静态分发副本，不是第二份契约；前端 `predev/prebuild` 会运行 `scripts/sync-spec.mjs`。
- `server/internal/webui/dist/` 是 Web 构建复制产物，不能手改；`go:embed` 不能跨目录引用 `web/dist`。

## 5 构建与本地开发

### 5.1 Make 目标

以下目标以根目录 [Makefile](../../Makefile) 为准：

| 目标 | 当前行为 |
|---|---|
| `make build` | 构建 Web、同步 OpenAPI，再编译 `bin/argusd` |
| `make web` | 安装 Web 依赖、`pnpm --dir web build`，复制 `web/dist` 到 `server/internal/webui/dist` |
| `make server` | `CGO_ENABLED=0 go build -trimpath ./cmd/argusd` |
| `make sync-spec` | 将 `server/api/openapi.yaml` 复制到 `web/public/openapi.yaml` |
| `make dev-db` | 用 Docker 启动本地 PostgreSQL 16 |
| `make migrate` | 通过本地 PG 容器依次应用 `server/migrations/*.sql` |
| `make dev` | 准备 PG 与迁移，再以 `--role=all` 启动控制面 |
| `make test` / `make test-race` | Go 测试 / race 测试 |
| `make vet` / `make lint` | Go vet / vet + Redocly OpenAPI lint |
| `make fmt` / `make fmt-check` | 通过 `scripts/gofmt-check.ps1` 格式化或检查 LF 形态的 Go 文件 |
| `make helm-lint` / `make helm-template` | 校验 / 渲染生产 Helm values |
| `make clean` | 清理构建产物并保留 Web embed 占位文件 |

Windows 没有 make 时，使用 `deploy/README.md` 与 `docs/runbook/local-kind.md` 中的等价 PowerShell 命令，不另造一套构建流程。

### 5.2 Web 开发

```bash
pnpm --dir web install --frozen-lockfile
pnpm --dir web build
pnpm --dir web test:fast       # PR 快档
pnpm --dir web test            # 全量 Playwright
pnpm --dir web dev             # 本地 Vite；predev 会先同步 OpenAPI
```

Playwright 配置决定使用 mock 还是真后端、是否复用现有 server；不要凭本机经验假定所有测试都自起服务。需要真后端时，按测试配置显式准备环境。

## 6 配置与迁移纪律

- 服务端配置统一使用 `AG_*`；Secret 不进 ConfigMap、日志、Manifest 原文或 API 回显。
- 本地 dev 鉴权只允许 `AG_ENV=dev|local`，生产使用 `oidc` 或 `oauth2`；Agent/CLI/MCP 使用 PAT。
- 数据库迁移只前向，expand/contract 分版本；Helm 通过 pre-install/pre-upgrade hook Job 执行，避免多副本并发迁移。
- 产物路径使用 `artifactpath` 与当前 D-87 布局，不在新代码里拼旧 `attempts/<n>/runners/<seq>/` 用户目录。

## 7 测试与 CI 门禁

### 7.1 本地等价命令

```bash
cd server
go build ./...
go vet ./...
go test ./... -count=1
go test -race ./internal/api ./internal/store ./internal/orchestrator -count=1

cd ../tools/contract
go test ./...
go run . --mode spec

cd ../..
npx --yes @redocly/cli@latest lint server/api/openapi.yaml
```

Go 集成测试需要真实 PostgreSQL 时，通过 `AG_TEST_DATABASE_URL` 指向测试库；不要用 mock 代替这类集成证据。

### 7.2 部署静态检查

```bash
helm lint deploy/charts/argus -f deploy/charts/argus/values-production.example.yaml
helm template argus deploy/charts/argus -n argus \
  -f deploy/charts/argus/values-production.example.yaml
helm template argus deploy/charts/argus -n argus-helm \
  -f deploy/charts/argus/values-kind.yaml
kubectl kustomize deploy/k8s
kubectl kustomize deploy/overlays/local-dev
```

CI 的真实定义见 `.github/workflows/ci.yml`；Runner 镜像发布见 `runner.yml`，平台发版见 `release.yml`。文档中的固定用例数不是门禁，测试集合以脚本与 workflow 当前配置为准。

## 8 版本与兼容

| 维度 | 规则 |
|---|---|
| API | 前缀 `/api/v1`；破坏性变更需按 ARCHITECTURE §15 升版本并保留兼容期 |
| result / Job Spec | `schema_version` / `spec_version` 为 2.0；产物三选一，不强求 `result.json` |
| `runner.yaml` | 以 ARCHITECTURE 附录 C 与 Registry Go 校验器为准；禁止字段和挂载语义以现行规格为准 |
| Runner 镜像 | tag 取 `runner.yaml.version`；任何内容变化都升版本，同 `name@version` 不同内容拒绝（指纹 = runner.yaml + entry）。部署侧可用 Helm values 改写镜像引用（`runners.imagePrefixMap` / `runners.imageOverrides`，execution §10）——改写不进指纹，内网换仓库不改 yaml |
| 平台镜像 / chart | 版本流程见 `skills/argus-release`；打 tag 一条流水线一次产出平台与全部 Runner 镜像；生产默认按 tag 部署（values 不回填 digest），要钉 digest 从 Release 镜像清单取，不使用 `:latest` |
| 数据库 | 只前向迁移；镜像回滚不等于数据库回滚 |

### 提交前检查

- [ ] 状态机、数据表、API 的设计与 `server/api/openapi.yaml` 已同步。
- [ ] OpenAPI 静态副本通过现有同步命令更新，没有手改第二份契约。
- [ ] 新分支与错误路径有测试；文档没有引用不存在的目录、命令或固定本机环境。
- [ ] Web 用户可见变更附相应测试/截图；Runner 内容变化已升版本。
- [ ] `git diff --check` 通过，未混入运行产物、日志、凭据或无关格式化。
