package engine

import (
	"strings"
	"testing"
)

func TestEstimatePlanCost(t *testing.T) {
	plan := &Plan{
		Cards: []Card{
			{ID: "c1", Complexity: "low"},
			{ID: "c2", Complexity: "high"},
		},
	}
	router, err := ParseRoutes("low=opencode:qwen/qwen3-coder,high=claude:opus-5-5")
	if err != nil {
		t.Fatal(err)
	}
	est := EstimatePlanCost(plan, router, "claude", "opus-5-5", "medium")
	if est.MinUSD <= 0 || est.MaxUSD <= est.MinUSD {
		t.Fatalf("unexpected estimate range: %+v", est)
	}
	line := est.Format(len(plan.Cards))
	if !strings.Contains(line, "opencode:qwen/qwen3-coder") || !strings.Contains(line, "claude:opus-5-5") {
		t.Fatalf("price tag missing routed models: %s", line)
	}
}

func TestCostForTokens(t *testing.T) {
	opus := costForTokens("claude", "opus-5-5", 100_000, 10_000)
	qwen := costForTokens("opencode", "qwen/qwen3-coder", 100_000, 10_000)
	if opus <= qwen*10 {
		t.Fatalf("expected opus (%v) to cost >10x open-weight qwen (%v)", opus, qwen)
	}
}
