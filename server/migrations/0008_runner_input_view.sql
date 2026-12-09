-- 0008: runners.input_view —— YAML runner 的 Web 结构化视图声明（D-90）
--
-- runner.yaml 的 `input_view: <白名单取值>`（当前只有 `uc-stack-v3`）由 runner 自己声明
-- 提交页用哪种结构化视图编辑它的输入原文。此前该字段只在扫描内存里存在，库行与 API 都没带出去
-- —— 这里补列，让 GET /runners 能回显声明（提交页据此挂载视图）。
--
-- 语义边界（D-90）：只影响编辑方式。不改变输入原文、不改变校验深度，平台不解析输入语义；
-- 仅 `input_format: yaml` 可声明（注册期校验）。空值 = 未声明 = 仍是纯原文编辑。

ALTER TABLE runners ADD COLUMN input_view text;
