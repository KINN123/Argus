---
name: argus-release
description: Argus 发版流程——chart 版本三件套、tag 触发多架构镜像工作流、digest 回填与钉优先语义、GHCR 包可见性 internal 坑、draft Release 自动生成与 Release Note 规范。
---

# 发版流程（vX.Y.Z）

## 五步（沿 v0.1.2/#85、v0.2.0/#106 实证流程）

1. **发布 PR**（main 有分支保护，只走 PR；允许 squash 或 rebase，二者都保持线性历史，不开 merge commit）：
   - `deploy/charts/argus/Chart.yaml`：`version` 与 `appVersion` 一起改（只改一个是历史事故源）；
   - `deploy/charts/argus/values.yaml`：主镜像 `tag` 改到新版本；**digest 不动**（还没有的值不能先写）；
   - `docs/runbook/release-X.Y.Z.md`：发布说明（镜像表 digest 留占位）；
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
   `.github/workflows/release.yml` 自动发 **3 镜像 × amd64/arm64**（server、web、mock-llm）。
   mock-llm 的构建上下文是**上游 GPT-Zero 直链**（D-85）：ref 钉在
   `deploy/docker/mock-llm-upstream.ref`（单行 tag），要升 GPT-Zero 版本就在发版 PR 里改这一个文件。
   **Runner 镜像不由平台 release 构建**：`runners/**` 变化由 `.github/workflows/runner.yml`
   独立发布，tag 取该目录 `runner.yaml.version`（加 runner 不用改任何 workflow）；
   release-notes job 会**逐一验证**每个 Runner 镜像在 GHCR 上存在并把 index digest
   写进镜像清单——runner.yml 没发出来的版本会直接卡住发版。
   构建策略（2026-11-27 起）：**双 job 原生 runner，不走 QEMU**——amd64 腿 `ubuntu-latest`、
   arm64 腿 `ubuntu-24.04-arm`（public 仓库免费）各自 `push-by-digest`，`merge` job 用
   `imagetools create` 合 manifest list 并打 tag。`platforms` 输入单平台时 verify 只校验请求的平台。
   **打 tag 前自检**：`runners/*/runner.yaml` 当前的每个 `version` 在 GHCR 都已有镜像
   （`docker buildx imagetools inspect ghcr.io/ucm-system/argus-runner-<name>:<version>`）——
   没有的先 dispatch runner.yml 补发，否则 release-notes 验证会卡住发版。
3. **提取 digest**：merge job 的 job summary 直接给出 index digest，`release-notes`
   job 会把它自动汇进 draft Release 的镜像清单与 artifact（`release-notes-vX.Y.Z`）；
   人工复核仍用 `docker buildx imagetools inspect ghcr.io/ucm-system/argus-<name>:<tag>`
   对 index digest 一致。
4. **digest 回填 PR**（沿 #89/#107 模式）：`values.yaml` 钉 argus-server 与 **mockLlm** 两个 index digest +
   发布说明镜像表补全 server / web / mock-llm 三个 digest。
5. **GitHub Release**：tag push 后 release.yml 的 `release-notes` job 自动建
   **draft Release**（骨架 + 机器生成的完整镜像清单，规范见下节）。发版人补全三个
   TODO 段（主题 / 主要变更 / 升级注意）、标题改成 `vX.Y.Z · 主题一 / 主题二`，
   **删光所有 TODO 提示**后 publish：`gh release edit vX.Y.Z --draft=false`。

## Release Note 规范（合入即生效；v0.6.0 是反面教材）

**骨架与镜像清单由 release.yml 自动生成，不许手写**：四段式 `主题 / 主要变更 /
镜像清单 / 升级注意`。镜像清单是机器事实——平台镜像带 merge job 实测的 index
digest；Runner 镜像逐行完整 ref **且带实测 index digest**（release-notes job
逐一验证过存在，不是从 yaml 读出来就完事；口径同 runner.yml：目录名 = name，
有 `build/Dockerfile` 才算发布镜像）。发页 run 的 job summary 与 artifact
`release-notes-vX.Y.Z` 有同款清单，发布前逐行核对。

红线（每条都翻过车）：

1. **清单必须完整、必须是完整 ref**：平台镜像 + 全部 Runner 一个不落，Runner 一行一个
   `ghcr.io/ucm-system/argus-runner-<name>:<version>` 且带 index digest。禁止
   `agentx@1.0.19` 这种散文简写、禁止只列平台镜像不列 Runner（v0.6.0 翻车点）。
2. **Runner 版本一律取 `runner.yaml.version`**，不许跟平台 tag 套号（v0.2.0 教训：
   `argus-runner-*:0.2.0` 装的是 endpoint-probe 1.0.3）。
3. **平台镜像必须带 index digest**（发布即钉，digest 回填 PR 用同一份值）。
4. **正文自包含**：四段是主体，不能一句「完整说明见 docs/runbook/…」把正文挂到
   runbook 了事（v0.6.0 翻车点）；runbook 只放展开细节，发布说明要能独立读。
5. **补发/重跑不重建 draft**（release 已存在即跳过）——清单以 run 页 job summary 与
   artifact 为准，别凭记忆改。
6. 带着任何 TODO 提示不许 publish。

## Runner 发版（与平台发版各自独立）

- 触发：改了 `runners/<name>/**` 合入 main → `runner.yml` 自动发 `argus-runner-<name>:<runner.yaml.version>`；
  手工补发用 workflow_dispatch（可指定 Runner 与平台）。
- **改内容必须升 `runner.yaml.version`**（含 description/placeholder/display_name）——
  同 `name@version` 的内容一致性由**注册表**在 argusd 启动时把关（`RUNNER_VERSION_PINNED`，§5.7，
  指纹 = runner.yaml + entry 文件）。CI 里**没有**镜像字节级的钉死闸（2026-12-04 教训：
  基础镜像漂移会让内容未变的重建永远过不了闸，卡死发版）；重跑 workflow 会用新构建覆盖
  `:<version>` tag，生产按 release notes 里的 digest 钉。
- 镜像 tag 只有一个：`:<runner.yaml.version>`，不打 `:latest`（W-8），也不打 `:sha-<12>`。
- `runner.yaml` 的 `image` 保持 `ghcr.io/...:<version>` 默认引用，**不回填 digest**；
  内网换仓库 / 换镜像用部署侧 Helm values（`runners.imagePrefixMap` / `runners.imageOverrides`，
  execution §10），不改 yaml——改 yaml 会改变内容指纹，被迫升 version。

## 语义与坑

- **digest 优先于 tag**（`_helpers.tpl`：digest 非空就用 digest）——回填前 release values
  部署的仍是上一个 digest，别在那个窗口用生产 values。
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
