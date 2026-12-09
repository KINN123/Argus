# tool/ 来源与本地改动

本目录是外部仓库 **`aisbench_auto_tools_prefix`** 的只读 vendored 副本，
用作 `aisbench-perf` 的 **prefix（UCM 前缀缓存命中率）路径**实现。

## 来源

| 项 | 值 |
|---|---|
| 上游仓库 | `ssh://git@szv-open.codehub.huawei.com:2222/innersource/UnifiedCache_G/Contribute.git` |
| 上游分支 | `personal_jenkins_dxlong` |
| 上游目录 | `Jenkins-K8s/aisbench_auto_tools_prefix` |
| 本地快照来源 | `D:\code\argus\Contribute\Jenkins-K8s\aisbench_auto_tools_prefix`（同 a 平台仓库工作副本） |
| 引入方式 | 目录整体复制；**不 clone**（镜像构建期不联网拉源码，见 `build/Dockerfile`） |
| 上游调用方 | `K8s-Prefix-AISBench-Test.Jenkinsfile` → `python3 prefix_bench.py --rounds '<JSON>'` |

## 文件清单

| 文件 | 作用 | 本地改动 |
|---|---|---|
| `prefix_bench.py` | 主入口：参数解析、双阶段（warmup → full）执行、多轮 `--rounds` | **改**（见下表） |
| `dataset_generator.py` | 纯随机 token 前缀数据集生成（不依赖 GSM8K 题库） | 未改 |
| `hit_rate_collector.py` | 抓 vLLM `/metrics` 的 `prefix_cache_*` 计数器差分算命中率 | **改** |
| `result_writer.py` | AISBench 日志 → 指标解析；CSV/JSONL 写出 | **改** |
| `config.py` | 默认配置（全部可被 CLI 覆盖） | 未改 |
| `default_api.py` | AISBench 模型配置模板 | 未改 |
| `requirements.txt` | 上游声明的依赖 | 未改 |
| `README.md` | 上游原始说明（保留作对照，不等于本 Runner 的行为） | 未改 |

## 本地改动（逐条）

> 原则：**只修「会让结论失真或让平台误判」的缺陷**，不改工具的口径与算法。
> 每条都对应一处可复现的失败，改动点用 `# [argus-local]` 注释标在原处。

### 1. `aisbench` 失败被吞掉 → 平台误判成功（`prefix_bench.py`）

上游用 `os.system(aisbench_cmd)` 跑 ais_bench，只打一条 warning 就继续：

```python
ret = os.system(aisbench_cmd)
if ret != 0:
    logger.warning(f"AISBench warmup phase returned exit code: {ret}")   # 然后照样往下走
```

而 `main()` 恒 `return 0`。后果：ais_bench 崩了、服务 502 了，Runner 仍然是 **exit 0**，
平台记 `succeeded`，`result.json` 里是一排 `-1`。这违反 §5.8「必须通过退出码表达结果」。

**改法**：`run_single_round()` 返回该轮的执行结果（`ok` / `phase` / `returncode`），
`main()` 汇总：任一轮 ais_bench 非零退出 → 进程退出码 **1**（业务失败）。
参数/依赖类错误（数据集生成失败、work_path 不可写）→ 退出码 **2**（§5.8）。

另外命令尾部的 `2>&1 | tee aisbench.log` 取的是 **tee** 的退出码而不是 ais_bench 的，
上游连钱不够都看不到。改用 `bash -o pipefail` 包一层，退出码归 ais_bench。

### 2. `aisbench.log` 追加不截断 → 多轮指标串台（`prefix_bench.py` / `result_writer.py`）

上游命令是 `... | tee aisbench.log`（追加），而 `parse_aisbench_log()` 每次读**整个**文件：

- 第 2 轮的 warmup 会读到第 1 轮 full 阶段的指标；
- 每轮 full 阶段的数字其实混入了前面所有轮次的日志。

**改法**：每次 `os.system` 执行前截断 `aisbench.log`（`> aisbench.log`），
解析只针对本次执行。`aisbench_all.log` 仍保留全量历史用于审计。
解析后即刻 `archive_log()` 归档，保证每轮每阶段都有一份可回溯的原始日志。

### 3. 命中率缺失被写成 0.0 → 伪造数据（`hit_rate_collector.py` / `result_writer.py`）

上游在两种「不知道」的情况下都返回 `0.0`：

```python
hbm_rate = hits / queries if queries > 0 else 0.0        # queries==0 → 0% 命中
agg_hbm_rate = ... if agg_queries_hbm > 0 else 0.0
```

而且 `/metrics` 抓不到时 `_fetch_metrics` 返回 `""`，`snapshot()` 得到空 dict，
下游一路 `0.0`。**0% 与「没有数据」是两个结论**：前者会让「前缀缓存完全不生效」
这种结论凭空出现。§5.9 与 D-74 都要求宁可缺数不可编数。

**改法**：
- `compute_hit_rate()` 对 `queries == 0` 返回 `None` 而不是 `0.0`；
- 增加 `available` 标志与 `reason`（如 `no_metrics_endpoint`、`queries_zero`）；
- `build_result_row()` 写 `""`（CSV）与 `null`（JSONL），不写 `0.0`；
- 平台产物 `result.json` 里对应指标**整条不出**，原因进 `notes`。

### 4. 性能指标缺失的哨兵值 `-1` → 会被当成真实数字（`result_writer.py`）

