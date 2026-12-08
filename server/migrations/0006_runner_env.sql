-- runner 级环境变量（issue #246）：runners[].env 在装配时冻结进执行记录行，
-- 渲染 Job env 时优先于 task.env、低于平台强制注入的 AG_*（§12.4 优先级表）。
-- jsonb + NOT NULL DEFAULT '{}'：既有行视为「未声明」，语义与缺省一致。
ALTER TABLE task_runners ADD COLUMN IF NOT EXISTS env jsonb NOT NULL DEFAULT '{}';
