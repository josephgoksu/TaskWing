package box

import "testing"

func TestMeaningfulLineFiltersCLIWarnings(t *testing.T) {
	log := `Warning: Code Mode (experimental) isn't available: claude -p and Agent SDK apps get it only when CLAUDE_CODE_EXPERIMENTAL_CODE_MODE is set.
Warning: this sign-in ends between 2026-12-11 and 2026-12-14 (in 6 days at the earliest).
---
`
	if got := MeaningfulLine(log); got != "" {
		t.Fatalf("expected empty thought for warning-only log, got %q", got)
	}

	withWork := log + "\x1b[32mRunning go test -race ./internal/promo\x1b[0m\nWarning: trailing warning\n"
	if got := MeaningfulLine(withWork); got != "Running go test -race ./internal/promo" {
		t.Fatalf("got %q, want real progress line", got)
	}
}
