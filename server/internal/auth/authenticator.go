package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Config 是 Authenticator 的构造参数（由 config.Config 投影而来）。
type Config struct {
	Mode         string // dev | oidc | oauth2
	Issuer       string
	ClientID     string
	ClientSecret string
	ClientAuth   string // basic | post
	RedirectURL  string
	Scopes       []string
	RoleClaim    string
	RoleMap      map[string]string
	// AdminUsers 是用户名白名单（AG_ADMIN_USERS，D-82）：命中则直接 admin。
	// 存在的理由：Genet 的 OIDC Provider 签发的 ID token 不含 groups，
	// 纯 claims 映射会让管理员也落到默认 operator。
	AdminUsers []string

	// OAuth2 非 nil 表示 oauth2 模式（无 discovery、无 id_token 的授权码 IdP）。
	OAuth2 *OAuth2Config

	SessionSecret []byte
	CookieName    string
	TTL           time.Duration
	Secure        bool

	// PATLookup 是 PAT（个人访问令牌，D-83）的查库回调（views/07 §2.5）：
	// 校验 ag_pat_ 明文（不存在 / 已吊销 / 已过期统一返回包装 ErrUnauthenticated 的错误），
	// 成功返回 Identity{User: user_sub, Role: 快照 groups 现算, Via: "pat"}。
	// auth 包不做 SQL —— 回调由 api 层注入（依赖倒置）；nil 时 PAT 通道按 401 拒绝。
	PATLookup func(ctx context.Context, token string) (*Identity, error)

	HTTP *http.Client
	Now  func() time.Time
	// Logf 是可选的日志回调（nil 表示不记）；只记身份摘要，不记 token/档案原文。
	Logf func(msg string, args ...any)
}

// Authenticator 把 OIDC / OAuth2 provider 与签名 Cookie 组合成 API 层要的两个能力：
// 浏览器会话（含 CSRF）与 Bearer PAT/JWT。dev 模式下退化为"Bearer <subject> 即身份、角色 admin"。
// oauth2 模式没有本地 JWKS，不接受非 PAT 的 Bearer JWT；ag_pat_… 仍查库鉴权。
type Authenticator struct {
	cfg      Config
	provider *Provider
	oauth2   *OAuth2Provider
	codec    SessionCodec
	roles    RoleMapper
	// adminUsers 是 AG_ADMIN_USERS 的规范化集合（小写、去空白），D-82。
	adminUsers map[string]bool

	CookieName string
	Secure     bool
	TTL        time.Duration
}

// New 构造 Authenticator。oidc 模式缺关键配置返回错误（配置层应已挡住）。
func New(cfg Config) (*Authenticator, error) {
	if cfg.Mode == "" {
		cfg.Mode = "dev"
	}
	if cfg.CookieName == "" {
		cfg.CookieName = "ag_session"
	}
	if cfg.TTL <= 0 {
		cfg.TTL = 8 * time.Hour
	}
	if cfg.RoleClaim == "" {
		cfg.RoleClaim = "groups"
	}
	a := &Authenticator{
		cfg:        cfg,
		codec:      SessionCodec{Secret: cfg.SessionSecret, Now: cfg.Now},
		roles:      RoleMapper{Claim: cfg.RoleClaim, Map: cfg.RoleMap},
		adminUsers: normalizeUsers(cfg.AdminUsers),
		CookieName: cfg.CookieName,
		Secure:     cfg.Secure,
		TTL:        cfg.TTL,
	}
	if cfg.Mode == "oidc" {
		if cfg.Issuer == "" || cfg.ClientID == "" || cfg.RedirectURL == "" || len(cfg.SessionSecret) < 32 {
			return nil, errors.New("auth: oidc 模式缺少 issuer/client_id/redirect_url/session_secret(≥32B)")
		}
		a.provider = &Provider{
			Issuer: cfg.Issuer, ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret,
			ClientAuth: cfg.ClientAuth, RedirectURL: cfg.RedirectURL, Scopes: cfg.Scopes,
			HTTP: cfg.HTTP, Now: cfg.Now,
		}
	}
	if cfg.Mode == "oauth2" {
		if cfg.OAuth2 == nil {
			return nil, errors.New("auth: oauth2 模式缺少端点配置")
		}
		oc := *cfg.OAuth2 // 拷贝：外部改 values 不影响运行中的 provider
		if oc.AuthorizeURL == "" || oc.TokenURL == "" || oc.UserinfoURL == "" {
			return nil, errors.New("auth: oauth2 模式缺少 authorize_url/token_url/userinfo_url")
		}
		if oc.ClientID == "" {
			oc.ClientID = cfg.ClientID
		}
		if oc.RedirectURL == "" {
			oc.RedirectURL = cfg.RedirectURL
		}
		if len(oc.Scopes) == 0 {
			oc.Scopes = cfg.Scopes
		}
		a.oauth2 = NewOAuth2Provider(oc, cfg.HTTP)
	}
	return a, nil
}

