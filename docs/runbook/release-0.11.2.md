# Argus v0.11.2

这一版是 **0.11.1 之后的第二轮部署测试反馈修复版**（#244/#245/#246/#247）：平台侧补「容器 CWD 约定」「池 selector 提示可见性」两个观测/执行层缺陷，新增 runner 级 env 契约，genet-deploy 的部署空转问题在提交侧即被拦截。平台三件除上述修复外无行为变化。

## 镜像

完整镜像清单（平台 + 全部 Runner，含实测 index digest）由 release.yml 自动生成，见 GitHub Release
v0.11.2 的「镜像清单」段——清单是机器事实，runbook 不手工维护 digest 表。

本版 Runner 版本变化：
- `genet-deploy` **1.0.5 → 1.0.6**（values 预检 + 内置 values-check 解析器 + endpoint pending 节流告警，#244）；
- 其余 Runner 沿用各自 `runner.yaml.version`，本版无内容变化（`aisbench-prefix 0.2.8` / `aisbench-sla 0.8.2` 已随 0.11.1 发布）。

## 1. 容器 CWD 固定 /tmp（server，#245）

只读根文件系统下容器未设 `WorkingDir`，CWD 落到镜像默认（只读）——会往 CWD 写相对路径的第三方工具（现场：aisbench-acc / mmengine `mkdir_or_exist('tmp/')`）抛 EROFS，线程池里的异常主进程不退出，Job 永久 Running 占住并发配额（现场 47 分钟）。现在执行层显式 `WorkingDir: /tmp`（`HOME=/tmp` 只是环境变量，相对路径解析看 CWD）；runner-design.md 把「CWD=/tmp 可写、runner 不得依赖 CWD 之外的可写性」写成显式约定。

## 2. genet-deploy values 预检 + 解析器（genet-deploy 1.0.6，#244）

values 缺 `service.role` 时 Genet 不会生成 `<release>-api` Service，endpoint 永远 pending，部署空转到 72h 超窗（现场空转 75 分钟）。现在 POST 之前预检：stack 缺 `service.role`、roles 无任何 ports → `exit 2` + `DEPLOY_FAILED`（写明原因与修法）；预检由构建期编译进镜像的 `values-check`（Go YAML 子集解析器，纯标准库、构建期自检门）做精确解析——行级启发式的三条误放行路径（嵌套 annotations.role、块标量里的 role 字样等）收口，解析不了的形态回退启发式；podsPerInstance>1 共端口、engine/prefill/decode 未声明 Ascend910 打 WARN；轮询期 endpoint 持续 pending 超 10 分钟开始节流告警（此前全程静默）。

## 3. runner 级 env（server 契约新增，#246）

`runners[]` 增加可选 `env`（map）：只对本行生效，优先级 **平台 `AG_*` 强制注入 > `runners[].env` > task `env` > 上游 exports > runner.yaml EnvDefaults**。现场：aisbench-perf 与 aisbench-acc 需要不同的 `AG_MODEL_PATH`，此前只能拆 Task、各重新部署 20~40 分钟。键不得用 `AG_` 前缀（平台保留，提交期拒绝：`RESERVED_ENV_PREFIX`）；类型失配类报错补可操作提示（#238）。三处同步：openapi `RunnerSpec`、execution.md §2.1 优先级表、07-api runners[] 字段清单。

## 4. 池 selector 提示可见性（server/web，#247）

`observe.k8s.poolNodeSelector` 留空时自动识别会把非池节点圈进来（现网：7 台节点、物理/可调度放大 6 倍、多出一种 GPU），`selector_warning` 此前埋在折叠 details 里没人看见。现在文案带自动识别到的节点数与可行动配置指引，并在设备瓦片上方以 warn Banner 展示（mismatch 的原因与数字同屏）。

## 升级注意

1. **chart 版本 0.11.1 → 0.11.2**。server 与 mockLlm 的 `tag` 跟随 0.11.2（`digest` 保持空，按 tag 部署）。
2. **genet-deploy 1.0.6**：提交体 `runners[].version`（deploy 块 `version`）指到 1.0.6 才有 values 预检；旧版本对缺 `service.role` 的 values 仍会空转。
3. **runner 级 env**：提交体 `runners[].env` 键不得以 `AG_` 开头（平台保留，提交期拒绝：`RESERVED_ENV_PREFIX`）；`AG_MODEL_PATH` 等仍可用，但注意平台/exports 注入的优先级更高——只对本行生效、压过 task `env`。
4. 升级后所有 runner Pod 的 CWD 固定为 `/tmp`（可写）；此前依赖「CWD 恰好可写」的 runner 不受影响，依赖「CWD 是镜像默认值」的非常规用法需自查。
