# Argus v0.4.0

这一版的主题是**机器凭据与观测能力**：PAT 个人访问令牌打通 Agent / CLI / MCP 的机器凭据通道（D-83），
观测层落地 Genet+K8s 双源只读快照与 16 条阻塞诊断（概览页新增「资源池」区块）；同期 exist-deploy
内置 deploy runner 落地（mock-deploy 收敛为其预设，**镜像表换名**）、/models 平台目录服务（D-81）、
oauth2 鉴权模式与 AG_ADMIN_USERS 白名单（D-82）、以及一波 Web UX 收口（详情页执行细节重构、深链 /
命令面板、GrotBot 头像、容量环）。

## 镜像（linux/amd64 + linux/arm64，全部原生构建、无 QEMU）

| 镜像 | index digest |
|---|---|
| `ghcr.io/ucm-system/argus-server:0.4.0` | `sha256:c7407a52f783da6153df87c51ffa6367fde0a66508943ea226041a9020a765fe` |
| `ghcr.io/ucm-system/argus-web:0.4.0` | `sha256:fe24aa9f8c59661d3187c04008e4537fb8a7d673ced51d9d92f2e99aec424239` |
| `ghcr.io/ucm-system/argus-runner-agentx:0.4.0` | `sha256:1160c10488aa7e1c25bb1015198c2530989b67f29f9430ded0f8f09420139176` |
| `ghcr.io/ucm-system/argus-runner-aisbench-prefix:0.4.0` | `sha256:cfe8604cd6d39c46c1bf9ee82b7420455feffd7809915132f25771c29fa92de6` |
| `ghcr.io/ucm-system/argus-runner-aisbench-sla:0.4.0` | `sha256:b2093a9205dc56c463ecff7d439caa3ce28bc2be4b2967fb964cfb6e35513cfc` |
| `ghcr.io/ucm-system/argus-runner-endpoint-probe:0.4.0` | `sha256:1a20bc1b09b710098a97597fba9a4bca2395c92b56d49c1407ae737bb5c9908a` |
| `ghcr.io/ucm-system/argus-runner-exist-deploy:0.4.0` | `sha256:7ef70f1e758d3625a530d49828198dc20ed9d92c1796893f29b0e817324e9779` |
| `ghcr.io/ucm-system/argus-runner-genet-clean:0.4.0` | `sha256:224f222df7610c2f2bf41d42ec47cc0ce023cd0991d400ff8bf642b1c1262d73` |
| `ghcr.io/ucm-system/argus-runner-genet-deploy:0.4.0` | `sha256:110e60fd00d699e7b1d2fe24fe8c994f6b812a8ba2eb52fe5e2e0913ac77d605` |

> 发版矩阵自动发现 `runners/*/build/Dockerfile`（加 Runner 不用改 workflow）。**mock-deploy 镜像
> 自 v0.4.0 起停更**（收敛为 exist-deploy 的预设，D-79/D-80）——旧 ghcr 路径
> `argus-runner-mock-deploy` 停在 0.3.0 不再更新，引用它的 runner.yaml / values 需换成 exist-deploy。

## 升级注意

- **digest 已回填**：values.yaml 钉 argus-server 的 index digest（发版第 4 步）。回填窗口（tag 推送 →
  回填 PR 合入）内 digest 仍指向 v0.3.0 镜像——该窗口内勿用生产 values 部署（v0.1.2 起的固定口径）。
- **mock-deploy → exist-deploy**：内置 deploy runner 换名，见上表说明（D-79/D-80）。
- **PAT 配置**（D-83，可选）：`AG_PAT_MAX_TTL_DAYS`（默认 90，范围 [1,3650]）；令牌数据表
  `api_tokens` 随迁移自动创建（migration 0004）；dev 模式鉴权不消费 PAT。
- **观测配置**（可选）：`AG_OBSERVE_ENABLED`（默认 true）、`AG_GENET_URL` + API Key + 独立 CA
  （`tls_error` 先查 CA 挂载）；Genet 未接线时对应区块按「未知（—）」渲染，不当作 0；
  chart 已带 ClusterRole pods/events 只读与独立 CA 挂载（deploy/README 观测层章节有降级排查表）。
- **GHCR 包可见性**：新包由 Actions 推送默认 internal（仅组织成员可拉）——**exist-deploy 是本版新包，
  当前 internal**，需要公开拉取时在 package settings → Danger Zone 手动改 Public（v0.2.0 实测过，REST 无端点）。

