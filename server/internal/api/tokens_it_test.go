package api

// PAT（个人访问令牌，D-83 / 07 §2.5）的集成测试（真 PG；没设 AG_TEST_DATABASE_URL 就 skip）。
//
// 覆盖三条线：
//  1. dev 鉴权下的令牌生命周期：创建（明文只回一次）/ 自查（无明文）/ 吊销（幂等、越权 404）/
//     admin 全量与应急吊销；审计 token_created / token_revoked 落行。
//  2. oidc 鉴权下的 PAT 通道：Bearer ag_pat_… → /me 身份正确（user_sub + 创建时角色快照）、
//     last_used_at 回写、过期 / 吊销 / 未知令牌 → 401。
//  3. Bearer 免 CSRF：用 PAT 直接 POST /tokens（不带 X-CSRF-Token）应成功。

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ucm-system/testplane/server/internal/config"
	"github.com/ucm-system/testplane/server/internal/dbtest"
	"github.com/ucm-system/testplane/server/internal/store"
)

// devTokenEnv 是 dev 鉴权 harness（与 newAdminTestEnv 相同，但显式设 PATMaxTTLDays）。
func devTokenEnv(t *testing.T) *adminTestEnv {
	t.Helper()
	e := newAdminTestEnv(t)
	e.cfg.PATMaxTTLDays = 90
	return e
}

// uniqueTokenSubject 生成每次测试唯一的 dev 身份（同一测试库跨用例复用，避免串数据；
// 原子序号兜底 Windows 时钟粒度——两次 UnixNano 可能同值）。
func uniqueTokenSubject(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("pat-user-%d-%d", time.Now().UnixNano()%1e9, adminNameSeq.Add(1))
}

// createTokenFor 走 API 创建一把令牌，返回 201 应答（含明文）。
func createTokenFor(t *testing.T, e *adminTestEnv, subject, name string) map[string]any {
	t.Helper()
	body := requireStatus(t,
		e.do(http.MethodPost, "/api/v1/tokens", fmt.Sprintf(`{"name":%q}`, name), subject),
		http.StatusCreated)
	if _, ok := body["token"].(string); !ok {
		t.Fatalf("201 应答缺 token 明文: %v", body)
	}
	return body
}

