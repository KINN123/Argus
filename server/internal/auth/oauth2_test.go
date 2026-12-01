package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeOAuth2IdP 是最小"授权码 + 私有 userinfo"IdP：只实现 token 与 userinfo 两个端点。
type fakeOAuth2IdP struct {
	srv *httptest.Server

	mu            sync.Mutex
	tokenCalls    int
	userinfoCalls int
	tokenBody     map[string]any
	userinfoBody  map[string]any
	tokenResp     string
	tokenStatus   int
	userinfoResp  string
	userinfoError int
}

func newFakeOAuth2IdP(t *testing.T) *fakeOAuth2IdP {
	t.Helper()
	idp := &fakeOAuth2IdP{
		tokenResp:    `{"access_token":"at-secret","id_token":"ignored"}`,
		tokenStatus:  http.StatusOK,
		userinfoResp: `{"data":{"employeeNumber":10086,"displayName":"张三","email":"zhangsan@example.com","groups":["g1","g2"]}}`,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth2/accesstoken", func(w http.ResponseWriter, r *http.Request) {
		idp.mu.Lock()
		idp.tokenCalls++
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		idp.tokenBody = body
		status, resp := idp.tokenStatus, idp.tokenResp
		idp.mu.Unlock()
		if ct := r.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Errorf("token Content-Type = %q，期望 application/json", ct)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(resp))
	})
	mux.HandleFunc("/oauth2/userinfo", func(w http.ResponseWriter, r *http.Request) {
		idp.mu.Lock()
		idp.userinfoCalls++
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		idp.userinfoBody = body
		status, resp := idp.userinfoError, idp.userinfoResp
		idp.mu.Unlock()
		if status == 0 {
			status = http.StatusOK
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(resp))
	})
	idp.srv = httptest.NewServer(mux)
	t.Cleanup(idp.srv.Close)
	return idp
}

func (f *fakeOAuth2IdP) base() string { return f.srv.URL }

func (f *fakeOAuth2IdP) calls() (token, userinfo int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokenCalls, f.userinfoCalls
}

