-- 0003: api_tokens —— PAT 个人访问令牌（D-83，views/07 §2.5）
--
-- Agent / CLI / MCP 的机器凭据：Web 登录后经 POST /api/v1/tokens 自助创建，
-- `Authorization: Bearer ag_pat_…` 走查库鉴权（吊销 / 过期即时生效）。
-- 服务端只存 SHA-256 哈希（明文只在创建响应出现一次，不落库不落日志）；
-- 角色用创建时会话的最终角色快照（D-82 下 IdP 可能不带 groups、admin 走白名单，
-- 快照最终角色对两种形态都成立；角色变化需重建令牌，TTL 上界兜底）。
-- 行保留供审计，吊销是 UPDATE（revoked_at 置位）不是 DELETE。

CREATE TABLE api_tokens (
  id           text PRIMARY KEY,                            -- at_<unixNano>_<12hex>（不透明）
  token_hash   text NOT NULL,                               -- SHA-256(明文) hex；明文不落库
  preview      text NOT NULL,                               -- 明文前 12 字符，列表回显
  name         text NOT NULL,                               -- 用户备注（≤200 字符，D-58 同款）
  user_sub     text NOT NULL,                               -- 创建者 IdP subject（RBAC 归属）
  role         text NOT NULL,                               -- 创建时会话的最终角色快照（viewer/operator/admin）
  created_at   timestamptz NOT NULL DEFAULT now(),
  last_used_at timestamptz,                                 -- 每小时最多回写一次（07 §2.5）
  expires_at   timestamptz NOT NULL,                        -- 上限 AG_PAT_MAX_TTL_DAYS（默认 90 天）
  revoked_at   timestamptz,                                 -- 吊销即失效；行保留供审计
  CONSTRAINT api_tokens_hash_uq UNIQUE (token_hash),
  CONSTRAINT api_tokens_name_ck CHECK (btrim(name) <> '' AND length(name) <= 200),
  CONSTRAINT api_tokens_sub_ck  CHECK (btrim(user_sub) <> ''),
  CONSTRAINT api_tokens_role_ck CHECK (role IN ('viewer','operator','admin'))
);
CREATE INDEX api_tokens_user_idx ON api_tokens (user_sub);