func TestTokensLifecycleDev(t *testing.T) {
	e := devTokenEnv(t)
	alice := uniqueTokenSubject(t)
	bob := uniqueTokenSubject(t)

	// 创建：明文形态 ag_pat_ + 64 hex；id 是 at_ 前缀的不透明串。
	created := createTokenFor(t, e, alice, "laptop-agent")
	plaintext, _ := created["token"].(string)
	tokenID, _ := created["id"].(string)
	if !strings.HasPrefix(plaintext, "ag_pat_") || len(plaintext) != len("ag_pat_")+64 {
		t.Fatalf("明文形态不符: %q", plaintext)
	}
	if _, err := hex.DecodeString(strings.TrimPrefix(plaintext, "ag_pat_")); err != nil {
		t.Fatalf("随机部分不是 hex: %v", err)
	}
	if !strings.HasPrefix(tokenID, "at_") {
		t.Fatalf("id 形态不符: %q", tokenID)
	}
	if created["name"] != "laptop-agent" {
		t.Fatalf("name 回显不符: %v", created["name"])
	}

	// 自查：无明文、无哈希；preview = 明文前 12 字符；未吊销。
	list := requireStatus(t, e.do(http.MethodGet, "/api/v1/tokens", "", alice), http.StatusOK)
	items, _ := list["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("自查应恰好 1 条，实际 %d", len(items))
	}
	item, _ := items[0].(map[string]any)
	if _, exists := item["token"]; exists {
		t.Fatalf("列表绝不能回明文: %v", item)
	}
	if item["preview"] != plaintext[:12] {
		t.Fatalf("preview 应是明文前 12 字符: %v vs %q", item["preview"], plaintext[:12])
	}
	if item["user_sub"] != alice {
		t.Fatalf("user_sub 应是创建者: %v vs %q", item["user_sub"], alice)
	}
	if item["revoked_at"] != nil {
		t.Fatalf("新令牌不应已吊销: %v", item["revoked_at"])
	}
	if strings.Contains(fmt.Sprint(list), hashPATToken(plaintext)) {
		t.Fatal("列表绝不能回哈希")
	}

	// 校验失败：空名 / 非法有效期。
	if rec := e.do(http.MethodPost, "/api/v1/tokens", `{"name":"  "}`, alice); rec.Code != http.StatusBadRequest {
		t.Fatalf("空 name 应 400，实际 %d", rec.Code)
	}
	if rec := e.do(http.MethodPost, "/api/v1/tokens", `{"name":"x","expires_in_days":0}`, alice); rec.Code != http.StatusBadRequest {
		t.Fatalf("expires_in_days=0 应 400，实际 %d", rec.Code)
	}

	// 超上限 clamp 到 AG_PAT_MAX_TTL_DAYS（90）：expires_in_days=5000 被压到 90 天（约 3 个月内）。
	longLived := createTokenFor(t, e, alice, "clamped-5000")
	expiresAt, _ := longLived["expires_at"].(string)
	if exp, err := time.Parse(time.RFC3339, expiresAt); err != nil {
		t.Fatalf("expires_at 不是 RFC3339: %q", expiresAt)
	} else if exp.Sub(time.Now().UTC()) > 91*24*time.Hour {
		t.Fatalf("expires_in_days=5000 应被 clamp 到 90 天: %v", exp)
	}

	// bob 吊销 alice 的令牌 → 404（他人的与不存在同错误，不泄露存在性）。
	if rec := e.do(http.MethodDelete, "/api/v1/tokens/"+tokenID, "", bob); rec.Code != http.StatusNotFound {
		t.Fatalf("越权吊销应 404，实际 %d", rec.Code)
	}

	// alice 自吊销 → 200 + revoked_at；重复吊销幂等 200。
	revoked := requireStatus(t, e.do(http.MethodDelete, "/api/v1/tokens/"+tokenID, "", alice), http.StatusOK)
	if revoked["revoked_at"] == nil {
		t.Fatalf("吊销后 revoked_at 应非空: %v", revoked)
	}
	again := requireStatus(t, e.do(http.MethodDelete, "/api/v1/tokens/"+tokenID, "", alice), http.StatusOK)
	if again["revoked_at"] == nil {
		t.Fatal("幂等吊销应仍返回 revoked_at")
	}

	// admin：全量列表含他人令牌；应急吊销 bob 自己的。
	createTokenFor(t, e, bob, "bob-agent")
	adminList := requireStatus(t, e.do(http.MethodGet, "/api/v1/admin/tokens", "", bob), http.StatusOK)
	adminItems, _ := adminList["items"].([]any)
	if len(adminItems) < 3 {
		t.Fatalf("admin 全量应 ≥3 条（alice 两把 + bob 一把），实际 %d", len(adminItems))
	}
	var bobTokenID string
	for _, it := range adminItems {
		m, _ := it.(map[string]any)
		if m["user_sub"] == bob && m["name"] == "bob-agent" {
			bobTokenID, _ = m["id"].(string)
		}
	}
	if bobTokenID == "" {
		t.Fatal("admin 列表缺 bob 的令牌")
	}
	requireStatus(t, e.do(http.MethodDelete, "/api/v1/admin/tokens/"+bobTokenID, "", bob), http.StatusOK)

	// 审计：token_created / token_revoked 都落了行，且不含明文。
	createdRows := e.auditRows(store.AuditFilter{Action: actionTokenCreated, ObjectType: objectAPIToken})
	if len(createdRows) < 3 {
		t.Fatalf("token_created 审计应 ≥3 条，实际 %d", len(createdRows))
	}
	revokedRows := e.auditRows(store.AuditFilter{Action: actionTokenRevoked, ObjectType: objectAPIToken})
	if len(revokedRows) < 3 {
		t.Fatalf("token_revoked 审计应 ≥3 条（2 自吊销 + 1 admin），实际 %d", len(revokedRows))
	}
	for _, row := range append(createdRows, revokedRows...) {
		if strings.Contains(fmt.Sprint(row.Detail), "ag_pat_") {
			t.Fatal("审计里不能出现明文")
		}
	}
}