func TestOAuth2LoginURL(t *testing.T) {
	p := NewOAuth2Provider(OAuth2Config{
		AuthorizeURL: "https://idp.example.com/saaslogin1/oauth2/authorize?tenant=t1",
		ClientID:     "argus-client",
		RedirectURL:  "https://argus.example.com/auth/callback",
	}, nil)
	raw, err := p.LoginURL("state-1")
	if err != nil {
		t.Fatalf("LoginURL: %v", err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("解析 URL: %v", err)
	}
	if u.Host != "idp.example.com" || !strings.HasSuffix(u.Path, "/oauth2/authorize") {
		t.Fatalf("授权端点异常: %s", raw)
	}
	q := u.Query()
	want := map[string]string{
		"response_type": "code",
		"client_id":     "argus-client",
		"redirect_uri":  "https://argus.example.com/auth/callback",
		"scope":         "base.profile",
		"state":         "state-1",
		"tenant":        "t1", // 原有 query 保留
	}
	for k, v := range want {
		if got := q.Get(k); got != v {
			t.Errorf("query[%s] = %q，期望 %q", k, got, v)
		}
	}
	for _, forbidden := range []string{"nonce", "code_challenge", "code_challenge_method"} {
		if q.Has(forbidden) {
			t.Errorf("oauth2 授权 URL 不得包含 %s", forbidden)
		}
	}

	for _, bad := range []OAuth2Config{
		{},
		{AuthorizeURL: "not-a-absolute-url"},
		{AuthorizeURL: "://bad"},
	} {
		if _, err := NewOAuth2Provider(bad, nil).LoginURL("s"); err == nil {
			t.Errorf("非法 authorize_url %q 应报错", bad.AuthorizeURL)
		}
	}
}

func TestOAuth2ExchangeSuccess(t *testing.T) {
	idp := newFakeOAuth2IdP(t)
	p := NewOAuth2Provider(OAuth2Config{
		AuthorizeURL: idp.base() + "/oauth2/authorize",
		TokenURL:     idp.base() + "/oauth2/accesstoken",
		UserinfoURL:  idp.base() + "/oauth2/userinfo",
		ClientID:     "argus",
		ClientSecret: "s3cret",
		RedirectURL:  "https://argus.example.com/auth/callback",
		GroupsField:  "groups",
	}, idp.srv.Client())

	ident, err := p.Exchange(context.Background(), "code-1")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if ident.Subject != "10086" || ident.Display != "张三" ||
		ident.Email != "zhangsan@example.com" {
		t.Fatalf("identity 异常: %+v", ident)
	}
	if len(ident.Groups) != 2 || ident.Groups[0] != "g1" || ident.Groups[1] != "g2" {
		t.Fatalf("groups 异常: %v", ident.Groups)
	}
	if ident.Raw["employeeNumber"] != float64(10086) {
		t.Fatalf("Raw 应保留剥壳后的原始档案: %+v", ident.Raw)
	}

	tokBody := idp.tokenBody
	for k, want := range map[string]string{
		"client_id":     "argus",
		"client_secret": "s3cret",
		"redirect_uri":  "https://argus.example.com/auth/callback",
		"grant_type":    "authorization_code",
		"code":          "code-1",
	} {
		if got, _ := tokBody[k].(string); got != want {
			t.Errorf("token 请求体 %s = %v，期望 %q", k, tokBody[k], want)
		}
	}
	uiBody := idp.userinfoBody
	if uiBody["client_id"] != "argus" || uiBody["access_token"] != "at-secret" ||
		uiBody["scope"] != "base.profile" {
		t.Errorf("userinfo 请求体异常: %+v", uiBody)
	}
}

func TestOAuth2FieldParsing(t *testing.T) {
	m := map[string]any{
		"str":    "  hello  ",
		"num":    float64(42),
		"float":  1.5,
		"flag":   true,
		"off":    false,
		"empty":  "   ",
		"groups": []any{"a", 3, " b ", ""},
		"list":   []string{"x", " ", "y"},
		"csv":    " p1, p2; p3  p4 ",
	}
	if got := fieldString(m, "str"); got != "hello" {
		t.Errorf("string 字段 = %q", got)
	}
	if got := fieldString(m, "num"); got != "42" {
		t.Errorf("整数值浮点 = %q，期望 42", got)
	}
	if got := fieldString(m, "float"); got != "1.5" {
		t.Errorf("浮点 = %q，期望 1.5", got)
	}
	if got := fieldString(m, "flag"); got != "true" {
		t.Errorf("bool = %q", got)
	}
	if got := fieldString(m, "off"); got != "false" {
		t.Errorf("bool false = %q", got)
	}
	if got := fieldString(m, "missing"); got != "" {
		t.Errorf("缺失字段 = %q", got)
	}

	if got := fieldList(m, "groups"); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("[]any 只取字符串: %v", got)
	}
	if got := fieldList(m, "list"); len(got) != 2 || got[0] != "x" || got[1] != "y" {
		t.Errorf("[]string = %v", got)
	}
	if got := fieldList(m, "csv"); len(got) != 4 || got[3] != "p4" {
		t.Errorf("分隔字符串 = %v", got)
	}

	p := NewOAuth2Provider(OAuth2Config{SubjectField: "uid", DisplayField: "nick", GroupsField: "missing"}, nil)
	profile := map[string]any{"uid": 7, "employeeNumber": "E7", "nick": "小七", "groups": []any{"g"}}
	if got := p.subjectOf(profile); got != "7" {
		t.Errorf("自定义 SubjectField = %q", got)
	}
	if got := p.displayOf(profile); got != "小七" {
		t.Errorf("自定义 DisplayField = %q", got)
	}
	// GroupsField 取不到 → 用户标识即唯一组。
	if got := p.groupsOf(profile, "7"); len(got) != 1 || got[0] != "7" {
		t.Errorf("groups 退化 = %v", got)
	}
	// DisplayField 命中为空 → 退化为 subject。
	emptyDisplay := NewOAuth2Provider(OAuth2Config{DisplayField: "missing"}, nil)
	if got := emptyDisplay.displayOf(profile); got != "" {
		t.Errorf("DisplayField 缺失应为空（由 Exchange 退化为 subject），得到 %q", got)
	}
}