## 1. PAT 访问令牌（D-83，#147）

- Agent / `argus` CLI / MCP 用 `Authorization: Bearer ag_pat_…` 调 API：`POST /api/v1/tokens` 自助
  创建（明文只在 201 响应出现一次）、`GET /api/v1/tokens` 列表（preview 前 12 字符）、
  `DELETE /api/v1/tokens/{token_id}` 自助吊销（幂等）、`GET/DELETE /api/v1/admin/tokens…` admin
  审计与应急吊销；
- 服务端只存 SHA-256（`api_tokens.token_hash` UNIQUE），鉴权按哈希查库，吊销 / 过期 / 不存在统一
  401（不留探测口）；角色 = 创建时会话的最终角色快照（兼容 D-82 白名单 admin），角色变化需重建令牌；
- Web：用户菜单「访问令牌」弹层——列表手动刷新、生成明文一次性展示 + 复制、两段确认吊销
  （3s 不动自动复原）；dev 模式鉴权不消费 PAT，不显示入口。

## 2. 观测层（#150）

- `internal/genet`（只读客户端 + 口径归一化 + TTL/单飞/退避快照）与 `internal/k8s/observe.go`
  （节点/Pod/PodGroup/Event 白名单采集）双源合并（`internal/observe`），16 条阻塞诊断规则表；
- 只读端点：`GET /api/v1/{pool,podgroups,services,services/{release},blocked}`（viewer+，降级 200，
  未知渲染「—」绝不冒充 0）；openapi + design/views/07 §5.7 同步（契约 71 端点）；
- 概览页「资源池」区块：设备容量环（已分配/物理占比 + 环心可调度）、队列 workload 双口径并排、
  服务表（行点击开抽屉看 Pod / conditions / K8s 事件 / Genet 原始 JSON）、阻塞按层分组（证据原文 +
  复制诊断 JSON）；队列 / 服务 / 阻塞默认折叠，空语义横幅折叠时也可见；
- 四态：正常 / 单源降级只降对应区块（另一源标注「诊断不完整」）/ stale 角标 / 未知「—」；
  任何降级不出现 0 卡 / 无服务 / 无阻塞。

## 3. exist-deploy + /models 目录服务（D-79~D-81，#128–#138）

- exist-deploy 内置 deploy runner（mock-deploy 收敛为其预设）；提交页「已有服务」走 exist-deploy
  参数表单；
- `/models` 平台目录服务：argusd 本地目录优先（readdir）、一次性探针 Job 兜底，`(namespace, claim)`
  TTL 缓存 5m + 单飞；提交页模型路径下拉，拿不到列表回退手输，绝不挡提交（D-81）；
- aisbench-prefix 多组实验：JSONL 每行 = 一个实验组，结果按组聚合。

## 4. 鉴权（D-82，#134/#139）

- `oauth2` 鉴权模式：直接对接企业 IdP（华为 UniPortal 同源）的 authorize / accesstoken / userinfo，
  Argus 自持 client 与会话，不经过 Genet；该模式只接受 Cookie，Bearer 一律 401；
- `AG_ADMIN_USERS` 白名单兜底（IdP 不带 groups 时 admin 的第二种来源）；OIDC 配置对齐 Genet。

## 5. Web UX（#140–#146、#148、#151–#153）

- 详情页执行细节重构：步骤条 / 深链（`?tab=attempt/node`）/ 命令面板（`Ctrl+K`）/ 行可点；
- 状态两形态、一卡一层、可点性词汇统一（识图审计收口，P0=P1=0 门禁）；
- 用户头像：GrotBot 风格（照搬 BotStyle Studio，用户 id + 日期每日轮换）；
- 资源池面板：设备容量环、折叠摘要行（对齐修整）；主内容 1380px 居中。

## 发版步骤（本 PR 合并后）

1. `git tag v0.4.0 origin/main && git push origin v0.4.0` → release.yml 发 9 镜像（双架构原生，
   exist-deploy 首次进矩阵）；
2. 从 merge job 的 job summary 提取 index digest（`gh run view <id> --log | grep index_digest`），
   `docker buildx imagetools inspect ghcr.io/ucm-system/argus-<name>:0.4.0` 复核；
3. digest 回填 PR（values.yaml 钉 argus-server digest + 本表补全 9 个 digest）；
4. `gh release create v0.4.0 --notes-file …`。
