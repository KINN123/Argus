package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSessionCodecRoundTripAndTamper(t *testing.T) {
	c := SessionCodec{Secret: []byte("0123456789abcdef0123456789abcdef")}
	s := Session{Sub: "alice", Role: RoleOperator, Groups: []string{"tp-ops"}, Exp: time.Now().Add(time.Hour).Unix()}
	tok, err := c.Seal(s)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	var got Session
	if err := c.Open(tok, &got); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if got.Sub != s.Sub || got.Role != s.Role || len(got.Groups) != 1 {
		t.Fatalf("往返不一致: %+v", got)
	}
	// 篡改 payload → 签名不符
	parts := strings.SplitN(tok, ".", 2)
	tampered := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"evil"}`)) + "." + parts[1]
	if err := c.Open(tampered, &got); err == nil {
		t.Fatal("篡改后的会话必须被拒")
	}
	// 换密钥 → 拒
	other := SessionCodec{Secret: []byte("ffffffffffffffffffffffffffffffff")}
	if err := other.Open(tok, &got); err == nil {
		t.Fatal("跨密钥会话必须被拒")
	}
}

func TestCSRFTokenStableAndBound(t *testing.T) {
	c := SessionCodec{Secret: []byte("0123456789abcdef0123456789abcdef")}
	s1 := Session{Sub: "alice", Exp: 1000}
	s2 := Session{Sub: "bob", Exp: 1000}
	if c.CSRFToken(s1) == "" || c.CSRFToken(s1) != c.CSRFToken(s1) {
		t.Fatal("CSRF token 必须稳定非空")
	}
	if c.CSRFToken(s1) == c.CSRFToken(s2) {
		t.Fatal("不同用户必须得到不同 CSRF token")
	}
}

func TestRoleMapper(t *testing.T) {
	m := RoleMapper{Claim: "groups", Map: map[string]string{
		"tp-admins": RoleAdmin, "tp-ops": RoleOperator,
	}}
	cases := []struct {
		groups []string
		want   string
	}{
		{[]string{"tp-ops"}, RoleOperator},
		{[]string{"tp-admins"}, RoleAdmin},
		{[]string{"tp-ops", "tp-admins"}, RoleAdmin}, // 取最高
		{[]string{"other"}, RoleOperator},            // 未命中 → 默认 operator
		{nil, RoleOperator},
	}
	for _, c := range cases {
		if got := m.RoleFor(c.groups); got != c.want {
			t.Fatalf("RoleFor(%v) = %q, 期望 %q", c.groups, got, c.want)
		}
	}

	// 通配 `*`：未命中名单者一律取通配值（临时/内网环境用）；命中名单仍优先。
	star := RoleMapper{Claim: "groups", Map: map[string]string{"*": RoleAdmin, "tp-ops": RoleOperator}}
	if got := star.RoleFor([]string{"other"}); got != RoleAdmin {
		t.Fatalf("通配 * 未生效，RoleFor = %q", got)
	}
	if got := star.RoleFor([]string{"tp-ops"}); got != RoleOperator {
		t.Fatalf("命中名单应优先于 *，RoleFor = %q", got)
	}
	if !AtLeast(RoleAdmin, RoleOperator) || AtLeast(RoleViewer, RoleOperator) {
		t.Fatal("AtLeast 实现错误")
	}
}

// TestSafeReturn 是票 #27-1 的验收：反斜杠/编码变体不得绕过白名单，
// 任何情况下返回值都必须以 "/" 开头且不含 host（不会跳出站内）。
func TestSafeReturn(t *testing.T) {
	cases := map[string]string{
		// 合法：白名单路由原样返回（归一后）
		"/runs/r-1":          "/runs/r-1",
		"/runs":              "/runs",
		"/tasks":             "/tasks",
		"/submit":            "/submit",
		"/runs/../etc":       "/", // 归一后是 /etc，不在白名单 → 回 /
		"/runs/r-1?tab=logs": "/runs/r-1?tab=logs",
		"":                   "/",
		// 开放重定向变体：全部回 /
		"/\\evil.com":         "/",
		"/%5Cevil.com":        "/",
		"%5c%2f":              "/",
		"//evil.com":          "/",
		"//evil.com/x":        "/",
		"https://evil.com":    "/",
		"http://evil.com":     "/",
		"javascript:alert(1)": "/",
		"evil.com":            "/",
		"/runs-evil":          "/",
		"/\\evil.com/x":       "/",
	}
	for in, want := range cases {
		got := safeReturn(in)
		if got != want {
			t.Fatalf("safeReturn(%q) = %q, 期望 %q", in, got, want)
		}
		// 通用不变量：结果必须是站内绝对路径，且不带 host/scheme。
		if !strings.HasPrefix(got, "/") || strings.HasPrefix(got, "//") || strings.Contains(got, "evil") {
			t.Fatalf("safeReturn(%q) = %q 不安全", in, got)
		}
	}
}

// fakeJWTIdP 是最小 JWKS 提供方（只测 VerifyJWT，不走浏览器流）。
func fakeJWTIdP(t *testing.T, clientID string) (*httptest.Server, *rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("生成 key: %v", err)
	}
	kid := "kid-1"
	mux := http.NewServeMux()
	var base string
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": base, "authorization_endpoint": base + "/authorize",
			"token_endpoint": base + "/token", "jwks_uri": base + "/jwks",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString([]byte{1, 0, 1}),
		}}})
	})
	srv := httptest.NewServer(mux)
	base = srv.URL
	t.Cleanup(srv.Close)
	return srv, key, kid
}

func signTestJWT(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any, alg string) string {
	t.Helper()
	hb, _ := json.Marshal(map[string]any{"alg": alg, "typ": "JWT", "kid": kid})
	cb, _ := json.Marshal(claims)
	signing := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	if alg != "RS256" {
		return signing + "." + base64.RawURLEncoding.EncodeToString([]byte("bogus"))
	}
	digest := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("签名: %v", err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestVerifyJWT(t *testing.T) {
	srv, key, kid := fakeJWTIdP(t, "testplane")
	p := &Provider{Issuer: srv.URL, ClientID: "testplane"}

	good := signTestJWT(t, key, kid, map[string]any{
		"iss": srv.URL, "sub": "alice", "aud": "testplane",
		"groups": []string{"tp-ops"}, "exp": time.Now().Add(5 * time.Minute).Unix(),
	}, "RS256")
	claims, raw, err := p.VerifyJWT(context.Background(), good)
	if err != nil {
		t.Fatalf("合法 token 被拒: %v", err)
	}
	if claims.Subject != "alice" || len(claims.Groups) != 1 {
		t.Fatalf("claims 异常: %+v", claims)
	}
	if groupsFrom(raw, "groups")[0] != "tp-ops" {
		t.Fatalf("groups 提取异常: %v", raw["groups"])
	}

	bad := []struct {
		name   string
		token  string
		reason string
	}{
		{"过期", signTestJWT(t, key, kid, map[string]any{
			"iss": srv.URL, "sub": "a", "aud": "testplane", "exp": time.Now().Add(-5 * time.Minute).Unix(),
		}, "RS256"), "exp"},
		{"错误 aud", signTestJWT(t, key, kid, map[string]any{
			"iss": srv.URL, "sub": "a", "aud": "other", "exp": time.Now().Add(5 * time.Minute).Unix(),
		}, "RS256"), "aud"},
		{"错误 iss", signTestJWT(t, key, kid, map[string]any{
			"iss": "https://evil", "sub": "a", "aud": "testplane", "exp": time.Now().Add(5 * time.Minute).Unix(),
		}, "RS256"), "iss"},
		{"alg 混淆", signTestJWT(t, key, kid, map[string]any{
			"iss": srv.URL, "sub": "a", "aud": "testplane", "exp": time.Now().Add(5 * time.Minute).Unix(),
		}, "HS256"), "alg"},
		{"缺少 exp", signTestJWT(t, key, kid, map[string]any{
			"iss": srv.URL, "sub": "a", "aud": "testplane",
		}, "RS256"), "exp"},
	}
	for _, c := range bad {
		if _, _, err := p.VerifyJWT(context.Background(), c.token); err == nil {
			t.Fatalf("%s 场景必须被拒", c.name)
		}
	}
}

func TestPKCEChallenge(t *testing.T) {
	// RFC 7636 附录 B 的示例 verifier。
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const want = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if got := PKCEChallenge(verifier); got != want {
		t.Fatalf("PKCEChallenge = %q, 期望 %q", got, want)
	}
}

// D-82：Genet 的 ID token 不含 groups → AG_ADMIN_USERS 白名单兜底 admin。
func TestRoleForSubjectAdminUsers(t *testing.T) {
	m := RoleMapper{Claim: "groups", Map: map[string]string{
		"tp-admins": RoleAdmin, "tp-ops": RoleOperator,
	}}
	admins := normalizeUsers([]string{" Alice ", "", "BOB"})

	cases := []struct {
		sub    string
		groups []string
		want   string
	}{
		{"alice", nil, RoleAdmin},                // 白名单命中（大小写 / 空白不敏感）
		{"bob", []string{"other"}, RoleAdmin},    // claims 未命中 → 白名单兜底
		{"carol", nil, RoleOperator},             // 都不命中 → 默认 operator
		{"alice", []string{"tp-ops"}, RoleAdmin}, // 映射 operator + 白名单 → 取更高
		{"dave", []string{"tp-ops"}, RoleOperator},
		{"", nil, RoleOperator}, // 空 sub 不会误命中白名单，落到默认 operator
	}
	for _, c := range cases {
		if got := m.RoleForSubject(c.sub, c.groups, admins); got != c.want {
			t.Fatalf("RoleForSubject(%q, %v) = %q, 期望 %q", c.sub, c.groups, got, c.want)
		}
	}
}

// TestFromRequestPATBranch 是 D-83 的鉴权分支验收：
// ag_pat_ 前缀 → 查库回调；其余 → JWT；dev 模式下 PAT 前缀只是普通 subject。
func TestFromRequestPATBranch(t *testing.T) {
	identity := &Identity{User: "alice", Role: RoleOperator, Groups: []string{"tp-ops"}, Via: "pat"}
	newAuthn := func(lookup func(ctx context.Context, token string) (*Identity, error)) *Authenticator {
		t.Helper()
		a, err := New(Config{
			Mode: "oidc", Issuer: "https://idp.example.invalid", ClientID: "argus",
			RedirectURL: "http://127.0.0.1:8080/auth/callback",
			// SessionSecret ≥32B：New 的 oidc 模式字段校验（PAT 分支不触网，无需真 IdP）。
			SessionSecret: []byte(strings.Repeat("k", 32)),
			PATLookup:     lookup,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return a
	}
	reqWith := func(bearer string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil)
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		return r
	}

	called := false
	a := newAuthn(func(ctx context.Context, token string) (*Identity, error) {
		called = true
		if token != "ag_pat_abc" {
			t.Fatalf("lookup 收到 %q", token)
		}
		return identity, nil
	})
	id, err := a.FromRequest(reqWith("ag_pat_abc"))
	if err != nil || !called {
		t.Fatalf("PAT 分支应调用 lookup: id=%+v err=%v", id, err)
	}
	if id.Via != "pat" || id.User != "alice" || id.Role != RoleOperator {
		t.Fatalf("identity 不符: %+v", id)
	}

	// lookup 拒绝 → 包装 ErrUnauthenticated（failAuth 映射 401）。
	a2 := newAuthn(func(ctx context.Context, token string) (*Identity, error) {
		return nil, fmt.Errorf("%w: 已吊销", ErrUnauthenticated)
	})
	if _, err := a2.FromRequest(reqWith("ag_pat_x")); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("lookup 拒绝应包装 ErrUnauthenticated: %v", err)
	}

	// 未接线 → 401（PAT 鉴权未启用）。
	a3 := newAuthn(nil)
	if _, err := a3.FromRequest(reqWith("ag_pat_x")); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("PAT 未接线应 ErrUnauthenticated: %v", err)
	}

	// 非 ag_pat_ 前缀 → JWT 分支，lookup 不应被调用。
	called = false
	if _, err := a.FromRequest(reqWith("eyJhbGciOiJSUzI1NiJ9.abc.def")); err == nil || called {
		t.Fatalf("非 PAT 前缀不应走 lookup（err=%v called=%v）", err, called)
	}

	// dev 模式：Bearer <subject> 即身份，PAT 前缀只是普通 subject，lookup 不被调用。
	dev, err := New(Config{Mode: "dev", PATLookup: func(ctx context.Context, token string) (*Identity, error) {
		t.Fatal("dev 模式不应调用 PATLookup")
		return nil, nil
	}})
	if err != nil {
		t.Fatalf("New dev: %v", err)
	}
	id, err = dev.FromRequest(reqWith("ag_pat_whatever"))
	if err != nil || id.User != "ag_pat_whatever" {
		t.Fatalf("dev 模式 PAT 前缀就是普通 subject: %+v %v", id, err)
	}
}

// TestNormalizeSubject 覆盖身份边界的归一规则（#297）：
// 只剥重复的 user: 前缀，正常 subject 与其它 actor 形态不受影响。
func TestNormalizeSubject(t *testing.T) {
	cases := []struct{ in, want string }{
		{"alice", "alice"},
		{" 00943866 ", "00943866"},
		{"user:alice", "alice"},
		{"user:user:alice", "alice"},
		{"system:orchestrator", "system:orchestrator"},
		{"anonymous", "anonymous"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := NormalizeSubject(tc.in); got != tc.want {
			t.Fatalf("NormalizeSubject(%q) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}
