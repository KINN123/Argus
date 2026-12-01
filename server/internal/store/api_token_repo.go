package store

// ApiTokenRepo 是 api_tokens 表（D-83：PAT 个人访问令牌，views/07 §2.5）。
//
// 语义要点：
//   - 服务端只存 SHA-256(token)（token_hash，UNIQUE）；明文由 api 层生成、只在创建响应出现一次；
//   - 鉴权按 token_hash 查行：revoked_at IS NULL 且未过期才有效（吊销 / 过期即时生效）；
//   - 行保留供审计，吊销是 UPDATE（COALESCE 保持首次吊销时间）不是 DELETE；
//   - last_used_at 的节流由 TouchLastUsed 的 WHERE 条件保证（每小时最多回写一次）。

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ucm-system/testplane/server/internal/domain"
)

// lastUsedThrottle 是 last_used_at 的回写节流窗口（07 §2.5：每小时最多一次）。
const lastUsedThrottle = time.Hour

// ApiTokenRepo 是 api_tokens 表的读写仓库（挂 Store 门面：Store.ApiTokens）。
type ApiTokenRepo struct{ s *Store }

// ApiToken 是 api_tokens 的一行。TokenHash 仅供鉴权查行，**不得**进任何 API 响应。
type ApiToken struct {
	ID         string
	TokenHash  string
	Preview    string // 明文前 12 字符（ag_pat_xxxxx…），列表回显用
	Name       string
	UserSub    string
	Role       string // 创建时会话的最终角色快照（viewer/operator/admin；D-83）
	CreatedAt  time.Time
	LastUsedAt *time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
}

const apiTokenCols = `id, token_hash, preview, name, user_sub, role, created_at, last_used_at, expires_at, revoked_at`

func scanApiToken(row interface{ Scan(...any) error }) (*ApiToken, error) {
	var t ApiToken
	if err := row.Scan(&t.ID, &t.TokenHash, &t.Preview, &t.Name, &t.UserSub, &t.Role,
		&t.CreatedAt, &t.LastUsedAt, &t.ExpiresAt, &t.RevokedAt); err != nil {
		return nil, err
	}
	t.CreatedAt = t.CreatedAt.UTC()
	t.ExpiresAt = t.ExpiresAt.UTC()
	return &t, nil
}

// Insert 创建一行（id / hash / preview / 过期时间由 api 层生成）。
// token_hash 唯一冲突（约等于不可能的哈希碰撞）翻译成 domain.ErrConflict。
func (r *ApiTokenRepo) Insert(ctx context.Context, tx pgx.Tx, t *ApiToken) error {
	_, err := r.s.db(tx).Exec(ctx, `
		INSERT INTO api_tokens (id, token_hash, preview, name, user_sub, role, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		t.ID, t.TokenHash, t.Preview, t.Name, t.UserSub, t.Role, t.CreatedAt, t.ExpiresAt)
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("store: api token %s: %w", t.ID, domain.ErrConflict)
		}
		return fmt.Errorf("store: insert api token %s: %w", t.ID, err)
	}
	return nil
}

// GetByHash 按 SHA-256 哈希取**有效**令牌（revoked_at IS NULL 且未过期）。
// 不存在 / 已吊销 / 已过期统一返回 domain.ErrNotFound —— 调用方（鉴权分支）对三者都回 401，
// 不向调用方泄露"吊销了还是不存在"。
func (r *ApiTokenRepo) GetByHash(ctx context.Context, tx pgx.Tx, hash string) (*ApiToken, error) {
	row := r.s.db(tx).QueryRow(ctx,
		`SELECT `+apiTokenCols+` FROM api_tokens
		 WHERE token_hash = $1 AND revoked_at IS NULL AND expires_at > $2`, hash, r.s.now())
	t, err := scanApiToken(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("store: api token lookup: %w", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get api token by hash: %w", err)
	}
	return t, nil
}

// ListByUser 返回某用户的全部令牌（含已吊销；07 §2.5 自查列表用），created_at DESC。
func (r *ApiTokenRepo) ListByUser(ctx context.Context, tx pgx.Tx, userSub string) ([]ApiToken, error) {
	rows, err := r.s.db(tx).Query(ctx,
		`SELECT `+apiTokenCols+` FROM api_tokens WHERE user_sub = $1 ORDER BY created_at DESC, id DESC`,
		userSub)
	if err != nil {
		return nil, fmt.Errorf("store: list api tokens of %s: %w", userSub, err)
	}
	defer rows.Close()
	var out []ApiToken
	for rows.Next() {
		t, err := scanApiToken(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan api token: %w", err)
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// ListAll 返回全量令牌（admin 审计 / 应急用），created_at DESC, id DESC + 游标分页（07 §6）。
func (r *ApiTokenRepo) ListAll(ctx context.Context, tx pgx.Tx, cursor string, limit int) ([]ApiToken, string, error) {
	limit = normalizeLimit(limit)
	args := []any{}
	where := ""
	if ts, idText, err := DecodeCursor(cursor); err != nil {
		return nil, "", err
	} else if !ts.IsZero() {
		args = append(args, ts, idText)
		where = fmt.Sprintf(" WHERE (created_at, id) < ($%d, $%d)", len(args)-1, len(args))
	}
	args = append(args, limit+1)
	q := `SELECT ` + apiTokenCols + ` FROM api_tokens` + where +
		fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT $%d", len(args))
	rows, err := r.s.db(tx).Query(ctx, q, args...)
	if err != nil {
		return nil, "", fmt.Errorf("store: list api tokens: %w", err)
	}
	defer rows.Close()
	var out []ApiToken
	for rows.Next() {
		t, err := scanApiToken(rows)
		if err != nil {
			return nil, "", fmt.Errorf("store: scan api token: %w", err)
		}
		out = append(out, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("store: iterate api tokens: %w", err)
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = EncodeCursor(last.CreatedAt, last.ID)
	}
	return out, next, nil
}

// Revoke 吊销令牌（幂等：COALESCE 保持首次吊销时间），返回吊销后的行。
//
// owner 非空时只允许吊销**自己的**（07 §2.5：他人的返回 404 —— 与"不存在"同错误，
// 不泄露存在性）；owner 为空是 admin 应急通道，可吊销任意人的。
func (r *ApiTokenRepo) Revoke(ctx context.Context, tx pgx.Tx, id, owner string) (*ApiToken, error) {
	now := r.s.now()
	q := `UPDATE api_tokens SET revoked_at = COALESCE(revoked_at, $2) WHERE id = $1`
	args := []any{id, now}
	if owner != "" {
		q += ` AND user_sub = $3`
		args = append(args, owner)
	}
	q += ` RETURNING ` + apiTokenCols
	row := r.s.db(tx).QueryRow(ctx, q, args...)
	t, err := scanApiToken(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("store: api token %s: %w", id, domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("store: revoke api token %s: %w", id, err)
	}
	return t, nil
}

// TouchLastUsed 回写 last_used_at；WHERE 条件保证每小时最多一次（07 §2.5 防写放大）。
// 鉴权热路径调用：失败只记日志，不影响本次请求。
func (r *ApiTokenRepo) TouchLastUsed(ctx context.Context, id string) error {
	threshold := r.s.now().Add(-lastUsedThrottle)
	_, err := r.s.db(nil).Exec(ctx,
		`UPDATE api_tokens SET last_used_at = $2
		 WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < $3)`,
		id, r.s.now(), threshold)
	if err != nil {
		return fmt.Errorf("store: touch api token %s: %w", id, err)
	}
	return nil
}
