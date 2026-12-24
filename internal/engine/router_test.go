package engine

import (
	"slices"
	"testing"
)

var def0 = Route{"claude", "opus-5-5", "medium"}

// A rule for a tier wins over the fleet's slots, or it would never be used.
func TestRouteTiersWinOverSlots(t *testing.T) {
	r, err := ParseRoutes("2xclaude:opus-5-5,low=codex")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.For(0, Card{ID: "c1", Complexity: "low"}, def0); got != (Route{Agent: "codex"}) {
		t.Errorf("low piece got %+v", got) // and not claude's model
	}
	if got := r.For(0, Card{ID: "c1", Complexity: "high"}, def0); got.Agent != "claude" {
		t.Errorf("high piece got %+v", got)
	}
	if got := r.Agents("gemini"); !slices.Equal(got, []string{"claude", "codex"}) {
		t.Errorf("agents = %v", got)
	}
	if got := (Router{}).Agents("gemini"); !slices.Equal(got, []string{"gemini"}) {
		t.Errorf("agents without rules = %v", got)
	}
}

func TestParseRoutesAndForCard(t *testing.T) {
	r, err := ParseRoutes("low=opencode:qwen/qwen3-coder:free,medium=codex:gpt-5.3-codex:medium,high=claude:opus-5-5:high")
	if err != nil {
		t.Fatal(err)
	}
	low := r.For(0, Card{ID: "c1", Complexity: "low"}, def0)
	if low.Agent != "opencode" || low.Model != "qwen/qwen3-coder:free" || low.Effort != "" {
		t.Fatalf("low route = %+v", low)
	}
	med := r.For(0, Card{ID: "c2", Complexity: "medium"}, def0)
	if med.Agent != "codex" || med.Model != "gpt-5.3-codex" || med.Effort != "medium" {
		t.Fatalf("med route = %+v", med)
	}
	high := r.For(0, Card{ID: "c3", Complexity: "high"}, def0)
	if high.Agent != "claude" || high.Model != "opus-5-5" || high.Effort != "high" {
		t.Fatalf("high route = %+v", high)
	}
	def := r.For(0, Card{ID: "c4", Complexity: "unknown"}, def0)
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
		got := r.For(i, Card{ID: "c"}, def0)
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
