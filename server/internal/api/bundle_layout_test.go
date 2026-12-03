package api

import "testing"

func TestBundleArtifactNamePromotesResults(t *testing.T) {
	rel := "runners/accuracy-dataset-a-a1b2c3/result.html"
	if got := bundleArtifactName(rel); got != "result/accuracy-dataset-a-a1b2c3/result.html" {
		t.Fatalf("bundleArtifactName = %q", got)
	}
	if got := bundleArtifactName("runners/accuracy-dataset-a-a1b2c3/logs/stdout.log"); got != "logs/artifacts/accuracy-dataset-a-a1b2c3/logs/stdout.log" {
		t.Fatalf("log path = %q", got)
	}
	if got := bundleArtifactName("input/accuracy-dataset-a-a1b2c3/params.jsonl"); got != "input/accuracy-dataset-a-a1b2c3/params.jsonl" {
		t.Fatalf("input path = %q", got)
	}
	if got := bundleArtifactName("attempts/1/runners/2/result.json"); got != "result/attempts/1/runners/2/result.json" {
		t.Fatalf("legacy result should remain readable = %q", got)
	}
}