// Mode 返回鉴权模式。
func (a *Authenticator) Mode() string { return a.cfg.Mode }

// HasLoginFlow 报告当前模式是否提供浏览器登录流程（oidc / oauth2）。
// 调用方一律用它判断，不要自行比较模式字符串。
func (a *Authenticator) HasLoginFlow() bool { return a.provider != nil || a.oauth2 != nil }

// Begin 生成一次授权跳转：返回 IdP 地址与需要设置的中间态 Cookie。
func (a *Authenticator) Begin(ctx context.Context, returnTo string) (redirect string, cookie *http.Cookie, err error) {
	if a.provider == nil && a.oauth2 == nil {
		return "", nil, errors.New("auth: 当前模式不支持登录")
	}
	state, err := randomToken()
	if err != nil {
		return "", nil, err
	}
	if a.oauth2 != nil {
		// 无 nonce / PKCE：目标 IdP 不支持。中间态只保留 state 与回跳路径。
		tx := TxState{
			State: state, ReturnTo: safeReturn(returnTo),
			Exp: a.now().Add(txTTL).Unix(),
		}
		sealed, err := a.codec.Seal(tx)
		if err != nil {
			return "", nil, err
		}
		redirect, err = a.oauth2.LoginURL(state)
		if err != nil {
			return "", nil, err
		}
		return redirect, a.txCookie(sealed, int(txTTL.Seconds())), nil
	}

	nonce, err := randomToken()
	if err != nil {
		return "", nil, err
	}
	verifier, err := randomToken()
	if err != nil {
		return "", nil, err
	}
	tx := TxState{
		State: state, Nonce: nonce, Verifier: verifier,
		ReturnTo: safeReturn(returnTo), Exp: a.now().Add(txTTL).Unix(),
	}
	sealed, err := a.codec.Seal(tx)
	if err != nil {
		return "", nil, err
	}
	redirect, err = a.provider.LoginURL(ctx, state, nonce, PKCEChallenge(verifier))
	if err != nil {
		return "", nil, err
	}
	return redirect, a.txCookie(sealed, int(txTTL.Seconds())), nil
}

