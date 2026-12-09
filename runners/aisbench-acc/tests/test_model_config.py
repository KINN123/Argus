"""验证 render_model_config 生成的 .py 可被 exec，且关键字段正确。

覆盖三个曾经真实踩过的坑：
1. `type=vllm_api_stream_chat`（裸名字）→ exec 时 NameError
2. `type='vllm_api_stream_chat'`（字符串）→ registry 里查不到 → KeyError
   正解：`type=VLLMCustomAPIChat`（类对象，与 ais_bench 官方配置一致）
3. 文件名必须等于 `--models` 传的值，否则静默回落到包自带默认配置（localhost:8080）
"""
import os
import sys
import types

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
import run_acc  # noqa: E402


def _install_stub_modules():
    """宿主机没有 ais_bench 时，注入最小桩，让模板里的 import 能解析。

    这样可以在不装 3GB 依赖的前提下验证生成代码的**语法与结构**；
    真正的类是否存在于镜像里，交给 tests/verify_image.sh 在容器内验。
    """
    try:
        import ais_bench.benchmark.models  # noqa: F401
        return False
    except Exception:  # noqa: BLE001
        pass

    class VLLMCustomAPIChat:
        pass

    def extract_non_reasoning_content(text, *a, **k):
        return text

    def mk(name):
        mod = types.ModuleType(name)
        mod.__path__ = []
        sys.modules[name] = mod
        return mod

    mk("ais_bench")
    mk("ais_bench.benchmark")
    models_mod = mk("ais_bench.benchmark.models")
    models_mod.VLLMCustomAPIChat = VLLMCustomAPIChat
    utils = mk("ais_bench.benchmark.utils")
    post = mk("ais_bench.benchmark.utils.postprocess")
    pp = mk("ais_bench.benchmark.utils.postprocess.model_postprocessors")
    pp.extract_non_reasoning_content = extract_non_reasoning_content
    utils.postprocess = post
    post.model_postprocessors = pp
    return True


stubbed = _install_stub_modules()
if stubbed:
    print("（未安装 ais_bench，已注入桩模块，仅校验生成代码结构）")

fails = []


class Target:
    def model_fields(self):
        return {"host_ip": "127.0.0.1", "host_port": 7800, "url": "http://127.0.0.1:7800"}


CFG = {
    "model_path": "/mnt/model/Qwen3-8B",
    "model_name": "qwen",
    "request_rate": 0.0,
    "max_out_len": 64,
    "batch_size": 2,
    "temperature": 0.0,
    "ignore_eos": False,
}

text = run_acc.render_model_config(CFG, Target())
print("=== 生成的配置 ===")
for line in text.splitlines():
    if any(k in line for k in ("type=", "model=", "host_", "url=", "path=", "stream")):
        print("  " + line.strip())

ns = {}
try:
    exec(compile(text, "<cfg>", "exec"), ns)
except NameError as exc:
    fails.append("exec 抛 NameError（type 写成了裸名字）：%s" % exc)
except Exception as exc:  # noqa: BLE001
    fails.append("exec 失败：%s: %s" % (type(exc).__name__, exc))
else:
    m = ns["models"][0]
    t = m.get("type")
    print("\n=== exec 后 ===")
    print("  type =", getattr(t, "__name__", repr(t)))

    # 关键：type 必须是类对象，不能是字符串
    if isinstance(t, str):
        fails.append("type 是字符串 %r；mmengine 会当注册名查表并 KeyError" % t)
    elif not isinstance(t, type):
        fails.append("type 既不是 str 也不是类：%r" % (t,))
    elif t.__name__ != "VLLMCustomAPIChat":
        fails.append("type 应为 VLLMCustomAPIChat，实际 %s" % t.__name__)
    elif stubbed:
        print("  PASS type 是类对象（桩模式，仅验结构）")
    else:
        print("  PASS type 是类对象 VLLMCustomAPIChat")

    for key, want in (("model", "qwen"), ("host_port", 7800),
                      ("path", "/mnt/model/Qwen3-8B")):
        got = m.get(key)
        if got != want:
            fails.append("%s 应为 %r，实际 %r" % (key, want, got))

    if not m.get("stream"):
        fails.append("stream 应为 True（pillar: 流式 chat）")

    # 凭据不能落到磁盘上
    if "ENDPOINT_API_KEY" not in text or "_API_KEY" not in text:
        fails.append("凭据应通过 _API_KEY 环境变量读取")

# 文件名必须与 --models 一致
import tempfile  # noqa: E402
with tempfile.TemporaryDirectory() as tmp:
    path = run_acc.write_model_config(tmp, text)
    name = os.path.basename(path)
    print("\n=== 配置文件名 ===")
    print("  " + name)
    if name != "%s.py" % run_acc.API_MODEL_TYPE:
        fails.append("文件名应为 %s.py（与 --models 一致），实际 %s"
                     % (run_acc.API_MODEL_TYPE, name))

# 特殊字符回归
cfg2 = dict(CFG, model_name='q"w\\en 中文')
try:
    ns2 = {}
    exec(compile(run_acc.render_model_config(cfg2, Target()), "<cfg2>", "exec"), ns2)
    if ns2["models"][0]["model"] != cfg2["model_name"]:
        fails.append("特殊字符往返不一致：%r" % (ns2["models"][0]["model"],))
    else:
        print("\n  PASS 特殊字符（引号/反斜杠/中文）往返正确")
except Exception as exc:  # noqa: BLE001
    fails.append("特殊字符配置 exec 失败：%s: %s" % (type(exc).__name__, exc))

print()
if fails:
    for f in fails:
        print("  FAIL", f)
    sys.exit(1)
print("  PASS 模型配置生成全部通过")
