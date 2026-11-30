# exist-deploy（内置 deploy runner，D-79）

「已有服务」的接入动作由它承载：**不做任何部署**，只探 `{url}/models` 确认服务可达、
校验/补全模型名，然后写 `deploy-state.json`（`phase=ready`，`pods` 为空）并导出四件套
（`AG_SERVED_URL` / `AG_SERVED_MODEL_NAME` / `AG_MODEL_PATH` / `AG_DEPLOY_REF`）。

- 不创建任何集群对象 → **不声明 `clean_runner`**（平台不注入 clean）；
- 可用性仍由 pre_check runner 判定（`endpoint-probe`）；
- 服务鉴权走 Task 级 secret `ENDPOINT_API_KEY`，**不进参数文件**（§12.4）。

## 输入（jsonl 单行）

```json
{"url":"http://10.0.0.10:8000/v1","model_name":"Qwen3-32B","model_path":"/models/Qwen3-32B","ready_timeout_seconds":120}
```

`url` 必填（`mock-deploy` 预设由 `AG_ENDPOINT_URL` 兜底）；`model_name` 缺省取服务端 `/models` 首项；
`model_path` 是不透明字符串，平台不改写。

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
| 2 | 参数错误 / 鉴权失败（401/403）/ `model_name` 不在列表 → `DEPLOY_FAILED` |

## 构建

```bash
cd runners/exist-deploy
docker build -f build/Dockerfile -t ghcr.io/ucm-system/argus-runner-exist-deploy:0.4.0 .
```

`mock-deploy` 复用本镜像（预设条目，见 `runners/mock-deploy/`）。
