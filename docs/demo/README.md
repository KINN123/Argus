# TestPlane · 演示截图

**01–09 是真实后端 + 真实 kind 集群数据**；**10–14 带 `-mock` 后缀，是用 mock 数据截的**（只展示形态，不代表真实执行）；**20–21 是用户头像组件与顶栏用户菜单的预览**。文件名与下表**一一对应**，改文件名必须同步本表。

| 文件 | 界面 | 数据来源 | 这一屏要证明什么 |
|---|---|---|---|
| `01-home.png` | 概览 | 真后端 | 圣杯三列（左 240 / 主内容自适应 / 右 288）；关键数字 30px `tabular-nums`；页头无「新建 Run」 |
| `02-runs.png` | 运行列表 | 真后端 | 列表工具条里是「筛选本页 Run」（不是全局搜索）；右栏给终态语义 |
| `03-run-succeeded.png` | Run 详情（成功） | 真后端 | 执行链路横向 + Task/Attempt 表 + 日志 + 右侧 SSE 事件流 |
| `04-retry-dialog.png` | 重试预览 | 真后端 | 复用/重跑/不可复用三段；失败项带 `failure.code`；确认后建**新 Run**（`retry_of`） |
| `05-report.png` | 报告页 | 真后端 | `report.json` 的 counts / Task 明细 / 失败清单 |
| `06-clusters.png` | 集群与队列 | 真后端 | 平台槽位 vs Volcano；队列 `reason` 是 PodGroup 原文；`available=false` 有降级卡片 |
| `07-admin.png` | 管理台 | 真后端 | 四个 Tab；Secrets 只登记引用不显示值；Audit 记录写与拒绝 |
| `08-run-deploy.png` | Deploy 形态的 Run | 真后端 | 两根轴（helm `status` + `endpoint.status`）；「ready 只是地址解析完成」 |
| `09-submit.png` | 提交 | 真后端 | Deploy 卡片显式存在；不部署时填 `url`/`model_name`/`model_path`；环境变量区 |
| `10-deploy-logs-mock.png` | Deploy 日志（单 Pod） | mock | Pod 页签、`next_offset` 续读、`gaps` 显式「此处不连续」 |
| `11-deploy-logs-multi-pod-mock.png` | Deploy 日志（PD 分离 4 Pod） | mock | 多 Pod 页签 + gap 标记 |
| `12-three-columns-1280-mock.png` | 1280 三列 | mock | 页头分隔线正对 240 / vw−288，三列等高 |
| `13-two-columns-900-mock.png` | 900 收右栏 | mock | 768–1024 隐右栏，左栏仍钉住 |
| `14-stacked-480-mock.png` | 480 堆叠 | mock | <768 单列 + 抽屉导航 |
| `20-bot-avatars.png` | 用户头像（GrotBot 风格） | 组件预览 | 渲染器照搬 BotStyle Studio（viyozc，Apache-2.0）：用户名哈希从 12 套原版预设里确定性选一套（形状/配色/眼睛几何照搬），同一用户稳定 |
| `21-user-menu-avatar.png` | 顶栏用户菜单 | mock | 26px 头像 + 角色徽章；下拉里 36px 头像、身份来源与 groups 排障 |

> 截图里的 Run ID（`r-20261105-*`）是当次演示的真实记录，集群重置后无法复现；看形态而非复现数据。

## `20–28 ux-*`：体验优化后的关键页（mock，1440 宽）

`20–26` 由 `web/tests/ux-screenshots.spec.ts` 生成（每个页面还另截 1280 / 1920 两档，落在 `web/.data/ux-overhaul/`，不入库）；`27–28` 由 `ux-runner-input-editor.spec.ts` 的完整 Runner 卡片与展开弹窗截图生成。入库副本给 PR 评审肉眼复核用，改了对应页面就重跑并换掉。

| 文件 | 界面 | 这一屏要证明什么 |
|---|---|---|
| `20-ux-overview.png` | 概览 | KPI 四卡 + 「更新于」小字 + 页头刷新；Task 表行可点、名称主行 + ID 副行、等宽进度 `E/T` + 细条 |
| `21-ux-detail-success.png` | Task 详情 · 成功（结果页签） | 结论 + 主动作「查看报告」+ 计数条 + runner 结果 + 产物下载；页头标题是 Task 名，ID 可复制 |
| `22-ux-detail-failed.png` | Task 详情 · 失败（结果页签） | 「测试 runner「…」失败」+ 影响 + 下一步，主动作「查看失败日志」 |
| `23-ux-detail-exec.png` | Task 详情 · 执行细节（深链 `?tab=detail`） | 执行概览卡：统计条 + attempt 胶囊 + 管道时间线（连接线分"已走过 / 未走到"）；失败任务默认选中失败的 runner → 日志面板直接可见 |
| `24-ux-runners.png` | Runner 目录 | 名称格 = 显示名主行 + mono 名副行，整格可点开抽屉 |
| `25-ux-clusters.png` | 集群与队列 | 平台槽位四瓦片 + 用量条 + 「更新于」与刷新 |
| `26-ux-submit.png` | 提交 Task | ① 服务来源 ② 测试配置（JSONL 结构化 / 原始双模式、多记录与必填字段）③ 高级配置 + sticky 提交检查 |
| `27-ux-runner-input-compact.png` | 完整 Runner 输入卡片 | 普通参数两列、字段名与控件同行，object/array 两行 JSON 编辑区；问号说明与可选字段删除 |
| `28-ux-runner-input-expanded.png` | Runner 输入展开弹窗 | 一条记录一行、参数逐列、列宽下限与横向滚动；可切原始 JSONL，编辑同步同一提交原文 |

## 怎么重新生成

```powershell
# 1) 布局审计（DOM 实测，不是"看着像"）
$env:DEMO_BASE='http://127.0.0.1:<port-forward>'
cd web; node tests/layout-audit.mjs      # 期望 35/35（另含"页头分隔线只能是 240 / vw-288"）

# 2) 真后端截图 + 录屏（需要 demo 数据：成功 / 失败 / deploy 各一个 Run）
$env:DEMO_RUNS='{"green":"r-...","red":"r-...","deploy":"r-..."}'
$env:DEMO_OUT='..\.data\demo\shots'
node tests/demo-capture.mjs

# 3) 20–28 ux-*：mock、三档宽度，断言无横向溢出 / 无脚本错误；入库副本取 1440
pnpm exec playwright test tests/ux-screenshots.spec.ts
pnpm exec playwright test tests/ux-runner-input-editor.spec.ts --grep "六种参数类型|展开表格"
Copy-Item .data\ux-overhaul\overview-1440.png ..\docs\demo\20-ux-overview.png   # 其余六张同理
Copy-Item .data\ux-overhaul\runner-structured-compact.png ..\docs\demo\27-ux-runner-input-compact.png
Copy-Item .data\ux-overhaul\runner-input-expanded.png ..\docs\demo\28-ux-runner-input-expanded.png
```