func TestOAuth2ExchangeErrors(t *testing.T) {
	newProvider := func(idp *fakeOAuth2IdP) *OAuth2Provider {
		return NewOAuth2Provider(OAuth2Config{
			TokenURL:    idp.base() + "/oauth2/accesstoken",
			UserinfoURL: idp.base() + "/oauth2/userinfo",
			ClientID:    "argus",
			RedirectURL: "https://argus.example.com/auth/callback",
		}, idp.srv.Client())
	}

	t.Run("token 业务错误带错误码与描述", func(t *testing.T) {
		idp := newFakeOAuth2IdP(t)
		idp.tokenResp = `{"errorCode":"invalid_grant","errorDesc":"code 已被使用"}`
		_, err := newProvider(idp).Exchange(context.Background(), "c")
		if !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("应为 ErrUnauthenticated: %v", err)
		}
		if !strings.Contains(err.Error(), "invalid_grant") || !strings.Contains(err.Error(), "code 已被使用") {
			t.Fatalf("错误消息缺少错误码/描述: %v", err)
		}
	})

	t.Run("token error/error_description", func(t *testing.T) {
		idp := newFakeOAuth2IdP(t)
		idp.tokenResp = `{"error":"invalid_request","error_description":"bad redirect"}`
		_, err := newProvider(idp).Exchange(context.Background(), "c")
		if !errors.Is(err, ErrUnauthenticated) ||
			!strings.Contains(err.Error(), "invalid_request") ||
			!strings.Contains(err.Error(), "bad redirect") {
			t.Fatalf("错误消息异常: %v", err)
		}
	})

	t.Run("缺少 access_token 带原文", func(t *testing.T) {
		idp := newFakeOAuth2IdP(t)
		idp.tokenResp = `{"foo":"bar"}`
		_, err := newProvider(idp).Exchange(context.Background(), "c")
		if !errors.Is(err, ErrUnauthenticated) || !strings.Contains(err.Error(), `"foo":"bar"`) {
			t.Fatalf("错误消息应带截断响应体: %v", err)
		}
	})

	t.Run("token 5xx 是传输层失败", func(t *testing.T) {
		idp := newFakeOAuth2IdP(t)
		idp.tokenStatus = http.StatusBadGateway
		idp.tokenResp = `upstream down`
		_, err := newProvider(idp).Exchange(context.Background(), "c")
		if err == nil || !strings.Contains(err.Error(), "502") || !strings.Contains(err.Error(), "upstream down") {
			t.Fatalf("5xx 错误消息异常: %v", err)
		}
	})

	t.Run("userinfo errorCode", func(t *testing.T) {
		idp := newFakeOAuth2IdP(t)
		idp.userinfoResp = `{"errorCode":"403","errorDesc":"无权访问"}`
		_, err := newProvider(idp).Exchange(context.Background(), "c")
		if !errors.Is(err, ErrUnauthenticated) ||
			!strings.Contains(err.Error(), "403") ||
			!strings.Contains(err.Error(), "无权访问") {
			t.Fatalf("错误消息异常: %v", err)
		}
	})

	t.Run("userinfo 非 JSON", func(t *testing.T) {
		idp := newFakeOAuth2IdP(t)
		idp.userinfoResp = `not-json`
		_, err := newProvider(idp).Exchange(context.Background(), "c")
		if !errors.Is(err, ErrUnauthenticated) || !strings.Contains(err.Error(), "not-json") {
			t.Fatalf("错误消息应带原文: %v", err)
		}
	})

	t.Run("缺少用户标识时列出尝试字段与实际字段", func(t *testing.T) {
		idp := newFakeOAuth2IdP(t)
		idp.userinfoResp = `{"data":{"dept":"x","mobile":"123"}}`
		_, err := newProvider(idp).Exchange(context.Background(), "c")
		if !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("应为 ErrUnauthenticated: %v", err)
		}
		for _, want := range []string{"employeeNumber", "dept", "mobile"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("错误消息缺少 %q: %v", want, err)
			}
		}
	})

	t.Run("自定义 SubjectField 不回退", func(t *testing.T) {
		idp := newFakeOAuth2IdP(t)
		idp.userinfoResp = `{"data":{"employeeNumber":1,"displayName":"x"}}`
		p := NewOAuth2Provider(OAuth2Config{
			TokenURL:     idp.base() + "/oauth2/accesstoken",
			UserinfoURL:  idp.base() + "/oauth2/userinfo",
			ClientID:     "argus",
			RedirectURL:  "https://argus.example.com/auth/callback",
			SubjectField: "staffNo",
		}, idp.srv.Client())
		_, err := p.Exchange(context.Background(), "c")
		if err == nil || !strings.Contains(err.Error(), "staffNo") {
			t.Fatalf("自定义 SubjectField 缺失应报错并提到 staffNo: %v", err)
		}
	})
}

