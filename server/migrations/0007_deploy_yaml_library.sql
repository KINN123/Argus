-- 0007: 部署 YAML 库（D-89；views/07 §5.8）
--
-- 现场每次部署都要手写 / 复制一整份 Genet values（yaml），平台里没有沉淀：Agent 每次
-- 提交必须内联整份 `deploy.input`，人也没有「哪种模型 / 框架 / UCM / 机型跑过哪份 yaml」
-- 可查。本库把这份 yaml 收进平台：一条条目 = 一组元数据 + **多版本** yaml。
--
-- 语义要点：
--   - yaml 原文对平台**不透明**（与 `deploy.input` 透传口径一致）：只做语法级校验与大小
--     上限（100 KiB，对齐 runner 侧 values ≤100KB 的 R11），语义归 Runner 与 Genet；
--   - 版本**追加式不可变**：库里只有 INSERT 版本的路径，没有 UPDATE / DELETE 版本的路径
--     （`latest_version` 单调递增，历史版本永远可按 (entry_id, version) 精确取回）；
--   - 条目删除是**归档**（`archived_at` 置位，行与全部版本保留供审计），列表默认不含归档行；
--   - `seq` 是**稳定序号**：创建时取当前最大值 +1，删除不重排、不复用；
--   - 读 viewer+ / 写 operator+（07 §2.3）；写操作记 `audit_log`（`object_type=deploy_yaml_entry`）。

CREATE TABLE deploy_yaml_entries (
  id             text PRIMARY KEY,                            -- dye_<unixNano>_<12hex>（不透明）
  seq            int  NOT NULL,                               -- 稳定序号（列表按它升序）
  model          text NOT NULL,                               -- 模型（如 GLM5.3）
  framework      text NOT NULL,                               -- 框架（如 vllm-ascend）
  ucm            text NOT NULL,                               -- UCM 版本（如 v0.20.0）
  machine_type   text NOT NULL,                               -- 机型（如 A2 双机混部）
  latest_version int  NOT NULL DEFAULT 0,                     -- 已追加的最大版本号（0 = 还没有 yaml）
  created_by     text NOT NULL,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_by     text NOT NULL,
  updated_at     timestamptz NOT NULL DEFAULT now(),
  archived_at    timestamptz,                                 -- 归档即从列表消失；行与版本保留
  CONSTRAINT deploy_yaml_entries_seq_uq UNIQUE (seq),
  CONSTRAINT deploy_yaml_entries_seq_ck CHECK (seq >= 1),
  CONSTRAINT deploy_yaml_entries_model_ck      CHECK (btrim(model) <> '' AND length(model) <= 200),
  CONSTRAINT deploy_yaml_entries_framework_ck  CHECK (btrim(framework) <> '' AND length(framework) <= 200),
  CONSTRAINT deploy_yaml_entries_ucm_ck        CHECK (btrim(ucm) <> '' AND length(ucm) <= 200),
  CONSTRAINT deploy_yaml_entries_machine_ck    CHECK (btrim(machine_type) <> '' AND length(machine_type) <= 200),
  CONSTRAINT deploy_yaml_entries_latest_ck     CHECK (latest_version >= 0)
);
CREATE INDEX deploy_yaml_entries_live_idx ON deploy_yaml_entries (seq) WHERE archived_at IS NULL;

CREATE TABLE deploy_yaml_versions (
  entry_id   text NOT NULL REFERENCES deploy_yaml_entries (id),  -- 不级联删除：版本不可删
  version    int  NOT NULL,                                     -- 条目内从 1 起递增
  yaml       text NOT NULL,                                     -- 部署描述原文（透传给 Genet-deploy）
  note       text,                                              -- 版本备注（可空）
  sha256     text NOT NULL,                                     -- yaml 原文的 SHA-256 hex（可复现性核对）
  created_by text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (entry_id, version),
  CONSTRAINT deploy_yaml_versions_version_ck CHECK (version >= 1),
  CONSTRAINT deploy_yaml_versions_yaml_ck    CHECK (btrim(yaml) <> '' AND length(yaml) <= 102400),
  CONSTRAINT deploy_yaml_versions_note_ck    CHECK (note IS NULL OR length(note) <= 500)
);