// Complete 处理回调：校验 state → 换 token（OIDC 还校验 nonce）→ 生成会话 Cookie。
func (a *Authenticator) Complete(ctx context.Context, r *http.Request, code, state string) (*http.Cookie, string, error) {
	if a.provider == nil && a.oauth2 == nil {
		return nil, "/", errors.New("auth: 当前模式不支持回调")
	}
	c, err := r.Cookie(txCookieName)
	if err != nil {
		return nil, "/", fmt.Errorf("%w: 缺少登录中间态 Cookie", ErrUnauthenticated)
	}
	var tx TxState
	if err := a.codec.Open(c.Value, &tx); err != nil {
		return nil, "/", fmt.Errorf("%w: %v", ErrUnauthenticated, err)
	}
	if a.now().Unix() > tx.Exp {
		return nil, "/", fmt.Errorf("%w: 登录中间态已过期", ErrUnauthenticated)
	}
	if state == "" || state != tx.State {
		return nil, "/", fmt.Errorf("%w: state 不匹配", ErrUnauthenticated)
	}
	if strings.TrimSpace(code) == "" {
		return nil, "/", fmt.Errorf("%w: 缺少授权码 code", ErrUnauthenticated)
	}

	if a.oauth2 != nil {
		identity, err := a.oauth2.Exchange(ctx, code)
		if err != nil {
			return nil, "/", err
		}
		// 角色来源组：默认用 provider 归一化的组；若 AG_OIDC_ROLE_CLAIM 在原始档案里
		// 能取到非空数组，则覆盖（保留"按 claim 取组"的既有能力）。
		groups := identity.Groups
		if g := groupsFrom(rawClaims(identity.Raw), a.roles.Claim); len(g) > 0 {
			groups = g
		}
		subject := NormalizeSubject(identity.Subject)
		sess := Session{
			Sub: subject, Email: identity.Email,
			Role: a.roles.RoleForSubject(subject, groups, a.adminUsers), Groups: groups,
			Exp: a.now().Add(a.TTL).Unix(),
		}
		sess.CSRF = a.codec.CSRFToken(sess)
		sealed, err := a.codec.Seal(sess)
		if err != nil {
			return nil, "/", err
		}
		if a.cfg.Logf != nil {
			// 只记身份摘要：不记 token、不记档案原文（PII/凭据）。
			a.cfg.Logf("oauth2 登录成功",
				"subject", identity.Subject,
				"display", identity.Display,
				"groups", groups,
				"role", sess.Role,
			)
		}
		return a.sessionCookie(sealed, int(a.TTL.Seconds())), tx.ReturnTo, nil
	}

	claims, raw, err := a.provider.Exchange(ctx, code, tx.Verifier, tx.Nonce)
	if err != nil {
		return nil, "/", err
	}
	groups := groupsFrom(raw, a.roles.Claim)
	if len(groups) == 0 {
		groups = claims.Groups
	}
	subject := NormalizeSubject(claims.Subject)
	sess := Session{
		Sub: subject, Email: claims.Email,
		Role: a.roles.RoleForSubject(subject, groups, a.adminUsers), Groups: groups,
		Exp: a.now().Add(a.TTL).Unix(),
	}
	sess.CSRF = a.codec.CSRFToken(sess)
	sealed, err := a.codec.Seal(sess)
	if err != nil {
		return nil, "/", err
	}
	return a.sessionCookie(sealed, int(a.TTL.Seconds())), tx.ReturnTo, nil
}

// LogoutCookie 返回清除会话的 Cookie。
func (a *Authenticator) LogoutCookie() *http.Cookie {
	return a.sessionCookie("", -1)
}

// TxClearCookie 返回清除登录中间态的 Cookie。
func (a *Authenticator) TxClearCookie() *http.Cookie {
	return a.txCookie("", -1)
}

