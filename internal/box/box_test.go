package box

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// stubBoat writes a fake boat CLI whose body handles "$cmd" with the rest of
// the arguments in "$@". Every call is appended to the returned calls file.
func stubBoat(t *testing.T, body string) (*Boat, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("stub scripts need bash")
	}
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := "#!/usr/bin/env bash\necho \"$*\" >> '" + calls + "'\ncmd=$1; shift\n" + body + "\n"
	bin := filepath.Join(dir, "boat")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Boat{Bin: bin, Base: "base1"}, calls
}

func readCalls(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// sshStub runs the remote string like boat ssh does.
const sshStub = `[ "$cmd" = ssh ] || exit 1
shift; [ "$1" = "--" ] && shift
exec bash -c "$1"`

// A script can write to stderr without end. The start of it, where docker says
// what is wrong, and the end, where boat puts the exit code, are kept.
func TestEnds(t *testing.T) {
	var e ends
	for _, s := range []string{"first ", strings.Repeat("x", 3*endsMax), strings.Repeat("y", 10), " last"} {
		if n, err := e.Write([]byte(s)); n != len(s) || err != nil {
			t.Fatal(n, err)
		}
	}
	if s := e.String(); len(s) != 2*endsMax || !strings.HasPrefix(s, "first x") || !strings.HasSuffix(s, "yy last") {
		t.Errorf("%d bytes, %.10q ... %.10q", len(s), s, s[max(0, len(s)-10):])
	}
	e = ends{}
	_, _ = e.Write([]byte("all of it"))
	if e.String() != "all of it" {
		t.Errorf("%q", e.String())
	}
	boat, _ := stubBoat(t, sshStub)
	docker := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(docker, []byte("#!/usr/bin/env bash\nexec bash -c \"${@: -1}\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, p := range []Provider{boat, &Docker{Bin: docker}, &Local{Root: dir}} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		rc, err := p.Exec(context.Background(), &Box{ID: "b1", RepoDir: dir, dir: dir}, "head -c 50000000 /dev/zero >&2; exit 5", nil, nil)
		runtime.ReadMemStats(&after)
		if used := after.TotalAlloc - before.TotalAlloc; rc != 5 || err != nil || used > 10_000_000 {
			t.Errorf("%s: exit code %d, %v, %d bytes used", p.Name(), rc, err, used)
		}
	}
}

func TestIsExecutorErrorAndBoatCheckExpired(t *testing.T) {
	if !isExecutorError("⚠ agent executor error: Error 429 RESOURCE_EXHAUSTED") {
		t.Error("expected executor error banner to be detected")
	}
	if !isExecutorError("Error 429: Quota exceeded for free tier") {
		t.Error("expected 429 quota error to be detected")
	}
	if isExecutorError("All 12 tests pass. PROOF: ok") || isExecutorError("I now retry on error 429 when the quota exceeded text comes back") {
		t.Error("normal answer falsely flagged as executor error")
	}
	p, _ := stubBoat(t, `case $cmd in info) echo "sandbox not found (404)" >&2; exit 1 ;; esac`)
	if err := p.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "taskwing setup") {
		t.Fatalf("expected missing base error, got %v", err)
	}
}

func TestBoatExecExitCode(t *testing.T) {
	p, _ := stubBoat(t, sshStub)
	b := &Box{ID: "b1", RepoDir: "/tmp"}
	for _, tc := range []struct {
		name, script string
		want         int
	}{
		{"plain exit", "exit 3", 3},
		{"old-style marker on stderr", "echo __TW_RC=0 >&2; exit 5", 5},
		{"guessed nonce marker", "echo __TW_RC_0000000000000000=0 >&2; exit 4", 4},
		{"success", "echo hi", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc, err := p.Exec(context.Background(), b, tc.script, nil, nil)
			if err != nil || rc != tc.want {
				t.Fatalf("got rc=%d err=%v, want %d", rc, err, tc.want)
			}
		})
	}

	// boat adds its own error line to the output of a command that fails; an
	// exam would show it instead of the reason the check failed.
	t.Run("clean output", func(t *testing.T) {
		p, _ := stubBoat(t, `shift 2; bash -c "$1" || { echo '{"error":"ssh command exited"}'; exit 1; }`)
		var out bytes.Buffer
		if rc, err := p.Exec(context.Background(), b, "echo why; exit 1", nil, &out); rc != 1 || err != nil || out.String() != "why\n" {
			t.Fatalf("got rc=%d err=%v output %q", rc, err, out.String())
		}
	})

	// A script that claims success and then hangs must not pass.
	t.Run("timeout", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		start := time.Now()
		rc, err := p.Exec(ctx, b, "echo __TW_RC=0 >&2; sleep 30", nil, nil)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got rc=%d err=%v, want a deadline error", rc, err)
		}
		if took := time.Since(start); took > 3*time.Second {
			t.Fatalf("Exec took %s after the timeout", took)
		}
	})
}

