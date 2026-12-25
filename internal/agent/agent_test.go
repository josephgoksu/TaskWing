package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
		{LaunchSpec{Agent: "codex", Effort: "high"}, "codex exec --dangerously-bypass-approvals-and-sandbox -c 'model_reasoning_effort=high' -"},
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

func TestStartRunsAndInjectsProxyEnv(t *testing.T) {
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
	a, err := Start(context.Background(), prov, b, LaunchSpec{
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

// Stop, and the end of the run, must take the agent's own children with it:
// on this machine nothing else would.
func TestStopEndsTheWholeProcessTree(t *testing.T) {
	for name, stop := range map[string]func(a box.Agent, cancel func()){
		"stop":    func(a box.Agent, _ func()) { a.Stop() },
		"context": func(_ box.Agent, cancel func()) { cancel() },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			prov := &box.Local{Root: dir}
			b, _ := prov.Create(context.Background(), "t")
			_ = os.MkdirAll(b.RepoDir, 0o755)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			pidFile := filepath.Join(dir, "pid")
			a, err := Start(ctx, prov, b, LaunchSpec{LogPath: filepath.Join(dir, "log"), CustomCmd: "sleep 30 & echo $! > " + pidFile + "; wait"})
			if err != nil {
				t.Fatal(err)
			}
			within := func(what string, ok func() bool) {
				t.Helper()
				for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatal(what)
					}
				}
			}
			pid := 0
			within("the agent never started its child", func() bool {
				data, _ := os.ReadFile(pidFile)
				pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
				return pid > 0
			})
			alive := func() bool { return exec.Command("kill", "-0", strconv.Itoa(pid)).Run() == nil }
			if !alive() {
				t.Fatal("the agent died when Start returned")
			}
			stop(a, cancel)
			within("the agent's child still runs", func() bool { return !alive() })
			within("the agent still counts as running", func() bool { return !a.Status().Running })
		})
	}
}

// "exit 1" alone sends the user to a log file; the CLI said why.
func TestFailureNamesTheReason(t *testing.T) {
	dir := t.TempDir()
	prov := &box.Local{Root: dir}
	b, _ := prov.Create(context.Background(), "t")
	_ = os.MkdirAll(b.RepoDir, 0o755)
	a, err := Start(context.Background(), prov, b, LaunchSpec{LogPath: filepath.Join(dir, "log"), CustomCmd: "echo 'Invalid API key'; exit 1"})
	if err != nil {
		t.Fatal(err)
	}
	for a.Status().Running {
		time.Sleep(10 * time.Millisecond)
	}
	if st := a.Status(); !st.Failed || st.Err != "Invalid API key (exit 1)" {
		t.Fatalf("got %+v", st)
	}
	if _, err := Start(context.Background(), prov, b, LaunchSpec{Agent: "kimi"}); err == nil {
		t.Fatal("an agent without a CLI was started")
	}
}
