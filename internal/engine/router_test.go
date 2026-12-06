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
	def := r.ForCard(Card{ID: "c4", Complexity: "unknown"}, "claude", "opus-5-5", "medium")
	if def.Agent != "claude" || def.Model != "opus-5-5" {
		t.Fatalf("fallback route = %+v", def)
	}
}

func TestParseRoutesFleetMixSlots(t *testing.T) {
	r, err := ParseRoutes("2xclaude:opus-5-5,2xantigravity:gemini-4-neon:high")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Slots) != 4 {
		t.Fatalf("got %d slots, want 4", len(r.Slots))
	}
	want := []struct{ agent, model, effort string }{
		{"claude", "opus-5-5", "medium"},
		{"claude", "opus-5-5", "medium"},
		{"antigravity", "gemini-4-neon", "high"},
		{"antigravity", "gemini-4-neon", "high"},
	}
	for i, w := range want {
		got := r.ForCardAt(i, Card{ID: "c"}, "claude", "opus-5-5", "medium")
		if got.Agent != w.agent || got.Model != w.model || got.Effort != w.effort {
			t.Errorf("slot %d = %+v, want %+v", i, got, w)
		}
	}
}

func TestParseRoutesRejectsInvalid(t *testing.T) {
	for _, bad := range []string{"notanagent", "../bad=claude", "low=notanagent:foo", "200xclaude:opus-5-5"} {
		if _, err := ParseRoutes(bad); err == nil {
			t.Errorf("ParseRoutes(%q) succeeded, want error", bad)
		}
	}
}
