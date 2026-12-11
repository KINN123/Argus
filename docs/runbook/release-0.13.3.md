# Argus v0.13.3

这一版是 **genet-deploy 1.0.12**（#306）：1.0.11 的预检回退路径在 values 声明
`huawei.com/Ascend910` 时被函数尾部 `&&` 链 + `set -e` 打成**静默 exit 1**（现场 Task
7 秒失败，无任何错误输出）；同时按产品口径**预检恒为 warn-only**（删除 block），修复
`AG_MODEL_PATH` 抓不到 `files:` 字面量 `\n` 脚本体、不再导出空值；POST body 改走 stdin。

## 镜像

完整镜像清单（平台 + 全部 Runner，含实测 index digest）由 release.yml 自动生成，见 GitHub Release
v0.13.3 的「镜像清单」段——清单是机器事实，runbook 不手工维护 digest 表。

本版 **Runner 版本变化（1 个，镜像随本版 tag 重建）**：

| Runner | 版本 |
| --- | --- |
| genet-deploy | 1.0.11 → **1.0.12** |

## 1. 预检恒为 warn-only（#306 A/B）

- 1.0.11 的启发式回退路径在 values 声明 `huawei.com/Ascend910` 时被函数尾部 `&&` 链 +
  `set -e` 打成静默 exit 1；1.0.12 告警链全部改 `if` 条件上下文、函数显式 `return 0`、
  调用点 `|| true`，杜绝无输出的静默退出（回归向量：锚点 + Ascend910 必须 exit 0）。
- `AG_DEPLOY_PRECHECK`（warn|block）整个删除：预检没有拦截权，缺 `service.role` /
  roles 无 ports 只 WARN 继续部署，由「deployed 但 endpoint 持续 pending」的节流告警
  与部署超窗兜底；旧 env 设置打一条废弃告警后被忽略（S11-S14 已改 warn 口径）。

## 2. 模型路径提取与 POST body（#306 C + stdin）

- `files:` 脚本体（YAML 双引号标量，换行 = 字面量 `\n`）先折成真实换行再跑 M1/M2
  启发式；引号包裹的 `"$MODEL_PATH"` 与 YAML 转义引号同样识别；解析不到模型路径时
  **不导出空 `AG_MODEL_PATH`**——空值也是「后到值」，会覆盖下游 Runner 缺省与用户
  Task env；缺路径时由下游给出明确的 VALIDATION_ERROR（回归向量 S20：现场 values →
  `AG_MODEL_PATH=/mnt/model/X`）。
- POST body 改走 stdin（`--data-binary @-`）：Windows ANSI 代码页会把 argv 里的
  非 ASCII 转成 GBK（Genet 400 invalid JSON 的真根因），且避开 100KB values（R11）
  经 argv 的单参数长度上限。

## 升级注意

1. **chart 版本 0.13.2 → 0.13.3**。server 与 mockLlm 的 `tag` 跟随 0.13.3（`digest` 保持空，按 tag 部署）。
2. **Runner**：genet-deploy 升到 1.0.12，镜像随本版构建；旧 Task 的 `1.0.11` 仍可解析（历史版本保留）。
3. **行为变化**：`AG_DEPLOY_PRECHECK=block` 不再生效（预检恒 warn-only）；依赖 block 硬拦的
   流程改由提交前自检（Runner description「写 values 的要点」）与 endpoint pending 告警兜底。
4. **数据库**：本版无新增迁移。
