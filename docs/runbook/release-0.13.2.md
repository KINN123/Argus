# Argus v0.13.2

这一版是 **genet-deploy values 预检误杀修复版**（#303）：1.0.10 的 `values-check` 在无缩进
块序列（`roles:` 下一行 `- name`）与锚点/别名处静默截断，却仍返回 `ok:true`，导致合法
uc-stack values 被判「未声明 service.role」；1.0.11 修复解析，并把预检默认改为 warn-only。

## 镜像

完整镜像清单（平台 + 全部 Runner，含实测 index digest）由 release.yml 自动生成，见 GitHub Release
v0.13.2 的「镜像清单」段——清单是机器事实，runbook 不手工维护 digest 表。

本版 **Runner 版本变化（1 个，镜像随本版 tag 重建）**：

| Runner | 版本 |
| --- | --- |
| genet-deploy | 1.0.10 → **1.0.11** |

## 1. values-check 解析器（#303）

- 支持**与父键同列的无缩进块序列**（`roles:` 下 `- name`、`containers:` 下 `- name`）。
- 锚点/别名（`&`/`*`）与任何未消费结构返回 `ok:false` + `reason`，不再静默截断半截文档后
  返回 `ok:true`；`run.sh` 见到 `ok:false` 回退行级启发式。
- 与文件头「不支持锚点/别名」的声明对齐；`--self-test` 新增无缩进序列、锚点+别名、
  锚点在 service 之前三个向量。

## 2. 预检默认 warn-only（#303）

- 新增 `AG_DEPLOY_PRECHECK=warn|block`，默认 `warn`：缺 `service.role` / roles 无 ports
  只打 WARN 继续部署，由「deployed 但 endpoint 持续 pending」的节流告警与部署超窗兜底；
  `block` 才在 POST 前退出 2。
- `ok:true` 但 `service_present=false && roles_present=false`（stack）视为解析失败，回退
  行级启发式，不再把「解析器只看到半截」当成「values 没写」。
- 误杀比漏报贵：预检是启发式，合法 values 不能因解析器子集限制被拒。

## 升级注意

1. **chart 版本 0.13.1 → 0.13.2**。server 与 mockLlm 的 `tag` 跟随 0.13.2（`digest` 保持空，按 tag 部署）。
2. **Runner**：genet-deploy 升到 1.0.11，镜像随本版构建；旧 Task 的 `1.0.10` 仍可解析（历史版本保留）。
3. **行为变化**：缺 `service.role` / roles 无 ports 默认不再硬拦，只 WARN；需要恢复严格拦截的
   环境在 Task env 或 runner.yaml env 设 `AG_DEPLOY_PRECHECK=block`。
4. **数据库**：本版无新增迁移。
