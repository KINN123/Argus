---
name: argus-release
description: Argus 发版流程——chart 版本三件套、tag 触发一条流水线一次产出平台与全部 Runner 镜像、draft Release 自动生成与 Release Note 规范、values 按 tag 部署不回填 digest。
---

# 发版流程（vX.Y.Z）

## 三步（2026-12-05 起：一条流水线一次产出平台 + 全部 Runner 镜像，不再回填 digest）

1. **发布 PR**（main 有分支保护，只走 PR；允许 squash 或 rebase，二者都保持线性历史，不开 merge commit）：
   - `deploy/charts/argus/Chart.yaml`：`version` 与 `appVersion` 一起改（只改一个是历史事故源）；
   - `deploy/charts/argus/values.yaml`：server 与 mockLlm 的 `tag` 改到新版本；**`digest` 保持空**
     （发版不再回填；values 按 tag 部署）；
   - `docs/runbook/release-X.Y.Z.md`：发布说明（主题 / 主要变更 / 升级注意；**不放 digest 表**——
     镜像清单由 GitHub Release 承载，release.yml 自动生成、含全部实测 digest；只写 Runner 版本变化）；
   - 按 Makefile 与 CI 的实际入口验证（chart 路径和 values 路径都写全）：

     ```bash
     helm lint deploy/charts/argus -f deploy/charts/argus/values-production.example.yaml
     helm template argus deploy/charts/argus -n argus \
       -f deploy/charts/argus/values-production.example.yaml
     helm template argus deploy/charts/argus -n argus-helm \
       -f deploy/charts/argus/values-kind.yaml
     ```

     kind values 应渲染 `:kind-local`；生产模板必须通过必填项校验。
2. **合并后打 tag**：`git tag vX.Y.Z origin/main && git push origin vX.Y.Z` →
   `.github/workflows/release.yml` **一次构建平台 3 镜像 + 全部 Runner 镜像 × amd64/arm64**
   （Runner 的 tag 取各自 `runner.yaml.version`，与平台版本两套号；加 Runner 不用改任何 workflow；
   `runners/**` 合入 main 不再单独发镜像）。
   mock-llm 的构建上下文是**上游 GPT-Zero 直链**（D-85）：ref 钉在
   `deploy/docker/mock-llm-upstream.ref`（单行 tag），要升 GPT-Zero 版本就在发版 PR 里改这一个文件。
   构建策略（2026-11-27 起）：**双 job 原生 runner，不走 QEMU**——amd64 腿 `ubuntu-latest`、
   arm64 腿 `ubuntu-24.04-arm`（public 仓库免费）各自 `push-by-digest`，`merge` job 用
   `imagetools create` 合 manifest list 并打 tag（平台镜像带 `:sha-<12>`，Runner 镜像只有
   `:<version>`）。`platforms` 输入单平台时 verify 只校验请求的平台。
3. **GitHub Release**：tag push 后 release.yml 的 `release-notes` job 自动建
   **draft Release**（骨架 + 机器生成的完整镜像清单——平台与 Runner 的 digest 全部是
   本次 run 的实测值；规范见下节）。发版人补全三个 TODO 段（主题 / 主要变更 / 升级注意）、
   标题改成 `vX.Y.Z · 主题一 / 主题二`，**删光所有 TODO 提示**后 publish：
   `gh release edit vX.Y.Z --draft=false`。

## Release Note 规范（合入即生效；v0.6.0 是反面教材）

**骨架与镜像清单由 release.yml 自动生成，不许手写**：四段式 `主题 / 主要变更 /
镜像清单 / 升级注意`。镜像清单是机器事实——平台与 Runner 镜像都由本次发版构建，
逐行带实测 index digest（口径：目录名 = name，有 `build/Dockerfile` 才算发布镜像）。
发页 run 的 job summary 与 artifact `release-notes-vX.Y.Z` 有同款清单，发布前逐行核对。

红线（每条都翻过车）：

