package api

// OAuth2（无 discovery / id_token）鉴权集成测试：真 PG + 假 IdP；没设 AG_TEST_DATABASE_URL 就 skip。
//
// 覆盖 07 §2 的 oauth2 口径：
//   - /auth/login 302 到 authorize，query 只有 response_type/client_id/redirect_uri/scope/state；
//   - state 不匹配 → 401，且不触发 token 交换；
//   - 正常回调 → 会话 Cookie → /me 返回 user/role；
//   - Cookie 写操作缺 X-CSRF-Token → 403；
//   - Bearer 在 oauth2 模式显式拒绝（无 JWKS）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ucm-system/testplane/server/internal/config"
	"github.com/ucm-system/testplane/server/internal/dbtest"
	"github.com/ucm-system/testplane/server/internal/store"
)

type fakeOAuth2IdP struct {
	srv *httptest.Server

	mu            sync.Mutex
	tokenCalls    int
	userinfoCalls int
}

func newFakeOAuth2IdP(t *testing.T) *fakeOAuth2IdP {
	t.Helper()
	idp := &fakeOAuth2IdP{}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth2/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		target := q.Get("redirect_uri") + "?code=code-ok&state=" + url.QueryEscape(q.Get("state"))
		http.Redirect(w, r, target, http.StatusFound)
	})
	mux.HandleFunc("/oauth2/accesstoken", func(w http.ResponseWriter, r *http.Request) {
		idp.mu.Lock()
		idp.tokenCalls++
		idp.mu.Unlock()
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["grant_type"] != "authorization_code" || body["code"] != "code-ok" ||
			body["client_id"] != "argus" || body["client_secret"] != "secret" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"errorCode":"invalid_grant","errorDesc":"bad request"}`))
			return
		}
		writeJSONRaw(w, map[string]any{"access_token": "at-1", "id_token": "ignored"})
	})
	mux.HandleFunc("/oauth2/userinfo", func(w http.ResponseWriter, r *http.Request) {
		idp.mu.Lock()
		idp.userinfoCalls++
		idp.mu.Unlock()
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["access_token"] != "at-1" || body["scope"] != "base.profile" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errorCode":"invalid_token","errorDesc":"bad token"}`))
			return
		}
		writeJSONRaw(w, map[string]any{"data": map[string]any{
			"employeeNumber": 10086,
			"displayName":    "张三",
			"email":          "zhangsan@example.com",
			"groups":         []string{"tp-ops"},
		}})
	})
	idp.srv = httptest.NewServer(mux)
	t.Cleanup(idp.srv.Close)
	return idp
}

func (f *fakeOAuth2IdP) base() string { return f.srv.URL }

func (f *fakeOAuth2IdP) tokenCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokenCalls
}

// oauth2TestServer 起一个 oauth2 模式的 api.Server（假 IdP + 真 PG）。
func oauth2TestServer(t *testing.T, idp *fakeOAuth2IdP) *Server {
	t.Helper()
	dsn, err := dbtest.URL("api")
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
		APIPrefix:            "/api/v1",
		AuthMode:             "oauth2",
		Env:                  "dev",
		StorageRoot:          t.TempDir(),
		RunnerTimeoutDefault: time.Hour,
		RunnerTimeoutMax:     24 * time.Hour,
		TaskMaxRunners:       200,
		AttemptMax:           3,
		MaxGlobalConcurrency: 4,
		DeployTimeout:        72 * time.Hour,
		SSEReplayWindow:      24 * time.Hour,
		OIDCClientID:         "argus",
		OIDCClientSecret:     "secret",
		OIDCRedirectURL:      "http://testplane.local/auth/callback",
		OIDCScopes:           nil, // → base.profile
		OIDCRoleClaim:        "groups",
		RoleMap:              map[string]string{"tp-admins": "admin", "tp-ops": "operator"},
		OAuth2AuthorizeURL:   idp.base() + "/oauth2/authorize",
		OAuth2TokenURL:       idp.base() + "/oauth2/accesstoken",
		OAuth2UserinfoURL:    idp.base() + "/oauth2/userinfo",
		OAuth2SubjectField:   "employeeNumber",
		OAuth2GroupsField:    "groups",
		SessionSecret:        []byte("0123456789abcdef0123456789abcdef"),
		SessionCookie:        "ag_session",
		SessionTTL:           time.Hour,
		SessionSecure:        false, // httptest 用 http
	}
	srv := New(Deps{Config: cfg, Store: st, Machines: store.NewMachines(st, nil), Catalog: itTestCatalog()})
	t.Cleanup(func() { st.Close() })
	return srv
}

