# Argus v0.13.1

这一版是 **0.13.0 现场问题的批修版**：修掉部署/运行中暴露的几处链路问题——chart 字节配置渲染、
操作人 actor 前缀重复、aisbench 默认数据集目录、result.json 自报失败码被丢弃、Pod 异常归因兜底，
以及镜像选择器把 Harbor 构建缓存仓库当普通目录列出。

## 镜像

完整镜像清单（平台 + 全部 Runner，含实测 index digest）由 release.yml 自动生成，见 GitHub Release
v0.13.1 的「镜像清单」段——清单是机器事实，runbook 不手工维护 digest 表。

本版 **Runner 版本变化（2 个，镜像随本版 tag 重建）**：

| Runner | 版本 |
| --- | --- |
| aisbench-acc | 1.6.0 → **1.6.1** |
| aisbench-perf | 1.6.0 → **1.6.1** |

## 1. chart 字节配置渲染期校验（#296）

- `config.resultMaxBytes` 默认改纯数字 `104857600`（100 MiB）；chart 新增 `argus.bytes`，
  在 `helm template` 阶段把数字 / 纯数字字符串 / `100MiB` / `10GiB` 统一归一成纯字节数。
  非法值直接渲染失败，不再等 argusd 启动才报 config 解析错误。
- `envBytes` 防御部署工具多包的一层引号，错误文案列出允许写法；启动日志打印解析后的
  result/artifact/log segment 上限。
- `100MiB` 写法仍接受，已有 values 不用改。

## 2. actor 前缀归一（#297）

- `auth.NormalizeSubject` 在 dev/cookie/JWT/PAT 身份边界剥掉重复的 `user:`；`api.Actor/ActorFor`
  成为唯一加前缀点且幂等；`store.actorOf` 最后兜底并 WARN。
- PAT 新建/鉴权都使用裸 subject。
- 迁移 `0009_actor_prefix_cleanup` 清理历史 `user:user:*`（deploy_yaml_* / tasks / state_events /
  audit_log 等），并把 `api_tokens.user_sub` 归一成裸 subject。

## 3. aisbench 默认数据集目录（#298）

- `aisbench-acc` / `aisbench-perf` 的 `datasets_dir` 默认改 `/data/aisbench_configs/datasets`
  （chart 的 dataset 卷挂到 `/data`）；`/benchmark/...` 保留为旧平台兼容路径。
- description/README 明确数据集名必须写配置名（裸名 `gsm8k` 会 `UTILS-MATCH-001`）。
- `infer_datasets_root` 支持 `.../aisbench_configs/datasets → /data`；预检失败补充诊断。
- Runner 版本 1.6.0 → 1.6.1（镜像随本版构建）。

## 4. result.json 自报失败码（#295）

- `Result.Error` 改用 wire 形态（`Detail json.RawMessage`）：附录 A 允许的字符串 `detail`
  不再让整段 `json.Unmarshal` 失败；归类时归一成 `detail.message`，runner 自报的 `retryable` 保留。
- 失败归类反序列化失败补 WARN，不再静默。

## 5. Pod 异常归因兜底（#259）

- v0.13.0 已包含「K8sReason 优先于退出码」的修复；本版额外兜底：`JobFinished` 同时看
  `K8sReason` 与 message 前缀 `EXECUTOR_POD_ERROR`，避免控制器重启/Job 先删导致 K8sReason
  缺失时被残留 result.json 改写成 runner 自报码。

## 6. 镜像选择器：隐藏构建缓存仓库（#299）

- 新增 `AG_HARBOR_EXCLUDE_REPOSITORIES`（逗号分隔 glob，默认 `*/cache`，显式空串关闭）：
  构建缓存仓库在 limit 截断前剔除，不再淹没真实镜像；`/images` 新增 `excluded_count`，
  选择器提示「已隐藏 N 个构建缓存仓库」。
- 仓库树对齐 Genet：仓库名同时是其他仓库前缀时，节点保持 `type=image` 且带 children，
  前缀仓库仍可选择。
- 多级仓库名的 `/` 在 Harbor 路径里双重编码（`%252F`），修复 `.../repo/cache` 标签 404。

## 升级注意

1. **chart 版本 0.13.0 → 0.13.1**。server 与 mockLlm 的 `tag` 跟随 0.13.1（`digest` 保持空，按 tag 部署）。
2. **数据库**：新增迁移 `0009_actor_prefix_cleanup`，argusd 启动时自动执行；会清理历史
   `user:user:*` 并归一 `api_tokens.user_sub`。迁移只前向，建议升级前备份。
3. **Runner**：aisbench-acc / aisbench-perf 升到 1.6.1，镜像随本版构建；旧 Task 的 `1.6.0`
   仍可解析（历史版本保留）。
4. **aisbench 默认路径变化**：新建 Task 不传 `datasets_dir` 时默认 `/data/aisbench_configs/datasets`；
   仍按旧平台 `/benchmark/...` 挂载的集群请显式传 `datasets_dir`。
5. **镜像选择器**：默认隐藏 `*/cache` 仓库；要查看/选择构建缓存仓库时把
   `harbor.excludeRepositories` 设为 `[]`（或 env 设空串）。
6. **失败归因**：历史 `task_runners.error_code` 不回填；升级后新写入的失败才按新链路归类。
