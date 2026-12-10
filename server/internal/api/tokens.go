package api

// PAT（个人访问令牌，D-83）的端点与鉴权分支（views/07 §2.5）：
//
//	POST   /api/v1/tokens                 创建自己的 PAT（明文只在 201 响应出现一次）
//	GET    /api/v1/tokens                 列出自己的 PAT（无明文，preview 前 12 字符）
//	DELETE /api/v1/tokens/{token_id}      吊销自己的 PAT（幂等；他人的 404）
//	GET    /api/v1/admin/tokens           全量列表（admin，审计 / 应急）
//	DELETE /api/v1/admin/tokens/{token_id}  吊销任意 PAT（admin 泄露应急通道）
//
// 鉴权分支：`Authorization: Bearer ag_pat_…` → SHA-256 查库 → 吊销 / 过期校验 →
// Identity{User: user_sub, Role: 创建时快照, Via: "pat"}（Bearer 免 CSRF）。
// 明文与哈希原像不落日志；审计只带 preview 与对象 ID。

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/ucm-system/testplane/server/internal/auth"
	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/store"
)

// 审计动作（03 §4.6.1 的枚举）：token_created / token_revoked，object_type = api_token。
const (
	actionTokenCreated = "token_created"
	actionTokenRevoked = "token_revoked"
	objectAPIToken     = "api_token"
)

// patSecretLength 是明文随机部分的字节数（32B → 64 hex）。
const patSecretLength = 32

// hashPATToken 计算明文的 SHA-256 hex（api_tokens.token_hash 的唯一来源）。
func hashPATToken(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// newPATPlaintext 生成 ag_pat_ + 64 位 hex（32B crypto/rand，07 §2.5）。
func newPATPlaintext() (string, error) {
	buf := make([]byte, patSecretLength)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("api: 生成 PAT 明文: %w", err)
	}
	return auth.PATPrefix + hex.EncodeToString(buf), nil
}

// newAPITokenID 生成 at_<unixNano>_<12hex>（不透明，03 §3.1）。
func newAPITokenID(now time.Time) string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		buf = []byte{0, 0, 0, 0, 0, 0}
	}
	return fmt.Sprintf("at_%d_%s", now.UnixNano(), hex.EncodeToString(buf))
}

// identityFromPAT 是注入 auth.Authenticator.PATLookup 的查库回调（D-83）。
// 不存在 / 已吊销 / 已过期统一 401（不泄露区分），DB 错误同样按 401 拒绝
// （fail-fast 于鉴权而不是 500 放行）。last_used_at 回写失败只记日志。
func (s *Server) identityFromPAT(ctx context.Context, plaintext string) (*auth.Identity, error) {
	tok, err := s.st.ApiTokens.GetByHash(ctx, nil, hashPATToken(plaintext))
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, fmt.Errorf("%w: PAT 无效（不存在、已吊销或已过期）", auth.ErrUnauthenticated)
		}
		s.logger.Error("PAT 鉴权查库失败", "err", err, "request_id", RequestID(ctx))
		return nil, fmt.Errorf("%w: PAT 校验失败", auth.ErrUnauthenticated)
	}
	if err := s.st.ApiTokens.TouchLastUsed(ctx, tok.ID); err != nil {
		s.logger.Warn("回写 PAT last_used_at 失败", "err", err, "token_id", tok.ID,
			"request_id", RequestID(ctx))
	}
	// 角色 = 创建时会话的最终角色快照（D-83）：D-82 下 IdP 可能不带 groups、admin 走
	// AG_ADMIN_USERS 白名单——快照"当时解析出的最终角色"对两种形态都成立；
	// 角色变化需重建令牌，快照腐化由 TTL 上界兜底。
	//
	// user_sub 归一成裸 subject（#297）：历史令牌可能存成 user:<sub>，不归一的话
	// Actor() 会再拼一次前缀。迁移 0009 会清理历史行，这里同时兜底运行期。
	return &auth.Identity{User: auth.NormalizeSubject(tok.UserSub), Role: tok.Role, Via: "pat"}, nil
}

// ---- DTO（openapi Token / TokenCreated）-----------------------------------