// TestAuthenticatorOAuth2Flow 覆盖验收 2/3/4/5/6/7/8：登录跳转、state、会话、CSRF、
// 角色映射与 Bearer 拒绝都在 auth 层自证（不依赖数据库）。
func TestAuthenticatorOAuth2Flow(t *testing.T) {
	idp := newFakeOAuth2IdP(t)

	var (
		logMu sync.Mutex
		logs  []string
	)
	a, err := New(Config{
		Mode:          "oauth2",
		RoleClaim:     "groups",
		RoleMap:       map[string]string{"g1": "operator", "g2": "admin"},
		SessionSecret: []byte("0123456789abcdef0123456789abcdef"),
		TTL:           time.Hour,
		Logf: func(msg string, args ...any) {
			logMu.Lock()
			defer logMu.Unlock()
			logs = append(logs, fmt.Sprint(append([]any{msg}, args...)...))
		},
		OAuth2: &OAuth2Config{
			AuthorizeURL: idp.base() + "/oauth2/authorize",
			TokenURL:     idp.base() + "/oauth2/accesstoken",
			UserinfoURL:  idp.base() + "/oauth2/userinfo",
			ClientID:     "argus",
			ClientSecret: "s3cret",
			RedirectURL:  "https://argus.example.com/auth/callback",
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !a.HasLoginFlow() {
		t.Fatal("oauth2 模式必须提供登录流程")
	}
	// 注入测试 HTTP client（provider 已用默认 client；这里换成 httptest 的）。
	a.oauth2.HTTP = idp.srv.Client()

	redirect, tx, err := a.Begin(context.Background(), "/tasks/../etc")
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	u, err := url.Parse(redirect)
	if err != nil {
		t.Fatalf("解析 redirect: %v", err)
	}
	q := u.Query()
	if q.Get("response_type") != "code" || q.Get("client_id") != "argus" ||
		q.Get("redirect_uri") != "https://argus.example.com/auth/callback" ||
		q.Get("scope") != "base.profile" || q.Get("state") == "" {
		t.Fatalf("授权 URL 参数异常: %s", redirect)
	}
	if q.Has("nonce") || q.Has("code_challenge") {
		t.Fatalf("oauth2 不得带 nonce/PKCE: %s", redirect)
	}
	if tx == nil || tx.Name != txCookieName || tx.Value == "" {
		t.Fatalf("中间态 Cookie 异常: %+v", tx)
	}

	// state 错误 → 401，且不触发 token 交换。
	badReq := httptest.NewRequest(http.MethodGet, "/auth/callback", nil)
	badReq.AddCookie(tx)
	if _, _, err := a.Complete(context.Background(), badReq, "code-1", "wrong-state"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("state 不匹配应 401: %v", err)
	}
	if token, _ := idp.calls(); token != 0 {
		t.Fatalf("state 错误时不应调 token 端点，实际调用 %d 次", token)
	}

	// code 为空 → 401，且不触发 token 交换。
	emptyReq := httptest.NewRequest(http.MethodGet, "/auth/callback", nil)
	emptyReq.AddCookie(tx)
	if _, _, err := a.Complete(context.Background(), emptyReq, "", q.Get("state")); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("缺少 code 应 401: %v", err)
	}
	if token, _ := idp.calls(); token != 0 {
		t.Fatalf("缺少 code 时不应调 token 端点，实际调用 %d 次", token)
	}

	// 正常回调：会话 Cookie + 回跳（安全化后为 "/"）。
	req := httptest.NewRequest(http.MethodGet, "/auth/callback", nil)
	req.AddCookie(tx)
	sess, returnTo, err := a.Complete(context.Background(), req, "code-1", q.Get("state"))
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if returnTo != "/" {
		t.Fatalf("回跳应安全化为 /，得到 %q", returnTo)
	}
	if sess == nil || sess.Value == "" || !sess.HttpOnly {
		t.Fatalf("会话 Cookie 异常: %+v", sess)
	}

	// Cookie → 身份（roleClaim 从原始档案再取一次，覆盖 provider 的默认 groups）。
	meReq := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	meReq.AddCookie(sess)
	id, err := a.FromRequest(meReq)
	if err != nil {
		t.Fatalf("FromRequest: %v", err)
	}
	if id.User != "10086" || id.Email != "zhangsan@example.com" || id.Role != "admin" {
		t.Fatalf("身份异常: %+v", id)
	}
	if len(id.Groups) != 2 || id.Groups[0] != "g1" || id.Groups[1] != "g2" {
		t.Fatalf("角色来源组异常: %v", id.Groups)
	}

	// CSRF 双提交。
	csrf, ok := a.CSRFFor(meReq)
	if !ok || csrf == "" {
		t.Fatal("会话应下发 CSRF token")
	}
	if a.CheckCSRF(meReq, id) {
		t.Fatal("缺少 X-CSRF-Token 的写操作必须被拒")
	}
	meReq.Header.Set("X-CSRF-Token", csrf)
	if !a.CheckCSRF(meReq, id) {
		t.Fatal("正确 X-CSRF-Token 应通过")
	}

	// Bearer 显式拒绝（不得 panic）。
	bearerReq := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	bearerReq.Header.Set("Authorization", "Bearer some-jwt")
	_, err = a.FromRequest(bearerReq)
	if !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("Bearer 应返回未认证: %v", err)
	}
	if !strings.Contains(err.Error(), "oauth2 模式只支持浏览器会话 Cookie") {
		t.Fatalf("Bearer 错误消息不够明确: %v", err)
	}

	// 登录日志：只有身份摘要，不含 token / 档案原文。
	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	for _, want := range []string{"oauth2 登录成功", "subject", "10086", "display", "张三", "groups", "role"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("登录日志缺少 %q: %s", want, joined)
		}
	}
	for _, forbidden := range []string{"at-secret", "zhangsan@example.com", `"employeeNumber"`} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("登录日志不应包含 %q: %s", forbidden, joined)
		}
	}
}

