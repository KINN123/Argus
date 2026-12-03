package orchestrator

import (
	"strings"
	"testing"
)

func TestRunnerDirUsesReadableNameWithoutAttempt(t *testing.T) {
	s := &Scheduler{cfg: Config{StorageRoot: "/storage"}}
	got := s.runnerDir("t-1", 1, 2, "accuracy-dataset-a")
	if !strings.HasPrefix(got, "/storage/t-1/runners/accuracy-dataset-a-") {
		t.Fatalf("runnerDir = %q", got)
	}
	if strings.Contains(got, "attempts/") || strings.Contains(got, "/runners/2") {
		t.Fatalf("runnerDir leaks attempt/seq: %q", got)
	}
	if rel := relRunnerDir(1, 2, "accuracy-dataset-a"); !strings.HasPrefix(rel, "runners/accuracy-dataset-a-") {
		t.Fatalf("relRunnerDir = %q", rel)
	}
}

func TestRunnerDirKeepsLegacyAttemptCompatibility(t *testing.T) {
	s := &Scheduler{cfg: Config{StorageRoot: "/storage"}}
	if got := s.runnerDir("t-1", 2, 3, "accuracy-dataset-a"); got != "/storage/t-1/attempts/2/runners/3" {
		t.Fatalf("legacy runnerDir = %q", got)
	}
}
