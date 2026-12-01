package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// OAuth2Config 是"有授权码端点、但没有 OIDC discovery / id_token"的 IdP 的接入参数
// （华为 UniPortal 一类；与 Genet 的 oauth 模式同源，D-51 仍要求 Argus 自己是独立 client）。
//
// 身份字段全部可配：为空时代码按常见字段名自动挑选，适配不同 IdP 的 userinfo 形状。
type OAuth2Config struct {
	AuthorizeURL string
	TokenURL     string
	UserinfoURL  string
	// LogoutURL 预留给后续登出跳转（本期不参与流程）。
	LogoutURL    string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	Scopes       []string
	SubjectField string
	DisplayField string
	GroupsField  string
}

// OAuth2Identity 是归一化后的登录结果。
// Raw 保留剥壳后的原始档案，外层可再按 AG_OIDC_ROLE_CLAIM 取一次角色来源。
type OAuth2Identity struct {
	Subject string
	Display string
	Email   string
	Groups  []string
	Raw     map[string]any
}

// OAuth2Provider 是 OAuth2 授权码流程的最小客户端（只用标准库）。
type OAuth2Provider struct {
	cfg  OAuth2Config
	HTTP *http.Client
}

const (
	// oauth2DefaultScope 是 scopes 为空时的默认值（UniPortal 的 base.profile）。
	oauth2DefaultScope = "base.profile"
	// oauth2BodyLimit 是 token / userinfo 响应体的读取上限。
	oauth2BodyLimit = 1 << 20
	// oauth2DefaultTimeout 是未注入 HTTP client 时的超时。
	oauth2DefaultTimeout = 15 * time.Second
)

// NewOAuth2Provider 构造 provider。scopes 为空时归一为单值 base.profile。
func NewOAuth2Provider(cfg OAuth2Config, hc *http.Client) *OAuth2Provider {
	cfg.Scopes = normalizeScopes(cfg.Scopes)
	return &OAuth2Provider{cfg: cfg, HTTP: hc}
}

func normalizeScopes(scopes []string) []string {
	out := make([]string, 0, len(scopes))
	seen := map[string]bool{}
	for _, s := range scopes {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	if len(out) == 0 {
		return []string{oauth2DefaultScope}
	}
	return out
}

func (p *OAuth2Provider) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return &http.Client{Timeout: oauth2DefaultTimeout}
}