// FromRequest 解析请求身份：优先会话 Cookie（浏览器），Bearer 中先分流 PAT，再校验非 PAT JWT（服务间）。
// 各通道都失败 → ErrUnauthenticated。dev 模式下退化为 `Bearer <subject>` 即 admin。
func (a *Authenticator) FromRequest(r *http.Request) (*Identity, error) {
	now := a.now()
	if a.cfg.Mode == "dev" {
		user := "dev"
		if h := r.Header.Get("Authorization"); h != "" {
			parts := strings.SplitN(h, " ", 2)
			if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
				return nil, fmt.Errorf("%w: Authorization 头格式非法", ErrUnauthenticated)
			}
			if sub := strings.TrimSpace(parts[1]); sub != "" {
				user = sub
			}
		}
		// dev 模式的 Bearer 值就是 subject；历史调用方可能传 `user:<sub>`。
		return &Identity{User: NormalizeSubject(user), Role: RoleAdmin, Via: "dev"}, nil
	}

	// 1) 会话 Cookie
	if c, err := r.Cookie(a.CookieName); err == nil && c.Value != "" {
		var s Session
		if err := a.codec.Open(c.Value, &s); err == nil && s.Valid(now) && s.Sub != "" {
			return &Identity{
				User: NormalizeSubject(s.Sub), Email: s.Email, Role: s.Role,
				Groups: s.Groups, Via: "cookie",
			}, nil
		}
	}
	// 2) Bearer：PAT（ag_pat_ 前缀，D-83）优先分流，其余按 IdP JWT（服务间）走 JWKS。
	if h := r.Header.Get("Authorization"); h != "" {
		parts := strings.SplitN(h, " ", 2)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			return nil, fmt.Errorf("%w: Authorization 头格式非法", ErrUnauthenticated)
		}
		token := strings.TrimSpace(parts[1])
		if strings.HasPrefix(token, PATPrefix) {
			return a.identityFromPAT(r.Context(), token)
		}
		if a.provider == nil {
			// oauth2 模式没有 JWKS，无法验签；显式拒绝，不静默降级。
			return nil, fmt.Errorf("%w: oauth2 模式只支持浏览器会话 Cookie，不接受 Bearer 令牌", ErrUnauthenticated)
		}
		claims, raw, err := a.provider.VerifyJWT(r.Context(), token)
		if err != nil {
			return nil, err
		}
		groups := groupsFrom(raw, a.roles.Claim)
		if len(groups) == 0 {
			groups = claims.Groups
		}
		subject := NormalizeSubject(claims.Subject)
		return &Identity{
			User: subject, Email: claims.Email,
			Role: a.roles.RoleForSubject(subject, groups, a.adminUsers), Groups: groups, Via: "bearer",
		}, nil
	}
	return nil, fmt.Errorf("%w: 缺少会话或承载令牌", ErrUnauthenticated)
}

// identityFromPAT 走查库校验（D-83）：Lookup 由 api 层注入（本包不做 SQL）。
// Via = "pat"：Bearer 通道天然免疫 CSRF，CheckCSRF 直接放行。
func (a *Authenticator) identityFromPAT(ctx context.Context, token string) (*Identity, error) {
	if a.cfg.PATLookup == nil {
		return nil, fmt.Errorf("%w: PAT 鉴权未启用（未配置令牌存储）", ErrUnauthenticated)
	}
	return a.cfg.PATLookup(ctx, token)
}

// CSRFFor 返回该请求会话对应的 CSRF token（供 GET /me 下发）。
func (a *Authenticator) CSRFFor(r *http.Request) (string, bool) {
	if a.cfg.Mode == "dev" {
		return "", false
	}
	c, err := r.Cookie(a.CookieName)
	if err != nil || c.Value == "" {
		return "", false
	}
	var s Session
	if err := a.codec.Open(c.Value, &s); err != nil || !s.Valid(a.now()) {
		return "", false
	}
	return a.codec.CSRFToken(s), true
}

// CheckCSRF 校验写操作的 `X-CSRF-Token`（双提交）。Bearer 调用天然免疫 CSRF，跳过。
func (a *Authenticator) CheckCSRF(r *http.Request, id *Identity) bool {
	if id == nil || id.Via != "cookie" {
		return true
	}
	want, ok := a.CSRFFor(r)
	if !ok || want == "" {
		return false
	}
	got := r.Header.Get("X-CSRF-Token")
	if got == "" {
		got = r.Header.Get("X-Csrf-Token")
	}
	return subtleEqual(got, want)
}

func (a *Authenticator) now() time.Time {
	if a.cfg.Now != nil {
		return a.cfg.Now()
	}
	return time.Now()
}

// NewStateToken 生成随机串（供需要 state 的调用方复用，比如测试）。
func NewStateToken() (string, error) { return randomToken() }

// randomHex 是 16 字节十六进制随机串（内部工具）。
func randomHex() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "0"
	}
	return hex.EncodeToString(buf)
}
