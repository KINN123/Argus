-- 0009: 归一历史 actor / user_sub 的重复 user: 前缀（#297）
--
-- 现象：deploy_yaml_*、audit_log、tasks.submitted_by 等列出现 user:user:<sub>，
-- 与正常的 user:<sub> 并存；按 actor 分组/筛选会分裂成两个身份。
--
-- 根因：身份 subject（api_tokens.user_sub / 会话 cookie）里混入了平台 actor 前缀
-- user:，而写库前又按 user:<sub> 拼了一次。代码侧已在身份边界
-- （auth.NormalizeSubject）与 store.actorOf 双重归一；本迁移清理历史行。
--
-- 只动**重复**前缀（user:user:...），system:/anonymous: 等其它 actor 原样保留；
-- api_tokens.user_sub 是身份而不是 actor，剥掉全部 user: 前缀、存回裸 subject。

-- ---- 业务表的操作人列 ----------------------------------------------------
UPDATE deploy_yaml_entries
   SET created_by = regexp_replace(created_by, '^(user:)+', 'user:'),
       updated_by = regexp_replace(updated_by, '^(user:)+', 'user:')
 WHERE created_by ~ '^user:(user:)+' OR updated_by ~ '^user:(user:)+';

UPDATE deploy_yaml_versions
   SET created_by = regexp_replace(created_by, '^(user:)+', 'user:')
 WHERE created_by ~ '^user:(user:)+';

UPDATE tasks
   SET submitted_by = regexp_replace(submitted_by, '^(user:)+', 'user:')
 WHERE submitted_by ~ '^user:(user:)+';

UPDATE state_events
   SET actor = regexp_replace(actor, '^(user:)+', 'user:')
 WHERE actor ~ '^user:(user:)+';

UPDATE execution_profiles
   SET created_by = regexp_replace(created_by, '^(user:)+', 'user:')
 WHERE created_by ~ '^user:(user:)+';

UPDATE shared_mounts
   SET created_by = regexp_replace(created_by, '^(user:)+', 'user:'),
       updated_by = regexp_replace(updated_by, '^(user:)+', 'user:')
 WHERE created_by ~ '^user:(user:)+' OR updated_by ~ '^user:(user:)+';

UPDATE secret_refs
   SET created_by = regexp_replace(created_by, '^(user:)+', 'user:')
 WHERE created_by ~ '^user:(user:)+';

-- ---- 审计（actor 是检索维度，必须与业务表同口径）-------------------------
UPDATE audit_log
   SET actor = regexp_replace(actor, '^(user:)+', 'user:')
 WHERE actor ~ '^user:(user:)+';

-- ---- PAT 身份（裸 subject）-----------------------------------------------
-- 不清的话，每次用历史令牌鉴权都会让 Actor() 再拼出 user:user:<sub>。
-- 空串会造成 api_tokens_sub_ck 失败，保留原值（user: 这种病态 subject 不处理）。
UPDATE api_tokens
   SET user_sub = regexp_replace(user_sub, '^(user:)+', '')
 WHERE user_sub ~ '^user:'
   AND regexp_replace(user_sub, '^(user:)+', '') <> '';