func TestAuthenticatorOAuth2ConfigGuards(t *testing.T) {
	// dev 无登录流程。
	dev, err := New(Config{Mode: "dev"})
	if err != nil {
		t.Fatalf("dev New: %v", err)
	}
	if dev.HasLoginFlow() {
		t.Fatal("dev 不应有登录流程")
	}
	if _, _, err := dev.Begin(context.Background(), "/"); err == nil {
		t.Fatal("dev Begin 应报错")
	}

	// oauth2 缺 OAuth2 配置。
	if _, err := New(Config{Mode: "oauth2", SessionSecret: []byte(strings.Repeat("a", 32))}); err == nil {
		t.Fatal("oauth2 缺 OAuth2Config 应报错")
	}
	// 缺端点。
	if _, err := New(Config{Mode: "oauth2", SessionSecret: []byte(strings.Repeat("a", 32)),
		OAuth2: &OAuth2Config{AuthorizeURL: "https://idp/authorize"}}); err == nil {
		t.Fatal("oauth2 缺端点应报错")
	}
	// 顶层字段补齐。
	a, err := New(Config{
		Mode: "oauth2", ClientID: "cid", RedirectURL: "https://argus/auth/callback",
		Scopes:        []string{"s1", "s2"},
		SessionSecret: []byte(strings.Repeat("a", 32)),
		OAuth2: &OAuth2Config{
			AuthorizeURL: "https://idp/authorize",
			TokenURL:     "https://idp/token",
			UserinfoURL:  "https://idp/userinfo",
		},
	})
	if err != nil {
		t.Fatalf("oauth2 New: %v", err)
	}
	if a.oauth2.cfg.ClientID != "cid" || a.oauth2.cfg.RedirectURL != "https://argus/auth/callback" ||
		len(a.oauth2.cfg.Scopes) != 2 {
		t.Fatalf("顶层字段未补齐: %+v", a.oauth2.cfg)
	}
}
