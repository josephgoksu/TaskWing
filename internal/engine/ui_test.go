package engine

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

func TestRenderBoardLinesPodsAndMatrixAlignment(t *testing.T) {
	u := &ui{tty: true, color: true}
	now := time.Now().Add(-75 * time.Second)

	// 4 agents -> fan-out sandbox pods with exact right-border alignment.
	cards4 := []cardView{
		{n: 1, title: "Market Overview API", state: stDone, thought: "fixed N+1 query", route: "claude:opus-5-5", took: 62 * time.Second},
		{n: 2, title: "Heatmap Component", state: stWorking, thought: "editing treemap", route: "claude:opus-5-5", started: now},
		{n: 3, title: "Movers & Sectors", state: stWorking, thought: "running vitest", route: "antigravity:gemini-4-neon:high", started: now},
		{n: 4, title: "Story Finder Cleanup", state: stWaiting, thought: "starting a sandbox", route: "antigravity:gemini-4-neon:high"},
	}
	lines := u.renderBoardLines("Build", now, cards4, 92, 3)
	if len(lines) < 10 {
		t.Fatalf("expected framed pod board, got %d lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	wantW := visWidth(lines[0])
	for i, l := range lines {
		if got := visWidth(l); got != wantW {
			t.Errorf("line %d width = %d, want %d:\n%s", i, got, wantW, l)
		}
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"╭───────╮", "╰───────╯", "▼", "SWARM", "claude:opus-5-5", "agy:gemini-4-ne"} {
		if !strings.Contains(joined, want) {
			t.Errorf("4-agent board missing %q:\n%s", want, joined)
		}
	}

	// 24 agents -> compact swarm matrix (no pods, still aligned and concise).
	cards24 := make([]cardView, 24)
	for i := range cards24 {
		st := stWorking
		if i < 10 {
			st = stDone
		} else if i == 23 {
			st = stStuck
		}
		cards24[i] = cardView{n: i + 1, title: "Card", state: st, thought: "working"}
	}
	lines24 := u.renderBoardLines("Build", now, cards24, 90, 1)
	wantW24 := visWidth(lines24[0])
	for i, l := range lines24 {
		if got := visWidth(l); got != wantW24 {
			t.Errorf("24-agent line %d width = %d, want %d:\n%s", i, got, wantW24, l)
		}
	}
	// Every state, long times and 3-digit numbers keep the frame straight.
	cards120 := make([]cardView, 120)
	for i := range cards120 {
		cards120[i] = cardView{n: i + 1, title: "Card", state: []string{stDone, stWorking, stStuck, stWaiting}[i%4], thought: "x", took: 11 * time.Minute, started: now}
	}
	lines120 := u.renderBoardLines("Build", time.Now().Add(-12*time.Minute), cards120, 80, 1)
	for i, l := range lines120 {
		if got := visWidth(l); got != visWidth(lines120[len(lines120)-1]) {
			t.Errorf("120-agent line %d is %d wide:\n%s", i, got, l)
			break
		}
	}
	if strings.Contains(strings.Join(lines24, "\n"), "╭───────╮") {
		t.Errorf("24-agent board should use compact swarm matrix instead of pods")
	}
}

func TestRenderStatusAndDemo(t *testing.T) {
	var buf bytes.Buffer
	RenderStatus(&buf, &RunStatus{
		RunID:    "tw-20261206-140639-4e51",
		Task:     "fix markets bugs",
		State:    RunDone,
		Provider: "boat",
		Cards: []CardStatus{
			{ID: "c1", Title: "Overview", State: "done"},
			{ID: "c2", Title: "Heatmap", State: "stuck"},
		},
		Passed: 2,
		Total:  2,
		Error:  "gh pr create failed",
		Next:   "taskwing resume tw-20261206-140639-4e51",
	})
	out := buf.String()
	if !strings.Contains(out, "╭───────╮") || !strings.Contains(out, "2 of 2 checks passed") || !strings.Contains(out, "gh pr create failed") || !strings.Contains(out, "Next: taskwing resume") {
		t.Fatalf("unexpected RenderStatus output:\n%s", out)
	}

	var demoBuf bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := RunDemo(ctx, &demoBuf, 4); err != nil {
		t.Fatalf("RunDemo failed: %v", err)
	}
	if !strings.Contains(demoBuf.String(), "4 of 4 checks passed") {
		t.Fatalf("RunDemo missing completion line:\n%s", demoBuf.String())
	}
	if strings.Contains(demoBuf.String(), "\x1b[") {
		t.Fatalf("a piped demo holds cursor codes:\n%q", demoBuf.String())
	}
}

func TestTypedAheadIsNotAnAnswer(t *testing.T) {
	in, keys := io.Pipe()
	u := &ui{out: io.Discard, in: in, inTTY: true}
	go func() { _, _ = io.WriteString(keys, "y\ny\n") }()
	u.dropTyped()
	go func() { _, _ = io.WriteString(keys, "n\n") }()
	if got, err := u.prompt(context.Background(), "?"); got != "n" || err != nil {
		t.Errorf("answer = %q, %v", got, err)
	}
}