// oidcTokenEnv 是 oidc 鉴权 harness：只配 PAT 通道需要的最小 OIDC 字段
// （auth.New 只做字段校验；PAT 分支不触网，不需要真 IdP）。
func oidcTokenEnv(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	dsn, err := dbtest.URL("api-tokens")
	if err != nil {
		t.Fatalf("准备测试库: %v", err)
	}
	if dsn == "" {
		t.Skip("未设置 AG_TEST_DATABASE_URL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := store.New(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("连接测试库: %v", err)
	}
	if err := st.SeedDefaults(ctx); err != nil {
		st.Close()
		t.Fatalf("seed: %v", err)
	}
	cfg := &config.Config{
		APIPrefix:       "/api/v1",
		AuthMode:        "oidc",
		OIDCIssuer:      "https://idp.example.invalid",
		OIDCClientID:    "argus-test",
		OIDCRedirectURL: "http://127.0.0.1:8080/auth/callback",
		SessionSecret:   []byte(strings.Repeat("k", 32)),
		RoleMap:         map[string]string{"tp-ops": "operator", "tp-admins": "admin"},
		StorageRoot:     t.TempDir(),
		PATMaxTTLDays:   90,
	}
	srv := New(Deps{Config: cfg, Store: st, Machines: store.NewMachines(st, nil), Catalog: itTestCatalog()})
	t.Cleanup(func() { st.Close() })
	return srv, st
}

// insertToken 直接经 store 造一把已知明文的令牌（鉴权分支测试的引导凭据）。
func insertToken(t *testing.T, st *store.Store, userSub, role string, expires time.Time) (string, *store.ApiToken) {
	t.Helper()
	plaintext, err := newPATPlaintext()
	if err != nil {
		t.Fatalf("生成明文: %v", err)
	}
	now := time.Now().UTC()
	tok := &store.ApiToken{
		ID:        newAPITokenID(now),
		TokenHash: hashPATToken(plaintext),
		Preview:   plaintext[:12],
		Name:      "it-" + userSub,
		UserSub:   userSub,
		Role:      role,
		CreatedAt: now,
		ExpiresAt: expires,
	}
	if err := st.ApiTokens.Insert(context.Background(), nil, tok); err != nil {
		t.Fatalf("插入令牌: %v", err)
	}
	return plaintext, tok
}

// patDo 发一个带（可选）Bearer 的请求，返回响应记录。
func patDo(t *testing.T, srv *Server, method, path, body, bearer string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestPATAuthOIDC(t *testing.T) {
	srv, st := oidcTokenEnv(t)
	alice := uniqueTokenSubject(t)

	// 有效令牌：/me 返回 user_sub + 创建时的角色快照。
	plaintext, _ := insertToken(t, st, alice, "operator", time.Now().Add(24*time.Hour))
	rec := patDo(t, srv, http.MethodGet, "/api/v1/me", "", plaintext)
	if rec.Code != http.StatusOK {
		t.Fatalf("有效 PAT 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	me := decodeJSONBody(t, rec)
	if me["user"] != alice || me["role"] != "operator" {
		t.Fatalf("身份不符: %v", me)
	}

	// last_used_at 已回写。
	fresh, err := st.ApiTokens.GetByHash(context.Background(), nil, hashPATToken(plaintext))
	if err != nil {
		t.Fatalf("查回令牌: %v", err)
	}
	if fresh.LastUsedAt == nil {
		t.Fatal("鉴权后 last_used_at 应被回写")
	}

	// 过期令牌 → 401。
	expired, _ := insertToken(t, st, alice, "operator", time.Now().Add(-time.Hour))
	if rec := patDo(t, srv, http.MethodGet, "/api/v1/me", "", expired); rec.Code != http.StatusUnauthorized {
		t.Fatalf("过期 PAT 应 401，实际 %d", rec.Code)
	}

	// 吊销后的令牌 → 401。
	revokedPlaintext, revokedRow := insertToken(t, st, alice, "operator", time.Now().Add(24*time.Hour))
	if _, err := st.ApiTokens.Revoke(context.Background(), nil, revokedRow.ID, ""); err != nil {
		t.Fatalf("预置吊销: %v", err)
	}
	if rec := patDo(t, srv, http.MethodGet, "/api/v1/me", "", revokedPlaintext); rec.Code != http.StatusUnauthorized {
		t.Fatalf("已吊销 PAT 应 401，实际 %d", rec.Code)
	}

	// 未知令牌 → 401（形态合法但库里没有）。
	unknown := "ag_pat_" + strings.Repeat("ab", 32)
	if rec := patDo(t, srv, http.MethodGet, "/api/v1/me", "", unknown); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未知 PAT 应 401，实际 %d", rec.Code)
	}

	// Bearer 免 CSRF：用 PAT 直接 POST /tokens（不带 X-CSRF-Token）应 201，
	// 新令牌归属原 token 的 user_sub、角色沿用创建时快照。
	rec = patDo(t, srv, http.MethodPost, "/api/v1/tokens", `{"name":"via-pat"}`, plaintext)
	if rec.Code != http.StatusCreated {
		t.Fatalf("PAT 创建令牌（免 CSRF）应 201，实际 %d: %s", rec.Code, rec.Body.String())
	}
	created := decodeJSONBody(t, rec)
	secondPlaintext, _ := created["token"].(string)
	rows, err := st.ApiTokens.ListByUser(context.Background(), nil, alice)
	if err != nil {
		t.Fatalf("列回 alice 的令牌: %v", err)
	}
	// alice 名下此时有 4 行：3 把预置（有效 / 过期 / 已吊销）+ 1 把经 PAT 创建。
	if len(rows) != 4 {
		t.Fatalf("alice 应有 4 把令牌，实际 %d", len(rows))
	}
	found := false
	for _, row := range rows {
		if row.TokenHash == hashPATToken(secondPlaintext) {
			found = true
			if row.Role != "operator" {
				t.Fatalf("经 PAT 创建的令牌应沿用创建时角色快照: %v", row.Role)
			}
		}
	}
	if !found {
		t.Fatal("经 PAT 创建的令牌不在库里")
	}
}

// TestPATWriteActorSinglePrefix 是 #297 的端到端回归：历史 PAT 的 user_sub 可能
// 已带 user: 前缀；用它鉴权并写 deploy-yaml 后，created_by/updated_by 与审计 actor
// 必须都只有一个前缀（不能出现 user:user:<sub>）。
func TestPATWriteActorSinglePrefix(t *testing.T) {
	srv, st := oidcTokenEnv(t)
	alice := uniqueTokenSubject(t)
	// 直接造一条"历史格式"的令牌：user_sub 带平台前缀。
	plaintext, _ := insertToken(t, st, "user:"+alice, "operator", time.Now().Add(time.Hour))

	// 身份先归一：/me 回裸 subject。
	rec := patDo(t, srv, http.MethodGet, "/api/v1/me", "", plaintext)
	me := requireStatus(t, rec, http.StatusOK)
	if me["user"] != alice {
		t.Fatalf("/me user = %v，期望裸 subject %s", me["user"], alice)
	}

	// 写 deploy-yaml：操作人列与审计 actor 同口径。
	rec = patDo(t, srv, http.MethodPost, "/api/v1/deploy-yamls",
		deployYamlCreateBody("actor-prefix-"+alice, deployYamlV1, "actor check"), plaintext)
	created := requireStatus(t, rec, http.StatusCreated)
	want := "user:" + alice
	if created["created_by"] != want || created["updated_by"] != want {
		t.Fatalf("操作人 = %v / %v，期望 %s（不能有重复前缀）",
			created["created_by"], created["updated_by"], want)
	}
	entryID, _ := created["id"].(string)
	rows, _, err := st.Audits.List(context.Background(), nil,
		store.AuditFilter{Actor: want, ObjectType: "deploy_yaml_entry", ObjectID: entryID, Limit: 20})
	if err != nil {
		t.Fatalf("读审计: %v", err)
	}
	if len(rows) == 0 {
		t.Fatalf("没有 actor=%s 的审计行（说明写成了 user:user:…）", want)
	}
	for _, row := range rows {
		if strings.Contains(row.Actor, "user:user:") {
			t.Fatalf("审计 actor 出现重复前缀: %q", row.Actor)
		}
	}
}
