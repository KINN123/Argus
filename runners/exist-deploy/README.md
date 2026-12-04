# exist-deploy（内置 deploy runner，D-79）

「已有服务」的接入动作由它承载：**不做任何部署**，只探 `{url}/models` 确认服务可达、
补全模型名，然后写 `deploy-state.json`（`phase=ready`，`pods` 为空）并导出四件套
（`AG_SERVED_URL` / `AG_SERVED_MODEL_NAME` / `AG_MODEL_PATH` / `AG_DEPLOY_REF`）。

- 不创建任何集群对象 → **不声明 `clean_runner`**（平台不注入 clean）；
- 可用性仍由 pre_check runner 判定（`endpoint-probe`）；
- 服务鉴权走 Task 级 secret `ENDPOINT_API_KEY`，**不进参数文件**（§12.4）。

## 输入（jsonl 单行）

```json
{"url":"http://10.0.0.10:8000/v1","model_name":"Qwen3-32B","model_path":"/models/Qwen3-32B","ready_timeout_seconds":120}
```

`url` 必填（`mock-deploy` 预设由 `AG_ENDPOINT_URL` 兜底）；`model_name` **给了直接用，
不校验 /models**（1.0.2：不是所有服务都实现 /models，可用性归 pre_check）——没填才取
`/models` 首项；`model_path` 是不透明字符串，平台不改写，可由 Task env `AG_MODEL_PATH`
兜底（参数优先；`mock-deploy` 预设给缺省 `/models/Qwen3-32B`——下游 tokenizer runner
靠导出的 `AG_MODEL_PATH` 找 tokenizer）。

探测分支（404 的语义随 model_name 是否已填而不同）：

| 探测结果 | `model_name` 已填 | `model_name` 未填 |
|---|---|---|
| 2xx | 就绪（不解析列表） | 就绪，取列表首项 |
| 404 | **视为就绪**（WARN：未实现 /models，信任已填模型名） | 快速失败 `DEPLOY_FAILED`（提示填 model_name，不白等窗口） |
| 401/403 | 立即失败 | 立即失败 |
| 连接拒绝 / 5xx | 窗口内退避重试 | 窗口内退避重试 |

## 另一个用途：平台目录服务的兜底探针

同一镜像支持列目录模式（D-81）：

```bash
/runner/run.sh --list-models /mnt/probe
# → AG_MODELS_JSON:["Qwen3-32B","Qwen2.5-7B"]
```

平台在「argusd 本地目录不可用」时用它起一次性 Job 列举 `/models` 挂载下的子目录名，
所以内网只需要拉这一个镜像（不再依赖外网 `alpine`）。

## 退出码

| 码 | 含义 |
|---|---|
| 0 | 已接入（`phase=ready`） |
| 1 | 超窗未就绪 → `DEPLOY_BLOCKED(reason=timeout)` |
| 2 | 参数错误 / 鉴权失败（401/403）/ 未填 model_name 且服务未实现 `/models` → `DEPLOY_FAILED` |

## 构建

```bash
cd runners/exist-deploy
docker build -f build/Dockerfile -t ghcr.io/ucm-system/argus-runner-exist-deploy:<version> .
```

`mock-deploy` 是本 Runner 的预设条目（逻辑同源；1.2.5 起恢复**独立镜像**，见 `runners/mock-deploy/`）。
