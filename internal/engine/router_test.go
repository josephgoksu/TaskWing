package engine

import "testing"

func TestParseRoutesAndForCard(t *testing.T) {
	r, err := ParseRoutes("low=opencode:qwen/qwen3-coder:free,medium=codex:gpt-5.3-codex:medium,high=claude:opus-5-5:high")
	if err != nil {
		t.Fatal(err)
	}
	low := r.ForCard(Card{ID: "c1", Complexity: "low"}, "claude", "opus-5-5", "medium")
	if low.Agent != "opencode" || low.Model != "qwen/qwen3-coder:free" || low.Effort != "" {
		t.Fatalf("low route = %+v", low)
	}
	med := r.ForCard(Card{ID: "c2", Complexity: "medium"}, "claude", "opus-5-5", "medium")
	if med.Agent != "codex" || med.Model != "gpt-5.3-codex" || med.Effort != "medium" {
		t.Fatalf("med route = %+v", med)
	}
	high := r.ForCard(Card{ID: "c3", Complexity: "high"}, "claude", "opus-5-5", "medium")
	if high.Agent != "claude" || high.Model != "opus-5-5" || high.Effort != "high" {
		t.Fatalf("high route = %+v", high)
	}
	// Unknown complexity falls back cleanly.
	def := r.ForCard(Card{ID: "c4", Complexity: "unknown"}, "claude", "opus-5-5", "medium")
	if def.Agent != "claude" || def.Model != "opus-5-5" {
		t.Fatalf("fallback route = %+v", def)
	}
}

func TestParseRoutesRejectsInvalid(t *testing.T) {
	for _, bad := range []string{"badformat", "tiny=claude", "low=notanagent:foo"} {
		if _, err := ParseRoutes(bad); err == nil {
			t.Errorf("ParseRoutes(%q) succeeded, want error", bad)
		}
	}
}
