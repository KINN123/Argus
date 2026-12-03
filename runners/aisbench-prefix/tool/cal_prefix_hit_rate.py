import logging
import re
import requests
from urllib.parse import urlsplit, urlunsplit

logging.getLogger().setLevel(logging.INFO)

DEFAULT_METRICS_PATH = "/metrics"


def normalize_metrics_endpoint(spec):
    """把 metrics 端点归一成完整 URL（PD 分离时每行一个 P 节点）。

    允许三种写法：
      * ``http://10.3.4.1:8090/metrics``  —— 完整 URL（路径/查询串按给的原样用）
      * ``10.3.4.1:8090``                 —— host:port（补 ``http://`` 与 ``/metrics``）
      * ``10.3.4.1:8090/custom/metrics``  —— host:port + 自定义路径

    为什么不让调用方自己拼：上游只认 ``POD_INFO = ["ip:port"]`` 并固定拼 ``/metrics``，
    PD 分离/多连接器场景下 metrics 端口与路径都可能不是 8000/metrics。
    """
    text = str(spec or "").strip()
    if not text:
        raise ValueError("metrics 端点不能为空")
    if "://" not in text:
        text = "http://" + text
    parts = urlsplit(text)
    if parts.scheme not in ("http", "https"):
        raise ValueError(f"metrics 端点只支持 http/https：{spec!r}")
    if not parts.netloc:
        raise ValueError(f"metrics 端点缺少 host：{spec!r}")
    if parts.username is not None or parts.password is not None:
        # §12.4：凭据只走环境变量，不能进参数文件/日志/产物。本 Runner 也没有给
        # metrics 端点做鉴权的参数——能塞凭据的地方就这一个 URL，所以直接拒。
        raise ValueError("metrics 端点不支持带凭据（user:pass@host）；"
                         "需要鉴权的端点暂不支持，请不要把凭据写进 URL")
    path = parts.path or DEFAULT_METRICS_PATH
    if path == "/":
        path = DEFAULT_METRICS_PATH
    return urlunsplit((parts.scheme, parts.netloc, path, parts.query, ""))


def endpoint_label(spec, with_path=False):
    """端点标签：``host:port``（同名不同路径时 with_path=True 带上路径）。"""
    parts = urlsplit(normalize_metrics_endpoint(spec))
    return parts.netloc + (parts.path if with_path else "")


def fetch_metrics(spec):
    """抓取 metrics 端点文本（显式绕过系统代理：内网地址常被代理劫持）。"""
    url = normalize_metrics_endpoint(spec)
    resp = requests.get(url, proxies={"http": None, "https": None}, timeout=30)
    resp.raise_for_status()
    return resp.text


def _get_prefix_cache_metrics(spec, metric_type):
    """
    通用的前缀缓存指标获取函数

    Args:
        spec: metrics 端点（完整 URL 或 host:port，见 normalize_metrics_endpoint）
        metric_type: 指标类型，'queries' 或 'hits'

    Returns:
        tuple: (normal_stats, external_stats) 两个字典，key 为 engine_id(int)，value 为指标值
    """
    try:
        text = fetch_metrics(spec)
        lines = [l for l in text.split('\n')
                 if 'model_name' in l and f'prefix_cache_{metric_type}_total' in l]
        normal_stats = {}
        external_stats = {}

        for line in lines:
            # 提取engine值
            engine_match = re.search(r'engine="(\d+)"', line)
            if not engine_match:
                continue

            engine = engine_match.group(1)

            # 提取最后一个数字
            parts = line.split()
            if len(parts) < 2:
                continue

            value_str = parts[-1]
            try:
                value = float(value_str)
                if value.is_integer():
                    value = int(value)
            except ValueError:
                continue

            # 根据指标名称分类
            if f'external_prefix_cache_{metric_type}_total' in line:
                external_stats[int(engine)] = value
            elif f'vllm:prefix_cache_{metric_type}_total' in line:
                normal_stats[int(engine)] = value

        logging.info(f"{metric_type} @ {normalize_metrics_endpoint(spec)}: "
                     f"normal={normal_stats}, external={external_stats}")
        return normal_stats, external_stats
    except Exception as e:
        logging.error(f"获取{metric_type}指标失败（{spec}）: {e}")
        return {}, {}


def get_prefix_queries_total(spec):
    """
    获取查询token总数,返回{engine:tokens}
    """
    return _get_prefix_cache_metrics(spec, 'queries')


def get_prefix_hits_total(spec):
    """
    获取命中token总数,返回{engine:tokens}
    """
    return _get_prefix_cache_metrics(spec, 'hits')