`parse_aisbench_log()` 把所有没解析到的指标默认成 `-1`，随后原样进 CSV/JSONL。
下游做聚合/画图时 `-1` 是一个合法数值，会污染均值。

**改法**：缺省值改 `None`；CSV 写空串、JSONL 写 `null`。
平台侧映射时 `None` 的指标不出 `result.json`，并在 `notes` 里说明缺哪几项。

### 5. `archive_log`/`_fetch_metrics` 里 `os.system` 拼串（`result_writer.py` / `hit_rate_collector.py`）

`os.system(f"cp {source_log} {log_dir}")` 与 `shell=True` 拼 curl 命令：路径含空格即失败，
且 `sleep 3s` 被硬编码进抓取命令（每次抓 `/metrics` 都白等 3 秒）。

**改法**：`cp` 改 `shutil.copy2`；curl 改 `subprocess.run` 参数列表（不经 shell），
移除硬编码 `sleep`（重试间隔由调用方控制）。

### 6. 模型配置目录不存在时仍软链 → 整个 Runner 崩（`prefix_bench.py`）

`modify_aisbench_api()` 找不到 `<work_path>/ais_bench/benchmark/configs/models/vllm_api`
时只打一条 `warning`，紧接着照样 `os.symlink(...)` 到那个不存在的目录，必然
`FileNotFoundError` 把整个进程打挂——连已经跑完的轮次结果都写不出来。

真实场景必现：平台 Job 的根文件系统只读，`work_path` 是运行期新建的空目录，
这一层目录**一定**还不存在（旧平台能跑是因为镜像里预置了 `/benchmark/ais_bench`）。

**改法**：`os.makedirs(target_config_dir, exist_ok=True)`，然后软链。

### 7. 软链失败即崩溃 → 改为硬拷贝兜底（`prefix_bench.py`）

`symlink_force()` 对 `OSError` 零兜底。软链在这里只是**省空间**的手段（把生成的模型
配置和数据集接进 ais_bench 的工作树），不是语义要求；但会失败的环境确实存在：
Windows 非管理员（`WinError 1314`，创建符号链接需要特权）、容器挂载策略限制等。

**改法**：软链失败时 `logger.warning` + `shutil.copy2` 兜底。真容器（Linux、root 或
普通用户均可建软链）走原路径，行为不变。

### 8. 命中率 `None` 在表格格式化处抛 `TypeError`（`hit_rate_collector.py`）

第 3 条把「采不到」从 `0.0` 改成 `None` 之后，`print_hit_rate_table()` 里的
`f"{value:.2%}"` 会在 `None` 上直接抛 `TypeError`；而 `aggregated` 为空 dict 时
`agg["hbm_hit_rate"]` 是 `KeyError`。两条都会在「服务没有 `/metrics`」这个**最常见**的
异常场景下把 Runner 打挂——本该是「照常出性能数据、命中率标 N/A」。

**改法**：`_pct()` 把 `None` 渲染成 `N/A`（不是 `0.00%`），所有取键改 `.get()`；
表格后追加一行 `[hit-rate] 命中率未采集：<reason>`，让读表的人知道为什么是 N/A。

### 9. `os.system` 阻塞到底 → 超时杀不掉工具（`prefix_bench.py`）

`_run_aisbench()` 用 `os.system(cmd)` 执行 ais_bench。`os.system` 内部是阻塞的
`waitpid`，**父进程收到 SIGTERM 后仍要等子进程退出才肯死**。于是 `run_timeout` 到点、
`run_perf.py` 把整个进程组杀掉时，`prefix_bench.py` 会挂在 ais_bench 上继续跑。

实测：`run_timeout=2`、桩 ais_bench 睡 30s → 实际 32s 才结束（超时日志打了，进程还在）。

**改法**：改成 `subprocess.Popen(..., shell=True)` + `wait()`，SIGTERM 立即生效；
`finally` 里补 `terminate()` 兜底。配合 `run_perf.py` 的进程组终止，超时真正生效。

## 未改动但需要知道的既有行为

- **`temp_api.py` 写到 `os.getcwd()`**：工具在**当前工作目录**生成模型配置再软链进
  `work_path`。镜像里 `/runner` 只读，所以 `run.sh` 必须 `cd` 到可写目录
  （本 Runner 用 `$AG_OUTPUT_DIR/.cwd`）后再调 `prefix_bench.py`。
- **`host_ip` 必须是合法 IPv4/IPv6**：AISBench 自己校验。容器内访问 `host.docker.internal`
  这类主机名不合法，必须同时给 `--url`。本 Runner 的 `run_perf.py` 已负责从
  `AG_SERVED_URL` 拆出合法 host 与完整 URL 两路（主机名时 `host_ip` 用 `127.0.0.1` 占位）。
- **`work_path` 必须可写**：工具会往 `<work_path>/ais_bench/...` 写模型配置与数据集软链。
  平台 Job 根文件系统只读，本 Runner 默认指到 `$AG_OUTPUT_DIR/prefix_out/work`。
- **`--num-warmups` 现在可关**：本地已把该开关从硬编码改为 CLI 参数（`--num_warmups`），
  传空串即完全不传该 flag（旧版 ais_bench 不认它，见上游 FAQ #2）；
  默认 `"0"` 与旧平台一致。`run_perf.py` 里 perf 模式同理：`num_warmups < 0` 则不传。
