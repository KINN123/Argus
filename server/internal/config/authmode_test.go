package config

import (
	"strings"
	"testing"
)

// TestLoad_DevAuthRejectedOutsideDev：dev 鉴权 + staging/prod/production 必须**启动即失败**
// （06 §6.1）；缺省/dev 仍可加载。
func TestLoad_DevAuthRejectedOutsideDev(t *testing.T) {
	for _, envName := range []string{"staging", "prod", "production"} {
		t.Run("reject_"+envName, func(t *testing.T) {
			clearArgusEnv(t)
			t.Setenv("AG_DB_DSN", "postgres://u:p@localhost:5432/argus")
			t.Setenv("AG_AUTH_MODE", "dev")
			t.Setenv("AG_ENV", envName)
			_, err := Load()
			if err == nil {
				t.Fatalf("AG_ENV=%s + AUTH_MODE=dev 必须报错（不能只 WARN 继续跑）", envName)
			}
			if !strings.Contains(err.Error(), "AG_AUTH_MODE=dev") {
				t.Fatalf("错误信息应指明 dev 模式不可用: %v", err)
			}
		})
	}

	// dev/local 仍可加载（保持现状）。
	for _, envName := range []string{"", "dev", "local"} {
		t.Run("allow_"+orDefault(envName, "empty"), func(t *testing.T) {
			clearArgusEnv(t)
			t.Setenv("AG_DB_DSN", "postgres://u:p@localhost:5432/argus")
			t.Setenv("AG_AUTH_MODE", "dev")
			t.Setenv("AG_ENV", envName)
			if _, err := Load(); err != nil {
				t.Fatalf("AG_ENV=%q 下 dev 鉴权应允许: %v", envName, err)
			}
		})
	}
}

// TestLoad_OIDCInProdIsAllowed oidc 在 prod 允许（只要有必需配置）。
func TestLoad_OIDCInProdIsAllowed(t *testing.T) {
	clearArgusEnv(t)
	t.Setenv("AG_DB_DSN", "postgres://u:p@localhost:5432/argus")
	t.Setenv("AG_AUTH_MODE", "oidc")
	t.Setenv("AG_ENV", "prod")
	t.Setenv("AG_OIDC_ISSUER", "https://idp.example.com")
	t.Setenv("AG_OIDC_CLIENT_ID", "argus")
	t.Setenv("AG_OIDC_REDIRECT_URL", "https://argus.example.com/auth/callback")
	t.Setenv("AG_SESSION_KEY", strings.Repeat("a", 32))
	c, err := Load()
	if err != nil {
		t.Fatalf("oidc + prod 应可加载: %v", err)
	}
	if c.AuthMode != "oidc" {
		t.Fatalf("AuthMode = %q", c.AuthMode)
	}
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// TestLoad_OAuth2MissingConfigAggregates：oauth2 模式缺必填项时启动即失败，
// 且一次列出全部缺失项（fail fast，不允许运行期 500）。
func TestLoad_OAuth2MissingConfigAggregates(t *testing.T) {
	clearArgusEnv(t)
	t.Setenv("AG_DB_DSN", "postgres://u:p@localhost:5432/argus")
	t.Setenv("AG_AUTH_MODE", "oauth2")
	t.Setenv("AG_ENV", "prod")
	_, err := Load()
	if err == nil {
		t.Fatal("oauth2 缺配置必须启动失败")
	}
	msg := err.Error()
	if !strings.Contains(msg, "缺少必需配置") {
		t.Fatalf("错误消息应写明缺少必需配置: %v", err)
	}
	for _, want := range []string{
		"AG_OAUTH2_AUTHORIZE_URL", "AG_OAUTH2_TOKEN_URL", "AG_OAUTH2_USERINFO_URL",
		"AG_OIDC_CLIENT_ID", "AG_OIDC_REDIRECT_URL", "AG_OIDC_CLIENT_SECRET", "AG_SESSION_KEY",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("错误消息缺少 %s: %v", want, err)
		}
	}
}

// TestLoad_OAuth2Valid：oauth2 在 prod 允许，端点/字段映射正确落到配置。
func TestLoad_OAuth2Valid(t *testing.T) {
	clearArgusEnv(t)
	t.Setenv("AG_DB_DSN", "postgres://u:p@localhost:5432/argus")
	t.Setenv("AG_AUTH_MODE", "oauth2")
	t.Setenv("AG_ENV", "prod")
	t.Setenv("AG_OIDC_CLIENT_ID", "argus")
	t.Setenv("AG_OIDC_CLIENT_SECRET", "s3cret")
	t.Setenv("AG_OIDC_REDIRECT_URL", "https://argus.example.com/auth/callback")
	t.Setenv("AG_SESSION_KEY", strings.Repeat("a", 32))
	t.Setenv("AG_OAUTH2_AUTHORIZE_URL", "https://uniportal.example.com/oauth2/authorize")
	t.Setenv("AG_OAUTH2_TOKEN_URL", "https://uniportal.example.com/oauth2/accesstoken")
	t.Setenv("AG_OAUTH2_USERINFO_URL", "https://uniportal.example.com/oauth2/userinfo")
	t.Setenv("AG_OAUTH2_SUBJECT_FIELD", "employeeNumber")
	t.Setenv("AG_OAUTH2_GROUPS_FIELD", "groups")

	c, err := Load()
	if err != nil {
		t.Fatalf("oauth2 + prod 应可加载: %v", err)
	}
	if c.AuthMode != "oauth2" {
		t.Fatalf("AuthMode = %q", c.AuthMode)
	}
	if c.OAuth2AuthorizeURL != "https://uniportal.example.com/oauth2/authorize" ||
		c.OAuth2TokenURL != "https://uniportal.example.com/oauth2/accesstoken" ||
		c.OAuth2UserinfoURL != "https://uniportal.example.com/oauth2/userinfo" {
		t.Fatalf("oauth2 端点异常: %+v", c)
	}
	if c.OAuth2SubjectField != "employeeNumber" || c.OAuth2GroupsField != "groups" {
		t.Fatalf("oauth2 字段映射异常: %+v", c)
	}
}

// TestLoad_AuthModeWhitelist：非法模式提示必须包含 oauth2（避免运维按旧文案排查）。
func TestLoad_AuthModeWhitelist(t *testing.T) {
	clearArgusEnv(t)
	t.Setenv("AG_DB_DSN", "postgres://u:p@localhost:5432/argus")
	t.Setenv("AG_AUTH_MODE", "jwt")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "dev|oidc|oauth2") {
		t.Fatalf("非法模式提示异常: %v", err)
	}
}
