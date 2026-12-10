// Package auth 实现 07 §2 的鉴权：OIDC authorization code + PKCE / OAuth2 授权码（浏览器）、
// JWKS 校验的 Bearer JWT（服务间）、签名会话 Cookie 与 CSRF 双提交、以及 RBAC 角色映射。
//
// 约束（D-51，D-82 修订）：
//   - `oidc`：`AG_OIDC_ISSUER` 指向 Genet 的 OIDC Provider（共用账户体系），但不共享会话；
//   - `oauth2`：直接对接企业 IdP（华为 UniPortal），不经过 Genet、不共享其会话；
//   - Genet 的 ID token 不含 `groups` → 角色映射另加 `AG_ADMIN_USERS` 白名单兜底（D-82）；
//   - 浏览器与机器调用最终落到**同一套 claims → 同一套 RBAC**，不设后门；
//   - 不引第三方库：JWT 验签用 crypto/rsa + encoding/base64，JWKS 用 encoding/json + big.Int。
package auth

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// 角色（07 §2.2）。数字用于"至少需要"比较。
const (
	RoleViewer   = "viewer"
	RoleOperator = "operator"
	RoleAdmin    = "admin"
)

func roleRank(role string) int {
	switch role {
	case RoleAdmin:
		return 3
	case RoleOperator:
		return 2
	case RoleViewer:
		return 1
	default:
		return 0
	}
}

// AtLeast 报告 role 是否达到 want。
func AtLeast(role, want string) bool { return roleRank(role) >= roleRank(want) }

// RoleMapper 把 claims 里的 groups 映射成角色（AG_OIDC_ROLE_CLAIM / AG_ROLE_MAP）。
type RoleMapper struct {
	Claim string
	Map   map[string]string
}

// RoleFor 选角色：按 groups 里**最高**的那个映射；
// 都没命中时若有 `*` 通配则用它，否则默认 operator。
func (m RoleMapper) RoleFor(groups []string) string {
	best := ""
	for _, g := range groups {
		r, ok := m.Map[strings.TrimSpace(g)]
		if !ok {
			continue
		}
		if best == "" || roleRank(r) > roleRank(best) {
			best = r
		}
	}
	if best == "" {
		if r, ok := m.Map["*"]; ok && r != "" {
			return r
		}
		return RoleOperator
	}
	return best
}

// RoleForSubject 在 claims 映射之上叠加**用户名白名单**（AG_ADMIN_USERS，D-82）：
// 命中即 admin，否则回落到 claims 映射。存在的理由：Genet 的 OIDC Provider 签发的
// ID token 不含 groups（见 D-82）；没有白名单时所有人都只能落到默认 operator。
func (m RoleMapper) RoleForSubject(sub string, groups []string, adminUsers map[string]bool) string {
	role := m.RoleFor(groups)
	if roleRank(role) < roleRank(RoleAdmin) && adminUsers[strings.ToLower(strings.TrimSpace(sub))] {
		return RoleAdmin
	}
	return role
}

// normalizeUsers 把 AG_ADMIN_USERS 规范成集合（小写 + 去空白 + 丢空项）。
func normalizeUsers(users []string) map[string]bool {
	out := make(map[string]bool, len(users))
	for _, u := range users {
		if u = strings.ToLower(strings.TrimSpace(u)); u != "" {
			out[u] = true
		}
	}
	return out
}

// ErrUnauthenticated 表示凭据缺失/无效/过期（映射 401 UNAUTHENTICATED）。
var ErrUnauthenticated = errors.New("auth: unauthenticated")

// PATPrefix 是个人访问令牌的固定前缀（D-83 / views/07 §2.5）：
// FromRequest 用它不查库即可分流（ag_pat_… → PAT 查库，其余 → IdP JWT）。
const PATPrefix = "ag_pat_"

// NormalizeSubject 把身份 subject 归一为**裸 subject**（不带平台 actor 前缀）。
//
// 平台的 actor 字符串是 `user:<sub>`（api.Actor 唯一加前缀的地方）。历史上
// api_tokens.user_sub / 会话 cookie 里可能混入了 `user:` 前缀，导致 Actor() 再拼
// 一次变成 `user:user:<sub>`（#297）。身份在进入 ctx 之前统一剥掉全部重复的
// `user:`；正常 subject（如 `00943866`）原样返回。
func NormalizeSubject(sub string) string {
	sub = strings.TrimSpace(sub)
	for strings.HasPrefix(sub, "user:") {
		sub = strings.TrimPrefix(sub, "user:")
	}
	return sub
}

// Claims 是平台真正关心的 OIDC claims（ID token 与 Bearer JWT 共用）。
type Claims struct {
	Subject   string   `json:"sub"`
	Email     string   `json:"email"`
	Groups    []string `json:"groups"`
	Issuer    string   `json:"iss"`
	Audience  []string `json:"-"`
	ExpiresAt time.Time
	NotBefore time.Time
	IssuedAt  time.Time
}

// Identity 是校验通过后的请求身份（middleware 注入 ctx 用）。
type Identity struct {
	User   string
	Email  string
	Role   string
	Groups []string
	// Via 是凭据来源：cookie（浏览器）或 bearer（服务间）。CSRF 只对 cookie 生效。
	Via string
}

// Session 是 `ag_session` Cookie 的载荷（签名后 base64url）。
type Session struct {
	Sub    string   `json:"sub"`
	Email  string   `json:"email"`
	Role   string   `json:"role"`
	Groups []string `json:"groups,omitempty"`
	CSRF   string   `json:"csrf"`
	Exp    int64    `json:"exp"`
}

// Valid 报告会话是否未过期。
func (s Session) Valid(now time.Time) bool { return s.Exp > now.Unix() }

func uniqAudience(aud []string) []string {
	out := make([]string, 0, len(aud))
	seen := map[string]bool{}
	for _, a := range aud {
		if a == "" || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	return out
}

func joinNonEmpty(sep string, parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, sep)
}

var _ = fmt.Sprintf
