package store

// 部署 YAML 库（D-89；views/03 §3.2 的 deploy_yaml_entries / deploy_yaml_versions）。
//
// 语义要点：
//   - yaml 原文对平台不透明：store 只存原文与 sha256，不解析；
//   - 版本追加式不可变：本文件**只有** AppendVersion（INSERT），没有改写 / 删除版本的路径；
//   - 条目删除是归档（archived_at 置位），行与全部版本保留；
//   - seq 是稳定序号：创建时取 max+1（事务级 advisory lock 串行化），归档不重排、不复用。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ucm-system/testplane/server/internal/domain"
)

// deployYamlSeqLockKey 是"取下一个 seq"的串行化锁键（pg_advisory_xact_lock）。
// 只在创建条目时用；库是低频写资源，串行化的代价可以忽略。
const deployYamlSeqLockKey int64 = 8907001

// DeployYamlRepo 是部署 YAML 库的仓储。
type DeployYamlRepo struct{ s *Store }

// DeployYamlEntry 是 deploy_yaml_entries 的一行（条目元数据；不含 yaml 正文）。
type DeployYamlEntry struct {
	ID            string
	Seq           int
	Model         string
	Framework     string
	UCM           string
	MachineType   string
	LatestVersion int
	CreatedBy     string
	CreatedAt     time.Time
	UpdatedBy     string
	UpdatedAt     time.Time
	ArchivedAt    *time.Time
}

// DeployYamlVersion 是 deploy_yaml_versions 的一行。
// ListVersions 只回元数据（Yaml 为空，SizeBytes 由 octet_length 现算）；GetVersion 回全文。
type DeployYamlVersion struct {
	EntryID   string
	Version   int
	Yaml      string
	Note      *string
	SHA256    string
	SizeBytes int
	CreatedBy string
	CreatedAt time.Time
}

const deployYamlEntryCols = `id, seq, model, framework, ucm, machine_type, latest_version,
	created_by, created_at, updated_by, updated_at, archived_at`

const deployYamlVersionMetaCols = `entry_id, version, note, sha256, octet_length(yaml), created_by, created_at`

const deployYamlVersionCols = `entry_id, version, yaml, note, sha256, octet_length(yaml), created_by, created_at`

func scanDeployYamlEntry(row interface{ Scan(...any) error }) (*DeployYamlEntry, error) {
	var e DeployYamlEntry
	if err := row.Scan(&e.ID, &e.Seq, &e.Model, &e.Framework, &e.UCM, &e.MachineType,
		&e.LatestVersion, &e.CreatedBy, &e.CreatedAt, &e.UpdatedBy, &e.UpdatedAt, &e.ArchivedAt); err != nil {
		return nil, err
	}
	e.CreatedAt = e.CreatedAt.UTC()
	e.UpdatedAt = e.UpdatedAt.UTC()
	if e.ArchivedAt != nil {
		utc := e.ArchivedAt.UTC()
		e.ArchivedAt = &utc
	}
	return &e, nil
}

func scanDeployYamlVersion(row interface{ Scan(...any) error }) (*DeployYamlVersion, error) {
	var v DeployYamlVersion
	if err := row.Scan(&v.EntryID, &v.Version, &v.Yaml, &v.Note, &v.SHA256, &v.SizeBytes,
		&v.CreatedBy, &v.CreatedAt); err != nil {
		return nil, err
	}
	v.CreatedAt = v.CreatedAt.UTC()
	return &v, nil
}

func scanDeployYamlVersionMeta(row interface{ Scan(...any) error }) (*DeployYamlVersion, error) {
	var v DeployYamlVersion
	if err := row.Scan(&v.EntryID, &v.Version, &v.Note, &v.SHA256, &v.SizeBytes,
		&v.CreatedBy, &v.CreatedAt); err != nil {
		return nil, err
	}
	v.CreatedAt = v.CreatedAt.UTC()
	return &v, nil
}

