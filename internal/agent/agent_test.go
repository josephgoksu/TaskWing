package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

func TestCommandForRuntimes(t *testing.T) {
	cases := []struct {
		spec LaunchSpec
		want string
	}{
		{LaunchSpec{Agent: "claude", Model: "claude-sonnet-4-5", Effort: "low"}, "claude -p --dangerously-skip-permissions --model 'claude-sonnet-4-5' --effort 'low'"},
		{LaunchSpec{Agent: "codex", Model: "gpt-5.3-codex"}, "codex exec --dangerously-bypass-approvals-and-sandbox -m 'gpt-5.3-codex' -"},
		{LaunchSpec{Agent: "opencode", Model: "openrouter/qwen/qwen3-coder"}, `opencode run -m 'openrouter/qwen/qwen3-coder' "$(cat)"`},
		{LaunchSpec{Agent: "gemini", Model: "gemini-2.5-pro"}, "gemini -p '' --yolo -m 'gemini-2.5-pro'"},
		{LaunchSpec{CustomCmd: "my-agent --flag"}, "my-agent --flag"},
	}
	for _, tc := range cases {
		if got := CommandFor(tc.spec); got != tc.want {
			t.Errorf("CommandFor(%+v) = %q, want %q", tc.spec, got, tc.want)
		}
	}
}

func TestExecRuntimeRunsAndInjectsProxyEnv(t *testing.T) {
	dir := t.TempDir()
	prov := &box.Local{Root: dir}
	b, err := prov.Create(context.Background(), "agent-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(b.RepoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "agent.log")
	a, err := ExecRuntime{}.Start(context.Background(), prov, b, LaunchSpec{
		Prompt:    "hello prompt",
		LogPath:   logPath,
		Env:       map[string]string{"ANTHROPIC_API_KEY": "tw-proxy-abc123", "ANTHROPIC_BASE_URL": "http://127.0.0.1:9999/anthropic"},
		CustomCmd: `cat; echo "KEY=$ANTHROPIC_API_KEY"; echo "PROOF: worked"`,
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := a.Status()
		if !st.Running {
			if st.Failed {
				t.Fatalf("agent failed: %s\nlog: %s", st.Err, st.Final)
			}
			if !strings.Contains(st.Final, "hello prompt") || !strings.Contains(st.Final, "KEY=tw-proxy-abc123") {
				t.Fatalf("unexpected final output: %q", st.Final)
			}
			if st.Thought != "PROOF: worked" {
				t.Fatalf("got thought %q, want PROOF: worked", st.Thought)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("execAgent did not finish in time")
}