// LoginURL 生成授权码跳转地址。**不附加 nonce / PKCE**：目标 IdP 不支持。
func (p *OAuth2Provider) LoginURL(state string) (string, error) {
	if p == nil {
		return "", errors.New("auth: oauth2 provider 未初始化")
	}
	raw := strings.TrimSpace(p.cfg.AuthorizeURL)
	if raw == "" {
		return "", errors.New("auth: oauth2 authorize_url 未配置")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("auth: oauth2 authorize_url 非法: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("auth: oauth2 authorize_url 非法（缺少 scheme/host）: %q", raw)
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", p.cfg.ClientID)
	q.Set("redirect_uri", p.cfg.RedirectURL)
	q.Set("scope", strings.Join(p.cfg.Scopes, " "))
	q.Set("state", state)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// oauth2TokenRequest 是换 token 的请求体（JSON，UniPortal 口径）。
type oauth2TokenRequest struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RedirectURL  string `json:"redirect_uri"`
	GrantType    string `json:"grant_type"`
	Code         string `json:"code"`
}

// oauth2UserinfoRequest 是取档案的请求体（JSON）。
type oauth2UserinfoRequest struct {
	ClientID    string `json:"client_id"`
	AccessToken string `json:"access_token"`
	Scope       string `json:"scope"`
}

// Exchange 执行"换 token → 取档案"两步，失败即返回。
func (p *OAuth2Provider) Exchange(ctx context.Context, code string) (*OAuth2Identity, error) {
	if p == nil {
		return nil, errors.New("auth: oauth2 provider 未初始化")
	}
	if strings.TrimSpace(code) == "" {
		return nil, fmt.Errorf("%w: 缺少授权码", ErrUnauthenticated)
	}

	// ---- 第一步：换 token（HTTP ≥500 才算传输层失败；200 也可能带业务错误）----
	body, status, err := p.postJSON(ctx, p.cfg.TokenURL, "token", oauth2TokenRequest{
		ClientID:     p.cfg.ClientID,
		ClientSecret: p.cfg.ClientSecret,
		RedirectURL:  p.cfg.RedirectURL,
		GrantType:    "authorization_code",
		Code:         code,
	})
	if err != nil {
		return nil, err
	}
	tok := map[string]any{}
	if err := json.Unmarshal(body, &tok); err != nil {
		return nil, fmt.Errorf("%w: token 响应不是 JSON 对象（HTTP %d）: %s",
			ErrUnauthenticated, status, truncate(string(body), 300))
	}
	errCode := fieldString(tok, "errorCode")
	if errCode == "" {
		errCode = fieldString(tok, "error")
	}
	if errCode != "" {
		desc := fieldString(tok, "errorDesc")
		if desc == "" {
			desc = fieldString(tok, "error_description")
		}
		return nil, fmt.Errorf("%w: token 端点返回错误 %s %s", ErrUnauthenticated, errCode, desc)
	}
	accessToken := fieldString(tok, "access_token")
	if accessToken == "" {
		return nil, fmt.Errorf("%w: token 响应缺少 access_token: %s",
			ErrUnauthenticated, truncate(string(body), 300))
	}

	// ---- 第二步：取档案 ----
	body, status, err = p.postJSON(ctx, p.cfg.UserinfoURL, "userinfo", oauth2UserinfoRequest{
		ClientID:    p.cfg.ClientID,
		AccessToken: accessToken,
		Scope:       strings.Join(p.cfg.Scopes, " "),
	})
	if err != nil {
		return nil, err
	}
	top := map[string]any{}
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, fmt.Errorf("%w: userinfo 响应不是 JSON 对象（HTTP %d）: %s",
			ErrUnauthenticated, status, truncate(string(body), 300))
	}
	if ec := fieldString(top, "errorCode"); ec != "" {
		desc := fieldString(top, "errorDesc")
		if desc == "" {
			desc = fieldString(top, "error")
		}
		return nil, fmt.Errorf("%w: userinfo 端点返回错误 %s %s", ErrUnauthenticated, ec, desc)
	}
	profile := unwrapProfile(top)

	subject := p.subjectOf(profile)
	if subject == "" {
		return nil, fmt.Errorf("%w: userinfo 档案缺少用户标识（尝试字段: %s；档案实际字段: %s）",
			ErrUnauthenticated,
			strings.Join(p.subjectCandidates(), ", "),
			strings.Join(sortedKeys(profile), ", "))
	}
	display := p.displayOf(profile)
	if display == "" {
		display = subject
	}
	email := fieldString(profile, "email")
	if email == "" {
		email = fieldString(profile, "mail")
	}
	groups := p.groupsOf(profile, subject)

	return &OAuth2Identity{
		Subject: subject, Display: display, Email: email,
		Groups: groups, Raw: profile,
	}, nil
}

// postJSON 发一次 JSON POST，返回响应体与状态码。
// 只有 HTTP ≥500 视为传输层失败（带状态码与截断响应体）；其余交给调用方解析业务错误。
func (p *OAuth2Provider) postJSON(ctx context.Context, endpoint, what string, payload any) ([]byte, int, error) {
	raw := strings.TrimSpace(endpoint)
	if raw == "" {
		return nil, 0, fmt.Errorf("auth: oauth2 %s_url 未配置", what)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, fmt.Errorf("auth: %s 请求序列化失败: %w", what, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, raw, bytes.NewReader(body))
	if err != nil {
		return nil, 0, fmt.Errorf("auth: %s 请求构造失败: %w", what, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := p.client().Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("auth: %s 请求失败: %w", what, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, oauth2BodyLimit))
	if resp.StatusCode >= http.StatusInternalServerError {
		return nil, resp.StatusCode, fmt.Errorf("auth: %s 端点返回 %d: %s",
			what, resp.StatusCode, truncate(string(out), 300))
	}
	return out, resp.StatusCode, nil
}

// unwrapProfile 剥掉常见的外层信封：data / user / profile / userInfo 里第一个对象。
func unwrapProfile(top map[string]any) map[string]any {
	for _, key := range []string{"data", "user", "profile", "userInfo"} {
		if v, ok := top[key].(map[string]any); ok {
			return v
		}
	}
	return top
}

// oauth2SubjectFallbacks 是自动识别用户标识的字段顺序。
var oauth2SubjectFallbacks = []string{
	"employeeNumber", "uid", "userId", "userName", "loginName",
	"account", "email", "sub", "name",
}

// oauth2DisplayFallbacks 是自动识别展示名的字段顺序。
var oauth2DisplayFallbacks = []string{
	"displayName", "userName", "name", "nickName", "email", "uid", "employeeNumber",
}

func (p *OAuth2Provider) subjectCandidates() []string {
	if p.cfg.SubjectField != "" {
		return []string{p.cfg.SubjectField}
	}
	return oauth2SubjectFallbacks
}

func (p *OAuth2Provider) subjectOf(profile map[string]any) string {
	if p.cfg.SubjectField != "" {
		return fieldString(profile, p.cfg.SubjectField)
	}
	for _, key := range oauth2SubjectFallbacks {
		if v := fieldString(profile, key); v != "" {
			return v
		}
	}
	return ""
}

func (p *OAuth2Provider) displayOf(profile map[string]any) string {
	if p.cfg.DisplayField != "" {
		return fieldString(profile, p.cfg.DisplayField)
	}
	for _, key := range oauth2DisplayFallbacks {
		if v := fieldString(profile, key); v != "" {
			return v
		}
	}
	return ""
}

// groupsOf 取角色来源组；字段未配置或取不到时退化为"用户标识即唯一组"。
func (p *OAuth2Provider) groupsOf(profile map[string]any, subject string) []string {
	if p.cfg.GroupsField != "" {
		if groups := fieldList(profile, p.cfg.GroupsField); len(groups) > 0 {
			return groups
		}
	}
	return []string{subject}
}

// fieldString 把字段值归一成字符串：string / 数字（去掉无意义尾零）/ 布尔。
func fieldString(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case bool:
		if t {
			return "true"
		}
		return "false"
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(t), 'f', -1, 32)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case int32:
		return strconv.FormatInt(int64(t), 10)
	case uint64:
		return strconv.FormatUint(t, 10)
	case json.Number:
		return strings.TrimSpace(t.String())
	default:
		return ""
	}
}

// fieldList 把字段值归一成字符串数组：
// []any（只取字符串元素）/ []string / 逗号、分号、空白分隔的单个字符串。
func fieldList(m map[string]any, key string) []string {
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	switch t := v.(type) {
	case []any:
		out := make([]string, 0, len(t))
		for _, it := range t {
			if s, ok := it.(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
			}
		}
		return out
	case []string:
		out := make([]string, 0, len(t))
		for _, s := range t {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		fields := strings.FieldsFunc(t, func(r rune) bool {
			switch r {
			case ',', ';', '，', '；', ' ', '\t', '\n', '\r':
				return true
			}
			return false
		})
		out := make([]string, 0, len(fields))
		for _, f := range fields {
			if f = strings.TrimSpace(f); f != "" {
				out = append(out, f)
			}
		}
		return out
	default:
		return nil
	}
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