// NewDeployYamlEntryID 生成 dye_<unixNano>_<12hex>（不透明，03 §3.1 同款形态）。
func NewDeployYamlEntryID(now time.Time) string {
	return fmt.Sprintf("dye_%d_%s", now.UnixNano(), randomID(12))
}

// List 返回未归档的条目，按 seq 升序（列表页按序号展示）。
func (r *DeployYamlRepo) List(ctx context.Context, tx pgx.Tx) ([]DeployYamlEntry, error) {
	rows, err := r.s.db(tx).Query(ctx,
		`SELECT `+deployYamlEntryCols+` FROM deploy_yaml_entries WHERE archived_at IS NULL ORDER BY seq`)
	if err != nil {
		return nil, fmt.Errorf("store: list deploy yaml entries: %w", err)
	}
	defer rows.Close()
	var out []DeployYamlEntry
	for rows.Next() {
		e, err := scanDeployYamlEntry(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan deploy yaml entry: %w", err)
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

// Get 读一条未归档的条目；不存在或已归档返回包装 domain.ErrNotFound 的错误。
func (r *DeployYamlRepo) Get(ctx context.Context, tx pgx.Tx, id string) (*DeployYamlEntry, error) {
	row := r.s.db(tx).QueryRow(ctx,
		`SELECT `+deployYamlEntryCols+` FROM deploy_yaml_entries WHERE id = $1 AND archived_at IS NULL`, id)
	e, err := scanDeployYamlEntry(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("store: deploy yaml entry %s: %w", id, domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get deploy yaml entry %s: %w", id, err)
	}
	return e, nil
}

// Create 插入一条条目：ID 缺省时生成，seq 取当前最大值 +1（稳定序号）。
func (r *DeployYamlRepo) Create(ctx context.Context, tx pgx.Tx, e *DeployYamlEntry) error {
	now := r.s.now()
	if e.ID == "" {
		e.ID = NewDeployYamlEntryID(now)
	}
	// 并发创建时 max+1 会撞 UNIQUE(seq)：用事务级 advisory lock 把"取号"串行化。
	if _, err := r.s.db(tx).Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, deployYamlSeqLockKey); err != nil {
		return fmt.Errorf("store: lock deploy yaml seq: %w", err)
	}
	if err := r.s.db(tx).QueryRow(ctx,
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM deploy_yaml_entries`).Scan(&e.Seq); err != nil {
		return fmt.Errorf("store: next deploy yaml seq: %w", err)
	}
	if _, err := r.s.db(tx).Exec(ctx, `
		INSERT INTO deploy_yaml_entries (id, seq, model, framework, ucm, machine_type, latest_version,
		                                 created_by, created_at, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $8, $9)`,
		e.ID, e.Seq, e.Model, e.Framework, e.UCM, e.MachineType, e.LatestVersion,
		actorOf(e.CreatedBy), now); err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("store: deploy yaml entry %s: %w", e.ID, domain.ErrConflict)
		}
		return fmt.Errorf("store: create deploy yaml entry %s: %w", e.ID, err)
	}
	e.CreatedAt, e.UpdatedAt = now, now
	e.CreatedBy, e.UpdatedBy = actorOf(e.CreatedBy), actorOf(e.CreatedBy)
	return nil
}

// UpdateMeta 只改元数据（yaml 版本不可改）；条目不存在或已归档返回 domain.ErrNotFound。
func (r *DeployYamlRepo) UpdateMeta(ctx context.Context, tx pgx.Tx, e *DeployYamlEntry) error {
	now := r.s.now()
	tag, err := r.s.db(tx).Exec(ctx, `
		UPDATE deploy_yaml_entries
		   SET model = $2, framework = $3, ucm = $4, machine_type = $5, updated_by = $6, updated_at = $7
		 WHERE id = $1 AND archived_at IS NULL`,
		e.ID, e.Model, e.Framework, e.UCM, e.MachineType, actorOf(e.UpdatedBy), now)
	if err != nil {
		return fmt.Errorf("store: update deploy yaml entry %s: %w", e.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("store: deploy yaml entry %s: %w", e.ID, domain.ErrNotFound)
	}
	e.UpdatedAt = now
	e.UpdatedBy = actorOf(e.UpdatedBy)
	return nil
}

// Archive 归档一条条目（软删）：行与全部版本保留，列表不再返回。
func (r *DeployYamlRepo) Archive(ctx context.Context, tx pgx.Tx, id, actor string) error {
	now := r.s.now()
	tag, err := r.s.db(tx).Exec(ctx, `
		UPDATE deploy_yaml_entries
		   SET archived_at = $2, updated_by = $3, updated_at = $2
		 WHERE id = $1 AND archived_at IS NULL`, id, now, actorOf(actor))
	if err != nil {
		return fmt.Errorf("store: archive deploy yaml entry %s: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("store: deploy yaml entry %s: %w", id, domain.ErrNotFound)
	}
	return nil
}

// AppendVersion 追加一个**不可变**版本：版本号 = 条目 latest_version + 1（同事务内回写）。
// 条目不存在或已归档返回 domain.ErrNotFound；SHA256 由 yaml 原文现算并回填。
func (r *DeployYamlRepo) AppendVersion(ctx context.Context, tx pgx.Tx, v *DeployYamlVersion) error {
	now := r.s.now()
	if err := r.s.db(tx).QueryRow(ctx, `
		UPDATE deploy_yaml_entries
		   SET latest_version = latest_version + 1, updated_by = $2, updated_at = $3
		 WHERE id = $1 AND archived_at IS NULL
		 RETURNING latest_version`, v.EntryID, actorOf(v.CreatedBy), now).Scan(&v.Version); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("store: deploy yaml entry %s: %w", v.EntryID, domain.ErrNotFound)
		}
		return fmt.Errorf("store: bump deploy yaml version %s: %w", v.EntryID, err)
	}
	sum := sha256.Sum256([]byte(v.Yaml))
	v.SHA256 = hex.EncodeToString(sum[:])
	if _, err := r.s.db(tx).Exec(ctx, `
		INSERT INTO deploy_yaml_versions (entry_id, version, yaml, note, sha256, created_by, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		v.EntryID, v.Version, v.Yaml, v.Note, v.SHA256, actorOf(v.CreatedBy), now); err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("store: deploy yaml version %s@%d: %w", v.EntryID, v.Version, domain.ErrConflict)
		}
		return fmt.Errorf("store: append deploy yaml version %s@%d: %w", v.EntryID, v.Version, err)
	}
	v.CreatedAt = now
	v.CreatedBy = actorOf(v.CreatedBy)
	v.SizeBytes = len(v.Yaml)
	return nil
}

// ListVersions 返回条目的全部版本元数据（不含 yaml 正文），按版本号升序。
func (r *DeployYamlRepo) ListVersions(ctx context.Context, tx pgx.Tx, entryID string) ([]DeployYamlVersion, error) {
	rows, err := r.s.db(tx).Query(ctx,
		`SELECT `+deployYamlVersionMetaCols+` FROM deploy_yaml_versions WHERE entry_id = $1 ORDER BY version`, entryID)
	if err != nil {
		return nil, fmt.Errorf("store: list deploy yaml versions %s: %w", entryID, err)
	}
	defer rows.Close()
	var out []DeployYamlVersion
	for rows.Next() {
		v, err := scanDeployYamlVersionMeta(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan deploy yaml version: %w", err)
		}
		out = append(out, *v)
	}
	return out, rows.Err()
}

// GetVersion 读一个版本的全文；不存在返回 domain.ErrNotFound。
func (r *DeployYamlRepo) GetVersion(ctx context.Context, tx pgx.Tx, entryID string, version int) (*DeployYamlVersion, error) {
	row := r.s.db(tx).QueryRow(ctx,
		`SELECT `+deployYamlVersionCols+` FROM deploy_yaml_versions WHERE entry_id = $1 AND version = $2`,
		entryID, version)
	v, err := scanDeployYamlVersion(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("store: deploy yaml version %s@%d: %w", entryID, version, domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get deploy yaml version %s@%d: %w", entryID, version, err)
	}
	return v, nil
}
