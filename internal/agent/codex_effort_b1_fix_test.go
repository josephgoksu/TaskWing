package agent

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

func TestCommandForCodexEffort(t *testing.T) {
	cases := []struct {
		name string
		spec LaunchSpec
		want string
	}{
		{
			name: "no model or effort",
			spec: LaunchSpec{Agent: "codex"},
			want: "codex exec --dangerously-bypass-approvals-and-sandbox -",
		},
		{
			name: "model only",
			spec: LaunchSpec{Agent: "codex", Model: "gpt-5.3-codex"},
			want: "codex exec --dangerously-bypass-approvals-and-sandbox -m 'gpt-5.3-codex' -",
		},
		{
			name: "effort only low",
			spec: LaunchSpec{Agent: "codex", Effort: "low"},
			want: "codex exec --dangerously-bypass-approvals-and-sandbox -c 'model_reasoning_effort=low' -",
		},
		{
			name: "effort only medium",
			spec: LaunchSpec{Agent: "codex", Effort: "medium"},
			want: "codex exec --dangerously-bypass-approvals-and-sandbox -c 'model_reasoning_effort=medium' -",
		},
		{
			name: "effort only high",
			spec: LaunchSpec{Agent: "codex", Effort: "high"},
			want: "codex exec --dangerously-bypass-approvals-and-sandbox -c 'model_reasoning_effort=high' -",
		},
		{
			name: "effort only xhigh",
			spec: LaunchSpec{Agent: "codex", Effort: "xhigh"},
			want: "codex exec --dangerously-bypass-approvals-and-sandbox -c 'model_reasoning_effort=xhigh' -",
		},
		{
			name: "model and effort",
			spec: LaunchSpec{Agent: "codex", Model: "gpt-5.3-codex", Effort: "high"},
			want: "codex exec --dangerously-bypass-approvals-and-sandbox -m 'gpt-5.3-codex' -c 'model_reasoning_effort=high' -",
		},
		{
			name: "trimmed effort",
			spec: LaunchSpec{Agent: "codex", Model: "gpt-5.3-codex", Effort: "  high  "},
			want: "codex exec --dangerously-bypass-approvals-and-sandbox -m 'gpt-5.3-codex' -c 'model_reasoning_effort=high' -",
		},
		{
			name: "whitespace effort omitted",
			spec: LaunchSpec{Agent: "codex", Model: "gpt-5.3-codex", Effort: "   "},
			want: "codex exec --dangerously-bypass-approvals-and-sandbox -m 'gpt-5.3-codex' -",
		},
		{
			name: "effort is shell quoted",
			spec: LaunchSpec{Agent: "codex", Effort: "high'$(echo bad)"},
			want: "codex exec --dangerously-bypass-approvals-and-sandbox -c 'model_reasoning_effort=high'\\''$(echo bad)' -",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CommandFor(tc.spec)
			if got != tc.want {
				t.Errorf("CommandFor(%+v) = %q, want %q", tc.spec, got, tc.want)
			}
			if strings.Contains(got, "--effort") {
				t.Errorf("CommandFor(%+v) = %q, must not use unsupported --effort flag for codex", tc.spec, got)
			}
		})
	}
}

func TestStartCodexPassesEffortThroughExec(t *testing.T) {
	binDir := t.TempDir()
	fakeCodex := filepath.Join(binDir, "codex")
	script := "#!/bin/sh\nfor a in \"$@\"; do\n\tif [ \"$a\" = \"--effort\" ]; then\n\t\techo \"error: unexpected argument '--effort' found\" >&2\n\t\texit 2\n\tfi\n\tprintf 'ARG:%s\\n' \"$a\"\ndone\nprintf 'STDIN:%s\\n' \"$(cat)\"\n"
	if err := os.WriteFile(fakeCodex, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	pathEnv := binDir + string(os.PathListSeparator) + os.Getenv("PATH")

	cases := []struct {
		name     string
		model    string
		effort   string
		wantArgs []string
	}{
		{
			name:     "model and effort",
			model:    "gpt-5.3-codex",
			effort:   "high",
			wantArgs: []string{"exec", "--dangerously-bypass-approvals-and-sandbox", "-m", "gpt-5.3-codex", "-c", "model_reasoning_effort=high", "-"},
		},
		{
			name:     "effort without model",
			effort:   "low",
			wantArgs: []string{"exec", "--dangerously-bypass-approvals-and-sandbox", "-c", "model_reasoning_effort=low", "-"},
		},
		{
			name:     "no effort",
			model:    "gpt-5.3-codex",
			wantArgs: []string{"exec", "--dangerously-bypass-approvals-and-sandbox", "-m", "gpt-5.3-codex", "-"},
		},
		{
			name:     "quoted effort",
			effort:   "high'$(touch should-not-run)",
			wantArgs: []string{"exec", "--dangerously-bypass-approvals-and-sandbox", "-c", "model_reasoning_effort=high'$(touch should-not-run)", "-"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			prov := &box.Local{Root: dir}
			b, err := prov.Create(context.Background(), "codex-effort")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(b.RepoDir, 0o755); err != nil {
				t.Fatal(err)
			}
			a, err := Start(context.Background(), prov, b, LaunchSpec{
				Agent:   "codex",
				Model:   tc.model,
				Effort:  tc.effort,
				Prompt:  "do the work",
				LogPath: filepath.Join(dir, "agent.log"),
				Env:     map[string]string{"PATH": pathEnv},
			})
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for a.Status().Running && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			st := a.Status()
			if st.Running {
				t.Fatal("agent did not finish in time")
			}
			if st.Failed {
				t.Fatalf("agent failed: %s\nlog:\n%s", st.Err, st.Final)
			}
			var gotArgs []string
			var gotStdin string
			for _, line := range strings.Split(st.Final, "\n") {
				if arg, ok := strings.CutPrefix(line, "ARG:"); ok {
					gotArgs = append(gotArgs, arg)
				} else if in, ok := strings.CutPrefix(line, "STDIN:"); ok {
					gotStdin = in
				}
			}
			if !slices.Equal(gotArgs, tc.wantArgs) {
				t.Errorf("codex args = %q, want %q", gotArgs, tc.wantArgs)
			}
			if gotStdin != "do the work" {
				t.Errorf("codex stdin = %q, want %q", gotStdin, "do the work")
			}
		})
	}
}
