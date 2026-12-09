# Argus v0.13.0

这一版是**部署更好填**的合并版：平台内建部署 YAML 库（D-89）、`genet-deploy` 的 values 要点与
实测示例扩写、uc-stack 结构化输入视图 + 只读 Harbor 镜像目录（D-90），外加两个新的 aisbench
Runner 与 agentx 的必填参数收口。

## 镜像

完整镜像清单（平台 + 全部 Runner，含实测 index digest）由 release.yml 自动生成，见 GitHub Release
v0.13.0 的「镜像清单」段——清单是机器事实，runbook 不手工维护 digest 表。

本版 **Runner 版本变化（4 个，镜像随本版 tag 重建）**：

| Runner | 版本 |
| --- | --- |
| genet-deploy | 1.0.8 → **1.0.10** |
| agentx | 1.0.20 → **1.0.21** |
| aisbench-acc | 新增 → **1.6.0** |
| aisbench-perf | 新增 → **1.6.0** |

## 1. 部署 YAML 库（server + web，#288 / D-89）

现场每次部署都要手写或复制一整份 Genet values，平台没有沉淀。新增 `deploy_yaml_entries` +
`deploy_yaml_versions` 两张表与 7 个端点：yaml 原文对平台不透明（只做语法级校验 + 100 KiB 上限），
版本追加式不可变（每版带 `sha256`），条目删除是归档（软删，`seq` 不复用），读 viewer+ / 写 operator+，
写操作与 `audit_log` 同事务。Web 侧新增独立页面；Agent 用 PAT 读原文即可直接当 `deploy.input`。

## 2. uc-stack 结构化输入 + Harbor 镜像目录（server + web + chart，#292 / D-90）

`genet-deploy` 此前只能整份 uc-stack values 原文手写。这一版：

- **`runner.yaml` 新增 `input_view`**（白名单 `uc-stack-v3`，仅 `input_format: yaml`）：由 Runner
  **声明** Web 用哪种结构化视图编辑它的输入；平台不按 Runner 名硬编码、不解析输入语义。提交仍是
  同一个 `deploy.input` 原文，默认视图是原文 YAML，切换有解析护栏（解析失败 / `roles` 不是具名
  映射列表时禁止切入）。YAML 无损口径：语义、注释、锚点、键序不丢，**字节级格式不保证**。
- **只读镜像目录**：`GET /api/v1/images`（仓库树）与 `GET /api/v1/images/tags`（标签分页），
  argusd 代理 Harbor；不可用（未配置 / 凭据无效 / TLS / 不可达 / 上游异常）一律 200 +
  `available:false`，前端退回手填，绝不挡提交。凭据只在 argusd 侧（`AG_HARBOR_USERNAME` /
  `AG_HARBOR_PASSWORD`，chart 走 `secretKeyRef`），不回浏览器、不进平台 `secrets` 表。
- **Web 结构化视图**：角色列表（名称 / 镜像 / 规模 / 端口 / 资源 / 启动与文件 / 依赖）+ 方案关系
  （`service` / `gang` / `monitoring` / `environment.queue`）+ 通用字段树（增删键、类型切换、
  删除 = 恢复继承）；镜像字段可从镜像仓选择。指引全部来自 `runner.yaml`：`description`
  （「写 values 的要点 A–F」）渲染成默认展开的「怎么填」，`placeholder`（实测跑通的一份 values）
  解析成示例值与「按示例补全这个角色」；工具栏另有「从部署 YAML 库选择」与「填入示例」。
  另有**非拦截**的提交前提示（缺 `service.role`、没有任何 `roles[].http.ports`、缺
  `environment.queue`、角色缺镜像、启动命令指向的文件不存在、compute 角色缺加速卡）。

## 3. genet-deploy 1.0.9 / 1.0.10（#289 / #292）

- 1.0.9：`description` 扩写「写 values 的要点 A–F」（四条必写、按形态、Genet 硬约束、探针与冷启、
  runner 自读字段、实测形态索引），`placeholder` 换成**实测跑通**的单机 8 卡 values
  （DeepSeek-V4.1-Flash-1017-w4a8，TP2 + PCP4），env 说明改大白话。行为零变化。
- 1.0.10：只加 `input_view: uc-stack-v3` 声明（D-90），行为零变化——values 仍是原文透传，
  语义预检仍在 `values-check`。

## 4. 新增 aisbench-acc / aisbench-perf（#291）

两个新的内置测试 Runner（`runners/aisbench-acc`、`runners/aisbench-perf`，版本 1.6.0），随本版 tag
一起构建镜像。

## 5. agentx max_context_length 必填（#290）

`agentx` 的 `max_context_length` 改为必填并给出最小可用值 44048（1.0.21）。

## 升级注意

- **数据库**：本版含两个新迁移（`0007_deploy_yaml_library`、`0008_runner_input_view`），argusd 启动时
  自动应用；`schema_migrations` 版本不匹配会拒绝启动（C-2.6），请确认控制面有建表权限。
- **Runner 目录**：`aisbench-acc` / `aisbench-perf` 是新目录，注册表启动扫描即注册；`genet-deploy`
  1.0.10 与 1.0.8/1.0.9 内容不同，**旧 Task 的 `name@version` 仍可解析**（历史版本保留在目录里）。
- **镜像仓配置（可选）**：不配 `AG_HARBOR_URL` 时镜像目录端点回 `available:false`，提交页镜像字段
  退回手填——**不影响任何现有部署**。要用镜像选择器，按 chart 的 `harbor:` 块配置 URL 与凭据 Secret。
- **values 不钉 digest**：发版不再回填 digest，values 按 tag 部署；要钉 digest 的部署从本版 Release
  的镜像清单取值填 `image.digest`。