// tokenDTO 是 PAT 元数据投影：**永远不含明文与哈希**。
type tokenDTO struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Preview    string     `json:"preview"`
	UserSub    string     `json:"user_sub"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

func toTokenDTO(t *store.ApiToken) tokenDTO {
	return tokenDTO{
		ID: t.ID, Name: t.Name, Preview: t.Preview, UserSub: t.UserSub,
		CreatedAt: t.CreatedAt.UTC(), LastUsedAt: utcPtr(t.LastUsedAt),
		ExpiresAt: t.ExpiresAt.UTC(), RevokedAt: utcPtr(t.RevokedAt),
	}
}

// tokenCreatedDTO 是 201 应答：token 字段（明文）**只在本次响应出现**。
type tokenCreatedDTO struct {
	ID        string    `json:"id"`
	Token     string    `json:"token"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ---- 端点 -----------------------------------------------------------------

// handleCreateToken 是 POST /api/v1/tokens（07 §2.5 / D-83）。
// expires_in_days clamp 到 [1, AG_PAT_MAX_TTL_DAYS]，缺省 = 上限。
// 创建与审计同事务（InAuditedTx）；明文只在 201 响应出现一次。
func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	const action = actionTokenCreated

	var body struct {
		Name          string `json:"name"`
		ExpiresInDays *int   `json:"expires_in_days"`
	}
	if !s.decodeAdminJSON(w, r, &body) {
		return
	}
	name := trimSpaceLenient(body.Name)
	if name == "" {
		s.rejectValidation(w, r, action, objectAPIToken, "",
			"name 不能为空", map[string]any{"field": "name"})
		return
	}
	if len([]rune(name)) > 200 {
		s.rejectValidation(w, r, action, objectAPIToken, "",
			"name 超过 200 字符（D-58 同款上限）", map[string]any{"field": "name", "length": len([]rune(name))})
		return
	}
	days := s.cfg.PATMaxTTLDays
	if days <= 0 {
		// 直构 Config 的调用方（测试 / 内嵌）没设上限时回退设计默认（C-11：默认 90 天）。
		days = 90
	}
	if body.ExpiresInDays != nil {
		if *body.ExpiresInDays < 1 {
			s.rejectValidation(w, r, action, objectAPIToken, "",
				"expires_in_days 必须 ≥1", map[string]any{"field": "expires_in_days", "value": *body.ExpiresInDays})
			return
		}
		days = *body.ExpiresInDays
		if max := s.cfg.PATMaxTTLDays; max > 0 && days > max {
			days = max
		}
	}

	plaintext, err := newPATPlaintext()
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	now := s.now()
	tok := &store.ApiToken{
		ID:        newAPITokenID(now),
		TokenHash: hashPATToken(plaintext),
		Preview:   plaintext[:12],
		Name:      name,
		// user_sub 存**裸 subject**：actor 前缀只由 api.Actor 在写出时加一次（#297）。
		UserSub:   auth.NormalizeSubject(User(r.Context())),
		Role:      Role(r.Context()), // 创建时会话的最终角色快照（D-83；dev 模式为 admin）
		CreatedAt: now,
		ExpiresAt: now.AddDate(0, 0, days),
	}
	entry := s.auditEntry(r, action, objectAPIToken, tok.ID, map[string]any{
		"name": tok.Name, "preview": tok.Preview,
		"expires_at": tok.ExpiresAt.UTC().Format(time.RFC3339),
	})
	err = s.st.InAuditedTx(r.Context(), entry, func(tx pgx.Tx) error {
		return s.st.ApiTokens.Insert(r.Context(), tx, tok)
	})
	if err != nil {
		if errors.Is(err, domain.ErrConflict) {
			// token_hash 唯一冲突（哈希碰撞，概率可忽略）：整体回滚，让调用方重试。
			s.rejectWrite(w, r, action, objectAPIToken, tok.ID,
				http.StatusConflict, domain.CodeConflict,
				"令牌哈希冲突，请重试", nil, true)
			return
		}
		if errors.Is(err, domain.ErrTx) {
			s.failAuditTx(w, r, action, objectAPIToken, tok.ID, err)
			return
		}
		s.failWriteErr(w, r, action, objectAPIToken, tok.ID, err)
		return
	}
	writeJSON(w, http.StatusCreated, tokenCreatedDTO{
		ID: tok.ID, Token: plaintext, Name: tok.Name,
		CreatedAt: tok.CreatedAt.UTC(), ExpiresAt: tok.ExpiresAt.UTC(),
	})
}

