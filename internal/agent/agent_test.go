package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
		{
			LaunchSpec{Agent: "claude", Model: "claude-sonnet-4-5", Effort: "low", Prompt: "fix it"},
			"claude -p 'fix it' --verbose --output-format stream-json --autocompact 150000 --model 'claude-sonnet-4-5' --effort 'low' --dangerously-skip-permissions </dev/null",
		},
		{
			LaunchSpec{Agent: "claude", SessionID: "sid-1", Resume: true, Tools: []string{"Read", "Edit"}, Prompt: "go"},
			"claude -p 'go' --verbose --output-format stream-json --autocompact 150000 --resume 'sid-1' --allowedTools 'Read' 'Edit' </dev/null",
		},
		{
			LaunchSpec{Agent: "antigravity", Model: "gemini-3-pro", SessionID: "conv-1", Prompt: "build"},
			"AGY_CLI_AUTO_COMPACT_OVERRIDE=150000 agy --no-server --dangerously-skip-permissions --output-format stream-json --model 'gemini-3-pro' --conversation 'conv-1' --disable-slash-commands -p 'build' </dev/null",
		},
		{
			LaunchSpec{Agent: "codex", Model: "gpt-5.3-codex"},
			"codex exec --dangerously-bypass-approvals-and-sandbox --json -m 'gpt-5.3-codex' -",
		},
		{
			LaunchSpec{Agent: "codex", Effort: "high"},
			"codex exec --dangerously-bypass-approvals-and-sandbox --json -c 'model_reasoning_effort=high' -",
		},
		{
			LaunchSpec{Agent: "opencode", Model: "openrouter/qwen/qwen3-coder", SessionID: "s1", Prompt: "ship"},
			`export PWD="$TW_REPO" && opencode run --standalone --format json -m 'openrouter/qwen/qwen3-coder' --session 's1' 'ship' </dev/null`,
		},
		{
			LaunchSpec{Agent: "gemini", Model: "gemini-2.5-pro"},
			"gemini -p '' --yolo --output-format stream-json -m 'gemini-2.5-pro'",
		},
		{
			LaunchSpec{CustomCmd: "my-agent --flag"},
			"my-agent --flag",
		},
	}
	for _, tc := range cases {
		if got := CommandFor(tc.spec); got != tc.want {
			t.Errorf("CommandFor(%+v)\n got: %q\nwant: %q", tc.spec, got, tc.want)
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
			if st.LastLineAt.IsZero() {
				t.Fatal("LastLineAt was not updated")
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
	st := a.Status()
	if !st.Failed || st.Err != "Invalid API key (exit 1)" {
		t.Fatalf("got %+v", st)
	}
	var authErr *AuthExpired
	if !errors.As(st.TypedErr, &authErr) || IsRetryable(st.TypedErr) {
		t.Fatalf("TypedErr = %T (%v), want non-retryable *AuthExpired", st.TypedErr, st.TypedErr)
	}
	if _, err := Start(context.Background(), prov, b, LaunchSpec{Agent: "kimi"}); err == nil {
		t.Fatal("an agent without a CLI was started")
	}
	if _, err := Start(context.Background(), prov, b, LaunchSpec{Agent: "antigravity", Tools: []string{"Read"}}); !errors.As(err, new(*UnsupportedTools)) {
		t.Fatalf("got %v, want *UnsupportedTools", err)
	}
}

// A CLI whose login expired says so and exits 1; the user must see why.
func TestExpiredLoginIsTheFailureReason(t *testing.T) {
	cases := []struct{ name, cmd, want string }{
		{"codex refresh", `echo 'Starting codex'; echo 'ERROR: Your access token could not be refreshed because your refresh token has expired. Please log out and sign in again.' >&2; exit 1`,
			"Your access token could not be refreshed"},
		{"failed refresh then warning", `echo 'Error: failed to refresh token: 401'; echo 'Warning: update available'; exit 1`,
			"failed to refresh token"},
		{"later real error wins", `echo 'Warning: this sign-in ends between 2026-12-11 and 2026-12-14'; echo 'Invalid API key'; exit 1`,
			"Invalid API key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			prov := &box.Local{Root: dir}
			b, _ := prov.Create(context.Background(), "t")
			_ = os.MkdirAll(b.RepoDir, 0o755)
			a, err := Start(context.Background(), prov, b, LaunchSpec{LogPath: filepath.Join(dir, "log"), CustomCmd: tc.cmd})
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for a.Status().Running && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			st := a.Status()
			if !st.Failed || !strings.Contains(st.Err, tc.want) || !strings.HasSuffix(st.Err, "(exit 1)") {
				t.Fatalf("Err = %q, want it to contain %q and end in (exit 1)", st.Err, tc.want)
			}
		})
	}
}

// While the agent is running the expiry line stays off the live board.
func TestExpiredLoginStaysNoiseWhileRunning(t *testing.T) {
	line := "Your access token could not be refreshed. Please sign in again."
	if !box.IsBannerNoise(line) || box.MeaningfulLine(line) != "" {
		t.Fatal("login-expiry line shown as live progress")
	}
	if box.FailureLine("working\n"+line+"\n---\n") != line {
		t.Fatal("FailureLine dropped the login-expiry line")
	}
	if box.FailureLine("Warning: this sign-in ends between 2026-12-11 and 2026-12-14\n") != "" {
		t.Fatal("an advance sign-in warning was taken as the failure")
	}
}

func TestLedgerStreamsAndTruncation(t *testing.T) {
	now := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)

	t.Run("claude", func(t *testing.T) {
		l := NewLedger("claude")
		l.Feed(`{"type":"system","subtype":"init","session_id":"s-1"}`, now)
		l.Feed(`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"c1","name":"Read"},{"type":"tool_use","id":"c2","name":"Edit"}],"usage":{"input_tokens":100,"output_tokens":50,"cache_read_input_tokens":200,"cache_creation_input_tokens":10}}}`, now.Add(time.Second))
		if l.Thought != "ai -> Read, Edit" {
			t.Fatalf("Thought = %q", l.Thought)
		}
		// Duplicate message id must not double-count usage.
		l.Feed(`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"working"}],"usage":{"input_tokens":100,"output_tokens":50,"cache_read_input_tokens":200,"cache_creation_input_tokens":10}}}`, now.Add(2*time.Second))
		l.Feed(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c1","is_error":false}]}}`, now.Add(3*time.Second))
		if l.Thought != "tool Read" {
			t.Fatalf("Thought = %q", l.Thought)
		}
		l.Feed(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c2","is_error":true}]}}`, now.Add(4*time.Second))
		if l.Thought != "tool Edit failed" {
			t.Fatalf("Thought = %q", l.Thought)
		}
		l.Feed(`{"type":"result","subtype":"success","is_error":false,"result":"done","total_cost_usd":0.12,"usage":{"input_tokens":100,"output_tokens":50,"cache_read_input_tokens":200,"cache_creation_input_tokens":10}}`, now.Add(5*time.Second))
		if err := l.Finish(0, nil, now.Add(5*time.Second)); err != nil {
			t.Fatal(err)
		}
		if l.SessionID != "s-1" || l.Final != "done" || l.Usage.Turns != 1 || l.Usage.ToolCalls != 2 || l.Usage.ToolFailures != 1 || l.ContextTokens != 310 || !l.Usage.UsageKnown || l.Usage.CostUSD != 0.12 {
			t.Fatalf("unexpected ledger: %+v", l)
		}
		if !l.LastLineAt.Equal(now.Add(5 * time.Second)) {
			t.Fatalf("LastLineAt = %v", l.LastLineAt)
		}
	})

	t.Run("antigravity step delta sum and rate limit", func(t *testing.T) {
		l := NewLedger("antigravity")
		l.Feed(`{"event":"init","conversation_id":"conv-9"}`, now)
		l.Feed(`{"event":"step_update","step_update":{"step_index":1,"step_type":"agent_response","text_delta":"hi ","usage":{"input_tokens":500,"output_tokens":40,"cache_read_tokens":1000}}}`, now)
		l.Feed(`{"event":"step_update","step_update":{"step_index":1,"step_type":"agent_response","usage":{"input_tokens":500,"output_tokens":40,"cache_read_tokens":1000}}}`, now) // dup step ignored
		l.Feed(`{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","tool_name":"Bash"}}`, now)
		l.Feed(`{"event":"step_update","step_update":{"step_index":2,"state":"DONE","tool_name":"Bash"}}`, now)
		l.Feed(`{"event":"result","result":{"status":"SUCCESS","response":"final","usage":{"input_tokens":999999}}}`, now)
		if err := l.Finish(0, nil, now); err != nil {
			t.Fatal(err)
		}
		// Must sum step deltas (500), never result.usage (999999).
		if l.Usage.Input != 500 || l.Usage.Output != 40 || l.Usage.CacheRead != 1000 || l.ContextTokens != 1500 || l.Thought != "tool Bash" || l.Final != "final" {
			t.Fatalf("unexpected agy ledger: %+v", l)
		}

		l2 := NewLedger("antigravity")
		l2.Feed(`{"event":"result","result":{"status":"ERROR","error":"RESOURCE_EXHAUSTED: quota resets after 44m27s"}}`, now)
		var rl *RateLimited
		if !errors.As(l2.Finish(0, nil, now), &rl) {
			t.Fatalf("want *RateLimited, got %v", l2.TypedErr)
		}
		wantReset := now.Add(44*time.Minute + 27*time.Second)
		if !rl.ResetsAt.Equal(wantReset) {
			t.Fatalf("ResetsAt = %v, want %v", rl.ResetsAt, wantReset)
		}
	})

	t.Run("opencode step_finish and silent truncation", func(t *testing.T) {
		l := NewLedger("opencode")
		l.Feed(`{"type":"step_start","sessionID":"oc-1"}`, now)
		l.Feed(`{"type":"tool_use","sessionID":"oc-1","part":{"tool":"Bash","state":{"status":"completed"}}}`, now)
		// Exit 0 without step_finish after tool call = silent truncation -> CoderCrashed.
		var crashed *CoderCrashed
		if !errors.As(l.Finish(0, nil, now), &crashed) {
			t.Fatalf("expected CoderCrashed on truncation, got %v", l.TypedErr)
		}
		// Trailing text-only answer without step_finish counts as finished with UsageKnown=false.
		l2 := NewLedger("opencode")
		l2.Feed(`{"type":"step_start","sessionID":"oc-2"}`, now)
		l2.Feed(`{"type":"text","sessionID":"oc-2","part":{"text":"all done"}}`, now)
		if err := l2.Finish(0, nil, now); err != nil || l2.Final != "all done" || l2.Usage.UsageKnown {
			t.Fatalf("got err=%v final=%q known=%v", err, l2.Final, l2.Usage.UsageKnown)
		}
	})

	t.Run("codex and gemini", func(t *testing.T) {
		lc := NewLedger("codex")
		lc.Feed(`{"type":"thread.started","thread_id":"th-1"}`, now)
		lc.Feed(`{"type":"item.completed","item":{"type":"command_execution","status":"failed","exit_code":1}}`, now)
		lc.Feed(`{"type":"turn.completed","usage":{"input_tokens":1200,"cached_input_tokens":800,"output_tokens":90}}`, now)
		if err := lc.Finish(0, nil, now); err != nil {
			t.Fatal(err)
		}
		if lc.Usage.Input != 400 || lc.Usage.CacheRead != 800 || lc.Usage.ToolFailures != 1 || lc.Thought != "tool exec failed" {
			t.Fatalf("unexpected codex ledger: %+v", lc)
		}

		lg := NewLedger("gemini")
		lg.Feed(`{"type":"init","session_id":"g-1"}`, now)
		lg.Feed(`{"type":"message","role":"assistant","content":"ok"}`, now)
		lg.Feed(`{"type":"result","status":"success","stats":{"input_tokens":300,"output_tokens":20,"cached":100}}`, now)
		if err := lg.Finish(0, nil, now); err != nil || lg.Final != "ok" || lg.Usage.Input != 300 {
			t.Fatalf("unexpected gemini ledger: %+v, err=%v", lg, err)
		}
	})
}

func TestTypedFailuresRetryableAndParsing(t *testing.T) {
	now := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	retryable := []Failure{&RateLimited{}, &Stalled{After: time.Minute}, &ContextPressure{Tokens: 160000}, &CoderCrashed{ExitCode: 1}}
	for _, f := range retryable {
		if !f.Retryable() || !IsRetryable(f) {
			t.Errorf("%T should be retryable", f)
		}
	}
	nonRetryable := []Failure{&AuthExpired{}, &CoderNotFound{Agent: "agy"}, &UnsupportedTools{Agent: "agy", Tools: []string{"Read"}}}
	for _, f := range nonRetryable {
		if f.Retryable() || IsRetryable(f) {
			t.Errorf("%T should not be retryable", f)
		}
	}
	if at := ResetFromEpoch(1798394400); at.Unix() != 1798394400 {
		t.Fatalf("ResetFromEpoch = %v", at)
	}
	if at, ok := ParseRateLimitReset("Error 429: quota resets in 44m27s", now); !ok || !at.Equal(now.Add(44*time.Minute+27*time.Second)) {
		t.Fatalf("ParseRateLimitReset = (%v, %v)", at, ok)
	}
}

func TestSessionHelpersAndSingleShot(t *testing.T) {
	id := NewSessionID()
	if len(id) != 36 || strings.Count(id, "-") != 4 {
		t.Fatalf("bad uuid: %q", id)
	}
	cfgDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
	if ClaudeSessionExists(id) {
		t.Fatal("session should not exist yet")
	}
	p := filepath.Join(cfgDir, "projects", "demo", id+".jsonl")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, []byte("{}\n"), 0o600)
	if !ClaudeSessionExists(id) {
		t.Fatal("session should exist")
	}

	if got, err := ParseSessionID("antigravity", `{"event":"init","conversation_id":"c-42"}`+"\n"); err != nil || got != "c-42" {
		t.Fatalf("ParseSessionID(agy) = (%q, %v)", got, err)
	}
	if got, err := ParseSessionID("opencode", `{"data":{"id":"oc-99"}}`); err != nil || got != "oc-99" {
		t.Fatalf("ParseSessionID(opencode) = (%q, %v)", got, err)
	}
	if got := CompactCommand("antigravity", "c-42", "gemini-3-pro"); !strings.Contains(got, "--model 'gemini-3-pro'") || !strings.Contains(got, "/compact") {
		t.Fatalf("CompactCommand(agy) = %q", got)
	}
	if ContinuationHeader(1) != "" || !strings.HasPrefix(ContinuationHeader(2), "Try 2:") {
		t.Fatalf("bad ContinuationHeader")
	}

	argv := HostCommand(SingleShotSpec{Agent: "claude", Model: "sonnet", SystemPrompt: "sys", Prompt: "hi", JSONSchema: `{"type":"object"}`})
	for _, want := range []string{"--tools", "--max-turns", "2", "--strict-mcp-config", "--system-prompt", "--json-schema"} {
		if !slices.Contains(argv, want) {
			t.Errorf("HostCommand missing %q: %v", want, argv)
		}
	}
	res, err := ParseSingleShot("claude", `{"is_error":false,"result":"ok","structured_output":{"verdict":"pass"},"total_cost_usd":0.03,"usage":{"input_tokens":10,"output_tokens":5}}`)
	if err != nil || res.Text != "ok" || string(res.StructuredOutput) != `{"verdict":"pass"}` || res.Usage.CostUSD != 0.03 {
		t.Fatalf("ParseSingleShot = (%+v, %v)", res, err)
	}
}