// TestAuthLogin_DevMode404：dev 没有登录流程，/auth/login 必须 404（与 oauth2 的 302 互斥）。
func TestAuthLogin_DevMode404(t *testing.T) {
	env := newAdminTestEnv(t)
	rec := env.do(http.MethodGet, "/auth/login?return=/tasks", "", "dev")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("dev /auth/login status = %d, 期望 404（body=%s）", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "没有登录流程") {
		t.Fatalf("dev /auth/login 错误消息异常: %s", rec.Body.String())
	}
}

func TestOAuth2_LoginFlow(t *testing.T) {
	idp := newFakeOAuth2IdP(t)
	srv := oauth2TestServer(t, idp)

	// 1) 登录跳转：oauth2 不得带 nonce / PKCE。
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/login?return=/tasks", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("login status = %d, body=%s", rec.Code, rec.Body.String())
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("解析 Location: %v", err)
	}
	q := loc.Query()
	if !strings.HasSuffix(loc.Path, "/oauth2/authorize") ||
		q.Get("response_type") != "code" || q.Get("client_id") != "argus" ||
		q.Get("scope") != "base.profile" || q.Get("state") == "" {
		t.Fatalf("授权 URL 参数异常: %s", loc)
	}
	if q.Has("nonce") || q.Has("code_challenge") {
		t.Fatalf("oauth2 授权 URL 不得带 nonce/PKCE: %s", loc)
	}
	var tx *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "tp_auth_tx" {
			tx = c
		}
	}
	if tx == nil {
		t.Fatal("登录未下发 tp_auth_tx 中间态 Cookie")
	}

	// 2) state 错误 → 401，且不触发 token 交换。
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?code=code-ok&state=wrong", nil)
	req.AddCookie(tx)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("错误 state status = %d, 期望 401（body=%s）", rec.Code, rec.Body.String())
	}
	if idp.tokenCallCount() != 0 {
		t.Fatalf("state 错误时不应调 token 端点，实际 %d 次", idp.tokenCallCount())
	}

	// 2b) 伪造 code → token 端点回业务错误 → 401，消息带错误码与描述。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet,
		"/auth/callback?code=forged&state="+url.QueryEscape(q.Get("state")), nil)
	req.AddCookie(tx)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("伪造 code status = %d, 期望 401（body=%s）", rec.Code, rec.Body.String())
	}
	for _, want := range []string{"invalid_grant", "bad request"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("401 消息缺少 IdP 错误码/描述 %q: %s", want, rec.Body.String())
		}
	}

	// 3) 正常回调 → 会话 Cookie + 302 回跳。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet,
		"/auth/callback?code=code-ok&state="+url.QueryEscape(q.Get("state")), nil)
	req.AddCookie(tx)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("callback status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Location"); got != "/tasks" {
		t.Fatalf("callback 应回跳 /tasks，得到 %q", got)
	}
	var session *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "ag_session" {
			session = c
		}
	}
	if session == nil || session.Value == "" || !session.HttpOnly || session.SameSite != http.SameSiteLaxMode {
		t.Fatalf("会话 Cookie 异常: %+v", session)
	}

	// 4) /me：身份、角色、CSRF。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.AddCookie(session)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/me status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var me struct {
		User   string   `json:"user"`
		Role   string   `json:"role"`
		Groups []string `json:"groups"`
		CSRF   string   `json:"csrf_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil {
		t.Fatalf("解析 /me: %v", err)
	}
	if me.User != "10086" || me.Role != "operator" || me.CSRF == "" ||
		len(me.Groups) != 1 || me.Groups[0] != "tp-ops" {
		t.Fatalf("/me 异常: %+v", me)
	}

	// 5) Cookie 写操作缺 CSRF → 403。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(session)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("缺 CSRF 的写操作 status = %d, 期望 403（body=%s）", rec.Code, rec.Body.String())
	}
	// 带正确 CSRF → 不再被 403 拦（空 body 由业务层报 400）。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", me.CSRF)
	req.AddCookie(session)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code == http.StatusForbidden || rec.Code == http.StatusUnauthorized {
		t.Fatalf("带 CSRF 的写操作不应被鉴权拦截: %d %s", rec.Code, rec.Body.String())
	}

	// 6) Bearer 显式拒绝。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer some-jwt")
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("Bearer status = %d, 期望 401", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "oauth2 模式只支持浏览器会话 Cookie") {
		t.Fatalf("Bearer 错误消息应说明原因: %s", rec.Body.String())
	}
}
