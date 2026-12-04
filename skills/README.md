# Agent Skills

动手型技能（SKILL.md，含 frontmatter 可被 agent 工具直接加载；人也能当 checklist 读）。
契约与规格的**权威源**不在这里——`design/`（唯一规约）、`server/api/openapi.yaml`（唯一机读契约）、
`docs/agents/argus-playbook.md`（Agent 操作手册）。技能只收录「照着做」的路径与实测过的坑。

| 技能 | 什么时候用 |
|---|---|
| [`argus-submit-task`](argus-submit-task/SKILL.md) | 要在平台上提交/跟踪一个评测 Task（UI 或 API），分清 PAT、Runner Secret 与输入双模式 |
| [`argus-develop-runner`](argus-develop-runner/SKILL.md) | 要开发/适配/修改一个 Runner（runner.yaml、环境变量、退出码、非空产物、版本钉死与真实测试入口） |
| [`argus-local-dev`](argus-local-dev/SKILL.md) | 本地 kind 的 Kustomize/Helm 分路、标准重灌、条件化排障、Go/Playwright 测试 |
| [`argus-release`](argus-release/SKILL.md) | 要发一个 vX.Y.Z 版本（chart → 线性 PR → tag → 镜像 → digest → Release） |

## 使用约定

- 技能内容与权威源冲突时，**以权威源为准**并回来修技能（技能是索引 + 坑实录，不是规格）。
- 每条坑必须是实翻过的车或实证过的命令；纯推断的内容不要写进来。排障处理要写明触发条件，
  不把某次事故扩大成所有环境的通用结论。
- 命令必须对照现行脚本、workflow 或 `package.json`；不要写猜测命令，不钉会随用例增长的固定测试数。
  技能应保持跨机器可执行：不写个人绝对路径、内部 registry 或会误伤他人进程的清理命令。
- 改了平台行为（契约/部署形态/发布流程）的 PR，**顺手核对受影响的技能**——它们比 runbook
  更容易被 agent 读到。
