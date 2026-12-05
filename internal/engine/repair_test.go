package engine

import (
	"strings"
	"testing"
)

func TestScrubExamLeakRemovesHiddenPaths(t *testing.T) {
	in := "Check failed in internal/promo/taskwing_exam_test.go:42 because uppercase coupon codes returned ErrNotFound"
	got := scrubExamLeak(in)
	if strings.Contains(strings.ToLower(got), "taskwing_exam") {
		t.Fatalf("hidden exam path survived scrub: %q", got)
	}
	if !strings.Contains(got, "uppercase coupon codes") {
		t.Fatalf("lost plain-English explanation: %q", got)
	}
}

func TestDiagnosePromptForbidsHiddenTestLeak(t *testing.T) {
	plan := &Plan{Cards: []Card{{ID: "c1", Title: "Promo", Owns: []string{"internal/promo/**"}}}}
	checks := []Check{{Text: "Coupons match case-insensitively", Passed: false, Output: "FAIL: got ErrNotFound"}}
	p := diagnosePrompt(plan, checks)
	if !strings.Contains(p, "Never quote hidden test code") || !strings.Contains(p, "c1 (Promo)") {
		t.Fatalf("diagnosePrompt missing guardrails or card context:\n%s", p)
	}
}