func TestBoatCreateParsesEvents(t *testing.T) {
	t.Run("progress then done", func(t *testing.T) {
		p, calls := stubBoat(t, `case $cmd in
fork) echo '{"event":"progress","message":"forking"}'; echo 'Forking box...'; echo '{"event":"done","id":"bx1"}' ;;
rename) ;;
esac`)
		b, err := p.Create(context.Background(), "taskwing-1")
		if err != nil || b.ID != "bx1" {
			t.Fatalf("got %+v, %v", b, err)
		}
		if got := readCalls(t, calls); !slices.Contains(got, "rename bx1 taskwing-1") {
			t.Fatalf("no rename call: %q", got)
		}
	})
	t.Run("error event with id", func(t *testing.T) {
		p, calls := stubBoat(t, `case $cmd in
fork) echo '{"event":"progress","id":"bx2"}'; echo '{"event":"error","error":"out of capacity"}' ;;
esac`)
		if _, err := p.Create(context.Background(), "taskwing-2"); err == nil || !strings.Contains(err.Error(), "out of capacity") {
			t.Fatalf("got err %v", err)
		}
		if got := readCalls(t, calls); !slices.Contains(got, "delete --yes bx2") {
			t.Fatalf("box not deleted: %q", got)
		}
	})
	t.Run("rename fails", func(t *testing.T) {
		p, calls := stubBoat(t, `case $cmd in
fork) echo '{"event":"done","id":"bx3"}' ;;
rename) echo 'no such box' >&2; exit 1 ;;
esac`)
		if _, err := p.Create(context.Background(), "taskwing-3"); err == nil || !strings.Contains(err.Error(), "boat rename") {
			t.Fatalf("got err %v", err)
		}
		if got := readCalls(t, calls); !slices.Contains(got, "delete --yes bx3") {
			t.Fatalf("box not deleted: %q", got)
		}
	})
	t.Run("no base", func(t *testing.T) {
		if _, err := (&Boat{}).Create(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "taskwing setup") {
			t.Fatalf("got err %v", err)
		}
	})
}

// The environment is what keeps the user's GitHub login out of every box, so
// setup sets it even when an earlier setup was cut off right after making it.
func TestBoatSetup(t *testing.T) {
	p, calls := stubBoat(t, `case "$cmd" in
new) echo '{"id":"bx_new1"}' ;;
info) exit 1 ;;
stop) exit 1 ;;
esac`)
	if _, err := p.Setup(context.Background(), io.Discard); err == nil {
		t.Fatal("no error although the base box could not be stopped")
	}
	got := strings.Join(readCalls(t, calls), "\n")
	if !strings.Contains(got, "env set tw-agents --agents-credentials=true --github=false --secrets=false") {
		t.Errorf("the environment that was there already may hold the GitHub login:\n%s", got)
	}
	if !strings.Contains(got, "delete --yes bx_new1") {
		t.Errorf("a running base box was left behind:\n%s", got)
	}
}

// A copy that fails before it has an id must not take the base box with it.
func TestBoatCreateNeverDeletesTheBase(t *testing.T) {
	p, calls := stubBoat(t, `[ "$cmd" = fork ] && echo '{"event":"forking","id":"base1"}'; exit 1`)
	if _, err := p.Create(context.Background(), "x"); err == nil {
		t.Fatal("no error")
	}
	if got := strings.Join(readCalls(t, calls), "\n"); strings.Contains(got, "delete") {
		t.Errorf("deleted the base box:\n%s", got)
	}
}