// handleListTokens 是 GET /api/v1/tokens：列出**自己的** PAT（无明文，07 §2.5）。
// 用户令牌数量级是个位数，单页返回即可；信封与 openapi TokenList 对齐（cursor 字段为 null）。
func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	rows, err := s.st.ApiTokens.ListByUser(r.Context(), nil, User(r.Context()))
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	out := make([]tokenDTO, 0, len(rows))
	for i := range rows {
		out = append(out, toTokenDTO(&rows[i]))
	}
	writeJSON(w, http.StatusOK, paged[tokenDTO]{Items: out})
}

// handleRevokeToken 是 DELETE /api/v1/tokens/{token_id}：吊销**自己的** PAT。
// 幂等（重复吊销 200）；他人的 / 不存在的统一 404（不泄露存在性，07 §2.5）。
func (s *Server) handleRevokeToken(w http.ResponseWriter, r *http.Request) {
	s.revokeToken(w, r, User(r.Context()))
}

// handleAdminRevokeToken 是 DELETE /api/v1/admin/tokens/{token_id}：admin 吊销任意人的 PAT。
func (s *Server) handleAdminRevokeToken(w http.ResponseWriter, r *http.Request) {
	s.revokeToken(w, r, "")
}

// revokeToken 是两条吊销路径的共同实现；owner 非空 = 自查通道（只能吊销自己的）。
func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request, owner string) {
	const action = actionTokenRevoked
	ctx := r.Context()
	id := trimSpaceLenient(chi.URLParam(r, "token_id"))
	if id == "" {
		s.rejectValidation(w, r, action, objectAPIToken, "",
			"缺少 token_id", map[string]any{"param": "token_id"})
		return
	}

	var revoked *store.ApiToken
	entry := s.auditEntry(r, action, objectAPIToken, id, map[string]any{})
	err := s.st.InAuditedTx(ctx, entry, func(tx pgx.Tx) error {
		t, err := s.st.ApiTokens.Revoke(ctx, tx, id, owner)
		if err != nil {
			return err
		}
		revoked = t
		// auditEntry 的 Detail 是共享 map：吊销行拿到后补 preview（Insert 在 fn 之后执行）。
		entry.Detail["preview"] = t.Preview
		entry.Detail["owner"] = t.UserSub
		return nil
	})
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			s.rejectWrite(w, r, action, objectAPIToken, id,
				http.StatusNotFound, domain.CodeNotFound,
				"令牌不存在（或不属于当前用户）", map[string]any{"token_id": id}, false)
			return
		}
		if errors.Is(err, domain.ErrTx) {
			s.failAuditTx(w, r, action, objectAPIToken, id, err)
			return
		}
		s.failWriteErr(w, r, action, objectAPIToken, id, err)
		return
	}
	writeJSON(w, http.StatusOK, toTokenDTO(revoked))
}

// handleAdminListTokens 是 GET /api/v1/admin/tokens：全量 PAT 列表（admin，审计 / 应急）。
func (s *Server) handleAdminListTokens(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rows, next, err := s.st.ApiTokens.ListAll(r.Context(), nil,
		q.Get("cursor"), atoiDefault(q.Get("limit"), 50))
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	out := make([]tokenDTO, 0, len(rows))
	for i := range rows {
		out = append(out, toTokenDTO(&rows[i]))
	}
	writeJSON(w, http.StatusOK, paged[tokenDTO]{Items: out, NextCursor: cursorPtr(next), HasMore: next != ""})
}

// trimSpaceLenient 是 strings.TrimSpace 的别名（tokens.go 内统一入口，便于审计检索）。
func trimSpaceLenient(v string) string { return strings.TrimSpace(v) }
