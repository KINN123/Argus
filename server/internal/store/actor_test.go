package store

import "testing"

// TestActorOfNormalizesRepeatedPrefix 覆盖写库前的最后一道归一（#297）：
// 已带一个前缀的值透传，重复前缀压成一个，空值兜底成 system:api。
func TestActorOfNormalizesRepeatedPrefix(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "system:api"},
		{"system:orchestrator", "system:orchestrator"},
		{"user:00943866", "user:00943866"},
		{"user:user:00943866", "user:00943866"},
		{"user:user:user:00943866", "user:00943866"},
	}
	for _, tc := range cases {
		if got := actorOf(tc.in); got != tc.want {
			t.Fatalf("actorOf(%q) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}