// A script that runs over must also end in the box: a hung check would disturb
// the ones after it. With stdin it runs as it is.
func TestBoatExecEndsTheScriptInTheBox(t *testing.T) {
	p, calls := stubBoat(t, sshStub)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, _ = p.Exec(ctx, &Box{ID: "b1"}, "true", nil, nil)
	_, _ = p.Exec(ctx, &Box{ID: "b1"}, "true", strings.NewReader("x"), nil)
	if got := readCalls(t, calls); len(got) != 2 || !strings.Contains(got[0], "timeout -k 1 6") || strings.Contains(got[1], "timeout") {
		t.Errorf("calls: %q", got)
	}
}

func TestBoatListFiltersPrefix(t *testing.T) {
	p, _ := stubBoat(t, `echo '{"sandboxes":[{"id":"a","name":"taskwing-1","state":"running"},{"id":"b","name":"other","state":"running"},{"id":"c","name":"taskwing-2","state":"stopped"}]}'`)
	got, err := p.List(context.Background(), "taskwing-")
	if err != nil {
		t.Fatal(err)
	}
	want := []Box{{ID: "a", Name: "taskwing-1 (running)"}, {ID: "c", Name: "taskwing-2 (stopped)"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestBoatRunErrorHasNoDanglingColon(t *testing.T) {
	p, _ := stubBoat(t, "exit 2")
	err := p.Destroy(context.Background(), &Box{ID: "x"})
	if err == nil || strings.HasSuffix(err.Error(), ": ") || strings.HasSuffix(err.Error(), ":") {
		t.Fatalf("got %q", err)
	}
}

func TestFirstLineUTF8(t *testing.T) {
	long := strings.Repeat("a", 199) + "é" + "tail" // é straddles byte 200
	got := firstLine(long)
	if !utf8.ValidString(got) || got != strings.Repeat("a", 199) {
		t.Fatalf("got %q", got)
	}
	if got := firstLine("  one\ntwo"); got != "one" {
		t.Fatalf("got %q", got)
	}
	if got := detail("  \n"); got != "" {
		t.Fatalf("detail of blank = %q", got)
	}
}

func TestAgentEnvDropsCredentials(t *testing.T) {
	for _, tc := range []struct {
		kv   string
		keep bool
	}{
		{"PATH=/bin", true},
		{"HOME=/home/u", true},
		{"ANTHROPIC_API_KEY=k", true},
		{"CLAUDE_CODE_OAUTH_TOKEN=t", true},
		{"GH_TOKEN=t", false},
		{"GITHUB_TOKEN=t", false},
		{"GH_ENTERPRISE_TOKEN=t", false},
		{"GITHUB_ENTERPRISE_TOKEN=t", false},
		{"SSH_AUTH_SOCK=/tmp/agent", false},
		{"AWS_ACCESS_KEY_ID=a", false},
		{"AWS_SECRET_ACCESS_KEY=s", false},
		{"AWS_SESSION_TOKEN=s", false},
		{"AWS_REGION=eu-west-1", true},
		{"NPM_TOKEN=t", false},
		{"MY_CLIENT_SECRET=s", false},
		{"secret_thing=s", false},
		{"TOKENIZER=x", true},
	} {
		got := agentEnv([]string{tc.kv})
		if kept := len(got) == 1; kept != tc.keep {
			t.Errorf("%s: kept=%v, want %v", tc.kv, kept, tc.keep)
		}
	}
}

// boat prompt exited after answering and boat conversations keeps failing:
// the agent must finish with its answer instead of waiting for the run timeout.
func TestBoatAgentFinishesWhenChecksFail(t *testing.T) {
	p, _ := stubBoat(t, `case $cmd in
prompt) echo '{"event":"start","data":{"conversationId":"cv1"}}'
        echo '{"event":"chat","data":{"type":"response","data":{"content":"Done.\nPROOF: ok"}}}' ;;
*) exit 1 ;;
esac`)
	p.Poll = 20 * time.Millisecond
	a, err := p.StartAgent(context.Background(), &Box{ID: "b1"}, "claude", "", "", "go", filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for a.Status().Running {
		if time.Now().After(deadline) {
			a.Stop()
			t.Fatal("agent never finished")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st := a.Status(); st.Failed || !strings.Contains(st.Final, "PROOF: ok") {
		t.Fatalf("got %+v", st)
	}
}

// A spent quota or an expired login comes as an answer. The agent must fail at
// once with that reason: not hold its box until the run's timeout, nor count as
// one that finished without changing anything.
func TestBoatAgentFailedTurnNamesTheReason(t *testing.T) {
	for want, events := range map[string]string{
		"429": `        echo '{"event":"chat","data":{"type":"response","data":{"content":"Error 429 RESOURCE_EXHAUSTED: quota exceeded"}}}'
        sleep 30`,
		"session has expired": `        echo '{"event":"chat","final":true,"data":{"type":"response","data":{"content":"Your Claude subscription session has expired. Please re-authenticate."}}}'
        echo '{"event":"done","data":{"done":true,"status":"failed"}}'
        echo '{"event":"error","error":"prompt failed"}'; exit 1`,
		"exceeded your current quota": `        echo '{"event":"chat","data":{"type":"response","data":{"content":"Reading the repository."}}}'
        echo '{"event":"done","data":{"done":true,"status":"failed"}}'
        sleep 0.17
        echo '{"event":"error","error":"prompt failed: Error 429, Message: You exceeded your current quota"}'; exit 1`,
	} {
		t.Run(want, func(t *testing.T) {
			p, _ := stubBoat(t, `case $cmd in
prompt) echo '{"event":"queued","data":{"conversationId":"cv1"}}'
`+events+` ;;
conversations) echo '{"event":"conversation","data":{"id":"cv1","running":false}}' ;;
esac`)
			p.Poll = 200 * time.Millisecond // longer than the pause before the error event
			a, err := p.StartAgent(context.Background(), &Box{ID: "b1"}, "claude", "", "", "go", filepath.Join(t.TempDir(), "log"))
			if err != nil {
				t.Fatal(err)
			}
			defer a.Stop()
			for deadline := time.Now().Add(5 * time.Second); a.Status().Running; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the agent still runs after its turn failed")
				}
			}
			if st := a.Status(); !st.Failed || !strings.Contains(st.Err, want) {
				t.Fatalf("got %+v, want a failure that says %q", st, want)
			}
		})
	}
}

// Each agent reaches boat as --provider. Claude keeps its default model and
// effort; other agents get the dashboard's choice unless the run named one.
func TestBoatAgentProviderAndModel(t *testing.T) {
	for _, tc := range []struct {
		agent, model, effort string
		want, wantNot        []string
	}{
		{agent: "claude", want: []string{"--provider claude", "--model " + DefaultModel, "--reasoning-effort " + DefaultEffort}},
		{agent: "codex", want: []string{"--provider codex"}, wantNot: []string{"--model", "--reasoning-effort"}},
		{agent: "codex", model: "gpt-6.1-sol", effort: "high", want: []string{"--provider codex", "--model gpt-6.1-sol", "--reasoning-effort high"}},
	} {
		p, calls := stubBoat(t, `case $cmd in
prompt) echo '{"event":"start","data":{"conversationId":"cv1"}}'
        echo '{"event":"chat","data":{"type":"response","data":{"content":"Done."}}}' ;;
*) exit 1 ;;
esac`)
		p.Poll = 20 * time.Millisecond
		a, err := p.StartAgent(context.Background(), &Box{ID: "b1"}, tc.agent, tc.model, tc.effort, "go", filepath.Join(t.TempDir(), "log"))
		if err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(5 * time.Second); a.Status().Running && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
		}
		a.Stop()
		var prompt string
		for _, c := range readCalls(t, calls) {
			if strings.HasPrefix(c, "prompt ") {
				prompt = c
			}
		}
		for _, w := range tc.want {
			if !strings.Contains(prompt, w) {
				t.Errorf("agent %q: %q lacks %q", tc.agent, prompt, w)
			}
		}
		for _, w := range tc.wantNot {
			if strings.Contains(prompt, w) {
				t.Errorf("agent %q: %q has %q", tc.agent, prompt, w)
			}
		}
	}
}

// The secret scan exempts an agent's own login by AgentLogins: an agent
// without an entry would have its login reported as a leak in every box.
func TestEveryAgentHasLogins(t *testing.T) {
	for _, a := range Agents {
		if len(AgentLogins[a]) == 0 {
			t.Errorf("agent %q has no AgentLogins entry", a)
		}
	}
	if len(AgentLogins) != len(Agents) {
		t.Errorf("AgentLogins has %d agents, Agents %d", len(AgentLogins), len(Agents))
	}
}
