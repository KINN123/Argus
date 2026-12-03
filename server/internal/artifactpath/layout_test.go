package artifactpath

import (
	"strings"
	"testing"
)

func TestReadableLayout(t *testing.T) {
	name := "accuracy-dataset-a"
	got := RunnerDir(name)
	if !strings.HasPrefix(got, "runners/accuracy-dataset-a-") {
		t.Fatalf("RunnerDir = %q", got)
	}
	if strings.Contains(got, "attempts/") || strings.Contains(got, "/1") {
		t.Fatalf("new layout exposes attempt/seq: %q", got)
	}
	if InputDir(name) == RunnerDir(name) || !strings.HasPrefix(InputDir(name), "input/accuracy-dataset-a-") {
		t.Fatalf("InputDir = %q", InputDir(name))
	}
	if got := ExportRef(name); !strings.HasPrefix(got, "exports/accuracy-dataset-a-") || !strings.HasSuffix(got, ".exports.env") {
		t.Fatalf("ExportRef = %q", got)
	}
}

func TestRunnerSegmentSafeDeterministicAndCollisionResistant(t *testing.T) {
	a := RunnerSegment("Accuracy Dataset/A")
	b := RunnerSegment("accuracy dataset-a")
	if a == b {
		t.Fatalf("different source names collided: %q", a)
	}
	if a != RunnerSegment("Accuracy Dataset/A") {
		t.Fatal("segment must be deterministic")
	}
	for _, name := range []string{"", "中文 测试", "../../outside", "a/b\\c\x00"} {
		got := RunnerSegment(name)
		if strings.ContainsAny(got, "/\\\x00") || strings.Contains(got, "..") {
			t.Fatalf("unsafe segment for %q: %q", name, got)
		}
	}
}

func TestNameForLayoutUsesStoredInputRef(t *testing.T) {
	if got := NameForLayout(1, "input/accuracy-dataset-a-a1b2c3/", "accuracy-dataset-a"); got != "accuracy-dataset-a" {
		t.Fatalf("new NameForLayout = %q", got)
	}
	if got := NameForLayout(1, "attempts/1/input/2/", "accuracy-dataset-a"); got != "" {
		t.Fatalf("legacy attempt=1 must not use new path: %q", got)
	}
}

func TestLegacyLayoutReadCompatibility(t *testing.T) {
	if got := LegacyRunnerDir(2, 3); got != "attempts/2/runners/3" {
		t.Fatalf("LegacyRunnerDir = %q", got)
	}
	if got := LegacyInputDir(1, 2); got != "attempts/1/input/2" {
		t.Fatalf("LegacyInputDir = %q", got)
	}
}
