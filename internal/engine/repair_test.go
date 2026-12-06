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

func TestMatchFailedCheckNeverStampsPassingChecks(t *testing.T) {
	checks := []Check{
		{ID: "k1", Text: "already passed", Passed: true},
		{ID: "k2", Text: "web LOC", Passed: false},
		{ID: "k3", Text: "web tests", Passed: true},
		{ID: "k4", Text: "go LOC", Passed: false},
	}
	// Exact check_id matches failed check k4 (index 3).
	if got := matchFailedCheck(checks, Diagnosis{CheckID: "k4"}); got != 3 {
		t.Fatalf("match k4 = %d, want 3", got)
	}
	// Positional Check=1 points at passing k1: must return -1, never stamp k1!
	if got := matchFailedCheck(checks, Diagnosis{Check: 1}); got != -1 {
		t.Fatalf("passing check 1 must not match, got %d", got)
	}
	// CheckID pointing at passing k1 must also return -1.
	if got := matchFailedCheck(checks, Diagnosis{CheckID: "k1"}); got != -1 {
		t.Fatalf("passing k1 must not match, got %d", got)
	}
	// Positional fallback works when pointing at an actually failed check (k2 -> index 1).
	if got := matchFailedCheck(checks, Diagnosis{Check: 2}); got != 1 {
		t.Fatalf("match check 2 = %d, want 1", got)
	}
}