1. **清单必须完整、必须是完整 ref**：平台镜像 + 全部 Runner 一个不落，Runner 一行一个
   `ghcr.io/ucm-system/argus-runner-<name>:<version>` 且带 index digest。禁止
   `agentx@1.0.19` 这种散文简写、禁止只列平台镜像不列 Runner（v0.6.0 翻车点）。
2. **Runner 版本一律取 `runner.yaml.version`**，不许跟平台 tag 套号（v0.2.0 教训：
   `argus-runner-*:0.2.0` 装的是 endpoint-probe 1.0.3）。
3. **清单里的 digest 是本次 run 的实测值**（平台与 Runner 都由 release.yml 构建产出，
   机器事实，不许手改）。
4. **正文自包含**：四段是主体，不能一句「完整说明见 docs/runbook/…」把正文挂到
   runbook 了事（v0.6.0 翻车点）；runbook 只放展开细节，发布说明要能独立读。
5. **补发/重跑不重建 draft**（release 已存在即跳过）——清单以 run 页 job summary 与
   artifact 为准，别凭记忆改。
6. 带着任何 TODO 提示不许 publish。

## Runner 发版（镜像随平台 tag 一次产出）

- **镜像只在发版时构建**：改了 `runners/<name>/**` 合入 main **不单独发镜像**——
  下一次打平台 tag 时 release.yml 按 `runner.yaml.version` 一起构建。紧急补发用
  `runner.yml` 的 workflow_dispatch（可指定 Runner 与平台）。
- **改内容必须升 `runner.yaml.version`**（含 description/placeholder/display_name）——
  同 `name@version` 的内容一致性由**注册表**在 argusd 启动时把关（`RUNNER_VERSION_PINNED`，§5.7，
  指纹 = runner.yaml + entry 文件）。CI 里**没有**镜像字节级的钉死闸（2026-12-04 教训：
  基础镜像漂移会让内容未变的重建永远过不了闸，卡死发版）；重跑 workflow 会用新构建覆盖
  `:<version>` tag，生产要钉版本就从 Release 镜像清单取 digest。
- 镜像 tag 只有一个：`:<runner.yaml.version>`，不打 `:latest`（W-8），也不打 `:sha-<12>`。
- `runner.yaml` 的 `image` 保持 `ghcr.io/...:<version>` 默认引用，**不回填 digest**；
  内网换仓库 / 换镜像用部署侧 Helm values（`runners.imagePrefixMap` / `runners.imageOverrides`，
  execution §10），不改 yaml——改 yaml 会改变内容指纹，被迫升 version。

## 语义与坑

- **values 不再钉 digest**（2026-12-05 起）：`values.yaml` 的 server / mockLlm `digest` 默认空、
  按 tag 部署；个别要钉 digest 的部署，从对应版本的 Release 镜像清单取值填 `image.digest`
  （`_helpers.tpl` digest 优先的语义保留，供手工钉版）。
- **两套版本号各走各的**：平台 `vX.Y.Z`（chart + server/web 镜像）与 Runner `runner.yaml.version`
  （runner 镜像）互不引用——别再按平台 tag 给 runner 打号（v0.2.0 的 `argus-runner-*:0.2.0`
  装的是 endpoint-probe 1.0.3，教训）。
- **GHCR 包由 Actions 推送默认 internal（仅组织成员可拉）**，不会自动跟仓库公开；
  REST API 没有改可见性的端点（PATCH 404），要逐包在
  `github.com/orgs/ucm-system/packages/container/<name>/settings` → Danger Zone 手动改 Public，
  或在 org Settings → Packages → Package creation 改默认（只影响新包）。v0.2.0 实测翻过。
- **镜像名随 v2 更名是 `argus-*`**；改名/换代时旧 ghcr 路径停在最后版本不再更新——升级说明必须写。
- chart 版本没发过的号可以跳过（v0.1.3 从未发版，直接 0.1.3 → 0.2.0）；
  mock-llm 子 chart 的版本独立维护，别顺手改。
- 平台镜像**不打 `:latest`**（W-8）；tag 指向发布 PR 合入后的 main 提交（squash 或 rebase 均可）；后续 digest
  回填 PR 不追改 tag（v0.1.2/v0.2.0 同款口径）。
