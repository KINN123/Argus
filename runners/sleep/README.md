# sleep —— 定时等待（空跑）

什么都不做的 test Runner：睡满 `duration_seconds` 后直接成功。不发请求、不碰服务
端点、无集群副作用；唯一产物是平台契约要求的最小 `result.json`（`metrics` 为空数组，
D-74：role=test 三选一产物至少其一非 0 字节——全空会被判 `RESULT_MISSING`）。

## 用途

- 验证 Task 状态机 / 超时（`RUNNER_TIMEOUT`）/ 取消链路：给一个可精确预期时长的空负载。
- 编排调试与占位：在两个有副作用的 runner 之间人为拉开时间间隔。

## 参数（JSONL，input_format=jsonl）

| 字段 | 类型 | 缺省 | 说明 |
|---|---|---|---|
| `duration_seconds` | integer | `0` | 等待时长（秒），`0` = 立即成功。空输入合法（全走缺省）。上限由平台 Task 级 `timeout_seconds` 管辖，本 Runner 不另设上限。 |

placeholder（复制进 UI 即可过校验，D-67 单行 JSON 对象）：

```json
{"duration_seconds":60}
```

## 行为与契约

- 输入三通道（§5.3）：`--params-file` > `$AG_PARAMS_FILE` > `/workspace/input/params.jsonl`；
  逐行 JSON 对象，未声明字段从严拒绝（退出码 2），多行后面的值覆盖前面。
- 长睡按 ≤30s 分片，每片落一行心跳日志（`logs/sleep.log`），便于区分「在睡」与「挂死」。
- 退出码（§5.8）：`0` 成功；`2` 参数/输入错误（负数、浮点、布尔、未声明字段）。
- 导出/消费：无（`exports: []`、`consumes: []`）；`endpoint_exclusive: false`——不独占任何端点。

## 版本与发布

- 镜像 `ghcr.io/ucm-system/argus-runner-sleep:<runner.yaml.version>`，CI（runner.yml）在
  `runners/**` 变化时按 `runner.yaml.version` 自动构建发布（§6.2）。
- 任何内容变化（含本 README 之外的 `runner.yaml` 描述）都必须 bump `version`——注册表按
  name+version 钉内容 sha，同版本不同内容启动即拒（`RUNNER_VERSION_PINNED`）。

## 本地验证

离线冒烟（宿主直跑，需要 bash + jq）：

```bash
bash runners/sleep/tests/smoke.sh
```

容器内联调（无需集群）：

```bash
cd runners/sleep
docker build -f build/Dockerfile -t argus-runner-sleep:dev .
docker run --rm -u "$(id -u):$(id -g)" \
  -e AG_OUTPUT_DIR=/tmp/out -e AG_TASK_ID=local \
  -v "$(pwd)/.tmp-out:/tmp/out" \
  argus-runner-sleep:dev --params-file /dev/stdin <<< '{"duration_seconds":3}'
cat .tmp-out/result.json   # status=succeeded、metrics=[]
```

平台侧验收（注册表加载契约测试）见 `skills/argus-develop-runner/SKILL.md` 的验收动线：
重启 argusd → `GET /api/v1/runners` 出现 `sleep:1.0.0` → `POST /tasks?dry_run=true` → 小参数真提交。
