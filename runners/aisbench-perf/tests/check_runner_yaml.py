"""用 registry.go 的规则离线校验 runner.yaml（本机没有 Go 工具链）。

复刻的是 server/internal/registry/registry.go::ValidateSpec 里对**本 Runner 适用**的那些
检查项，以及附录 C 的禁字段。目的：在提交 PR 前发现 runner.yaml 的低级错误
（缺 description、enum_source 非法、mount 路径冲突等），而不是等 argusd 启动扫描时才发现。
"""

import re
import sys

import yaml

FORBIDDEN = {
    "build", "dockerfile", "context", "command", "argv", "args", "namespace",
    "serviceaccount", "service_account", "seccomp", "node_selector", "nodeselector",
    "tolerations", "affinity", "imagepullsecrets", "image_pull_secrets",
}
PARAM_TYPES = {"string", "integer", "number", "boolean", "array", "object"}
NAME_RE = re.compile(r"^[a-z0-9-]{1,63}$")
ROLES = {"test", "pre_check", "deploy", "clean"}
ON_FAILURE = {"continue", "abort_task", ""}


def main(path: str) -> int:
    raw = open(path, encoding="utf-8").read()
    doc = yaml.safe_load(raw)
    generic = doc if isinstance(doc, dict) else {}
    issues = []

    for field in sorted(FORBIDDEN):
        if field in generic:
            issues.append("%s: forbidden in runner.yaml (appendix C)" % field)

    name = str(doc.get("name") or "").strip()
    if not NAME_RE.match(name):
        issues.append("name: must match ^[a-z0-9-]{1,63}$")
    version = str(doc.get("version") or "").strip()
    if not re.match(r"^\d+\.\d+\.\d+$", version):
        issues.append("version: must be semver")
    role = str(doc.get("role") or "").strip()
    if role not in ROLES:
        issues.append("role: must be one of %s" % sorted(ROLES))
    on_failure = str(doc.get("on_failure") or "").strip()
    if on_failure not in ON_FAILURE:
        issues.append("on_failure: must be continue|abort_task")
    if role == "pre_check" and on_failure != "abort_task":
        issues.append("role=pre_check requires on_failure: abort_task")

    entry = doc.get("entry")
    if not isinstance(entry, list) or not entry or not all(isinstance(x, str) and x for x in entry):
        issues.append("entry: must be a non-empty exec-form string array")

    if not str(doc.get("image") or "").strip():
        issues.append("image: is required")
    else:
        image = str(doc["image"]).strip()
        if not image.endswith(":" + version):
            issues.append("image: tag must equal version (%r vs %r)" % (image, version))

    res = doc.get("resources") or {}
    if not str(res.get("cpu") or "").strip():
        issues.append("resources.cpu: is required")
    if not str(res.get("memory") or "").strip():
        issues.append("resources.memory: is required")
    gpu = res.get("gpu") or {}
    if int(gpu.get("count") or 0) < 0:
        issues.append("resources.gpu.count: must be >= 0")

    fmt = str(doc.get("input_format") or "jsonl").strip()
    params = doc.get("parameters") or []
    if fmt != "jsonl" and params:
        issues.append("parameters: input_format=%s requires parameters: []" % fmt)
    seen = set()
    for i, p in enumerate(params):
        pname = str(p.get("name") or "").strip()
        if not pname:
            issues.append("parameters[%d].name: is required" % i)
            continue
        if pname in seen:
            issues.append("parameters[%d].name: duplicate %r" % (i, pname))
        seen.add(pname)
        if p.get("type") not in PARAM_TYPES:
            issues.append("parameters[%d].type: must be one of %s" % (i, sorted(PARAM_TYPES)))
        es = str(p.get("enum_source") or "").strip()
        if es and es != "model_catalog":
            issues.append("parameters[%d].enum_source: must be model_catalog" % i)
        if not str(p.get("description") or "").strip():
            issues.append("parameters[%d].description: is required" % i)

    for key in ("exports", "consumes"):
        vals = doc.get(key) or []
        if len(vals) != len(set(vals)):
            issues.append("%s: duplicate key" % key)

    for ename, e in (doc.get("env") or {}).items():
        e = e or {}
        if not str(e.get("description") or "").strip():
            issues.append("env.%s.description: is required" % ename)
        if e.get("secret") and str(e.get("default") or "") != "":
            issues.append("env.%s.default: secret env must not carry a default" % ename)

    mounts = doc.get("mounts") or []
    paths = []
    for i, m in enumerate(mounts):
        mp = str(m.get("mount_path") or m.get("path") or "").strip()
        if not mp.startswith("/"):
            issues.append("mounts[%d].mount_path: must be absolute" % i)
        paths.append(mp)
    for a in paths:
        for b in paths:
            if a != b and a and b and (b.startswith(a.rstrip("/") + "/")):
                issues.append("mounts: %r overlaps %r" % (b, a))

    ph = doc.get("placeholder")
    if fmt == "jsonl" and ph:
        import json
        for line in str(ph).splitlines():
            line = line.strip()
            if not line:
                continue
            try:
                obj = json.loads(line)
            except json.JSONDecodeError as exc:
                issues.append("placeholder: not valid jsonl (%s)" % exc)
                break
            if not isinstance(obj, dict):
                issues.append("placeholder: line is not a JSON object")
                break

    if issues:
        for issue in issues:
            print("  FAIL " + issue)
        return 1
    print("  OK   runner.yaml 通过 registry 规则校验（%d 个参数，%d 个 env）"
          % (len(params), len(doc.get("env") or {})))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1]))
