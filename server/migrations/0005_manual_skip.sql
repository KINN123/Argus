-- 0005: task_runners.status_reason 加 manual_skip —— 手动跳过单个 runner（D-84，views/02 §2.2 T11–T13）
--
-- 用户裁决 2026-12-01：一个 runner 卡住（等不到的 metrics 上报、死循环、被测服务抖动）
-- 此前只能取消整个 Task，前面跑完的结果全部作废；新增 POST /tasks/{id}/runners/{seq}/skip，
-- pending|queued|preparing|running → skipped(status_reason=manual_skip)，Task 继续推进。
--
-- expand 阶段：只放宽 CHECK，不改列、不删约束、旧行不受影响（03 §7 / 05 §8 的 expand/contract）。
-- 没有对应的 contract 阶段——CHECK 本身保留，只是取值集合多了一个。

ALTER TABLE task_runners DROP CONSTRAINT IF EXISTS task_runners_skipped_reason_ck;
ALTER TABLE task_runners ADD CONSTRAINT task_runners_skipped_reason_ck CHECK (
  status <> 'skipped' OR status_reason IN ('upstream_abort', 'canceled', 'manual_skip')
);
