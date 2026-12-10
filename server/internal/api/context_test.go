package api

import (
	"context"
	"testing"
)

// TestActorForNormalizesPrefix 是 #297 的回归：actor 只允许一个 user: 前缀，
// 身份 subject 里残留的前缀（历史 PAT user_sub / 会话 cookie）必须被剥掉。
func TestActorForNormalizesPrefix(t *testing.T) {
	cases := []struct{ in, want string }{
		{"alice", "user:alice"},
		{" user:00943866 ", "user:00943866"},
		{"user:user:00943866", "user:00943866"},
		{"user:user:user:00943866", "user:00943866"},
		{"", "user:dev"},
	}
	for _, tc := range cases {
		if got := ActorFor(tc.in); got != tc.want {
			t.Fatalf("ActorFor(%q) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}

// TestActorFromContextSinglePrefix 验证身份注入 ctx 后 Actor(ctx) 不会二次加前缀。
func TestActorFromContextSinglePrefix(t *testing.T) {
	ctx := WithIdentity(context.Background(), "user:user:00943866", "operator")
	if got := User(ctx); got != "00943866" {
		t.Fatalf("User(ctx) = %q，期望裸 subject 00943866", got)
	}
	if got := Actor(ctx); got != "user:00943866" {
		t.Fatalf("Actor(ctx) = %q，期望 user:00943866（只有一个前缀）", got)
	}
}
