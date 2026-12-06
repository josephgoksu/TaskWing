package main

import (
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseAnywhere(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		words []string
		yes   bool
		err   string
	}{
		{args: []string{"add", "retries", "--yes"}, words: []string{"add", "retries"}, yes: true},
		{args: []string{"--yes", "add", "retries"}, words: []string{"add", "retries"}, yes: true},
		{args: []string{"add", "--", "--yes", "-1"}, words: []string{"add", "--yes", "-1"}},
		{args: []string{"add", "--bogus"}, err: "unknown flag"},
	} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		yes := fs.Bool("yes", false, "")
		words, err := parseAnywhere(fs, tc.args)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%v: err = %v, want %q", tc.args, err, tc.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(words, tc.words) || *yes != tc.yes {
			t.Errorf("%v: got %v yes=%v err=%v, want %v yes=%v", tc.args, words, *yes, err, tc.words, tc.yes)
		}
	}
}

func TestExitCodes(t *testing.T) {
	t.Setenv("TASKWING_HOME", t.TempDir())
	devnull, _ := os.Open(os.DevNull)
	defer devnull.Close()
	for _, tc := range []struct {
		args []string
		want int
	}{
		{nil, exitUsage},
		{[]string{"bogus"}, exitUsage},
		{[]string{"help"}, 0},
		{[]string{"run", "--help"}, 0},
		{[]string{"run", "--bogus", "x"}, exitUsage},
		{[]string{"run"}, exitUsage},
		{[]string{"run", "x", "--provider", "nope"}, exitUsage},
		{[]string{"engine"}, exitError},
		{[]string{"version"}, 0},
	} {
		stdout, stderr := os.Stdout, os.Stderr
		os.Stdout, os.Stderr = devnull, devnull
		got := run(tc.args)
		os.Stdout, os.Stderr = stdout, stderr
		if got != tc.want {
			t.Errorf("taskwing %v exited %d, want %d", tc.args, got, tc.want)
		}
	}
}

func TestBuildProvider(t *testing.T) {
	// The shell's own agent settings must not decide the result.
	t.Setenv("TASKWING_AGENT", "")
	t.Setenv("TASKWING_LOCAL_AGENT", "")
	for name, want := range map[string]string{"boat": "boat", "local": "local"} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		pf := addProviderFlags(fs)
		*pf.provider = name
		p, err := pf.build()
		if err != nil || p.Name() != want {
			t.Errorf("%s: got %v, %v", name, p, err)
		}
	}
	for _, tc := range []struct{ provider, agent, err string }{
		{"boat", " Codex ", ""},
		{"boat", "codx", "unknown agent"},
		{"local", "codex", "runs only in boat"},
	} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		pf := addProviderFlags(fs)
		*pf.provider, *pf.agent = tc.provider, tc.agent
		_, err := pf.build()
		if (tc.err == "" && err != nil) || (tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err))) {
			t.Errorf("%s --agent %q: err = %v, want %q", tc.provider, tc.agent, err, tc.err)
		}
	}
}

func TestHomeAndConfigFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TASKWING_HOME", dir)
	if home() != dir {
		t.Fatalf("home() = %s, want %s", home(), dir)
	}
	devnull, _ := os.Open(os.DevNull)
	defer devnull.Close()
	stdout := os.Stdout
	os.Stdout = devnull
	err := cmdConfig([]string{"boat-base", " bx_123 "})
	os.Stdout = stdout
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil || !strings.Contains(string(b), `"boat_base": "bx_123"`) {
		t.Fatalf("config.json = %s, %v", b, err)
	}
	if st, _ := os.Stat(filepath.Join(dir, "config.json")); st.Mode().Perm() != 0o600 {
		t.Errorf("config.json mode = %v, want 0600", st.Mode().Perm())
	}
}

func TestDockerProviderAndNewFlags(t *testing.T) {
	t.Setenv("TASKWING_HOME", t.TempDir())
	t.Setenv("TASKWING_AGENT", "")
	t.Setenv("TASKWING_DOCKER_IMAGE", "golang:1.24")
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	pf := addProviderFlags(fs)
	*pf.provider = "docker"
	*pf.agent = "opencode"
	p, err := pf.build()
	if err != nil || p.Name() != "docker" || !p.Sandboxed() {
		t.Fatalf("docker provider = %v, err=%v", p, err)
	}
	*pf.route = "low=opencode:qwen/qwen3-coder,high=claude:opus-5-5"
	rt, err := pf.router()
	if err != nil || !rt.Configured() {
		t.Fatalf("router = %+v, err=%v", rt, err)
	}
	if got := withClaudeModel(defaultLead, "sonnet"); !strings.Contains(got, "--model 'sonnet'") {
		t.Fatalf("withClaudeModel = %q", got)
	}
	if got := withClaudeModel("my-custom-lead", "sonnet"); got != "my-custom-lead" {
		t.Fatalf("withClaudeModel touched non-claude command: %q", got)
	}
}

func TestSetupDockerDryRun(t *testing.T) {
	devnull, _ := os.Open(os.DevNull)
	defer devnull.Close()
	stdout := os.Stdout
	os.Stdout = devnull
	err := cmdSetup([]string{"--provider", "docker", "--agent", "codex", "--dry-run"})
	os.Stdout = stdout
	if err != nil {
		t.Fatalf("cmdSetup --dry-run failed: %v", err)
	}
}

func TestDetectPrepareHintAndInitAlias(t *testing.T) {
	dir := t.TempDir()
	if got := detectPrepareHint(dir); got != "" {
		t.Fatalf("empty dir hint = %q, want empty", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "buf.gen.yaml"), []byte("version: v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := detectPrepareHint(dir); got != "buf.gen.yaml" {
		t.Fatalf("buf dir hint = %q, want buf.gen.yaml", got)
	}
	if got := suggestedPrepareCmd("buf.gen.yaml"); got != "buf generate" {
		t.Fatalf("suggestedPrepareCmd = %q, want buf generate", got)
	}
	devnull, _ := os.Open(os.DevNull)
	defer devnull.Close()
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = devnull, devnull
	rc := run([]string{"init", "--provider", "docker", "--dry-run"})
	os.Stdout, os.Stderr = stdout, stderr
	if rc != 0 {
		t.Fatalf("taskwing init --provider docker --dry-run exited %d, want 0", rc)
	}
}

func TestFindShadowBinaries(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	dirC := t.TempDir()

	self := filepath.Join(dirA, "taskwing")
	stale := filepath.Join(dirB, "taskwing")
	if err := os.WriteFile(self, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Symlink in dirC pointing to self must NOT be flagged as a duplicate.
	if err := os.Symlink(self, filepath.Join(dirC, "taskwing")); err != nil {
		t.Fatal(err)
	}
	pathEnv := strings.Join([]string{dirA, dirB, dirC}, string(os.PathListSeparator))
	got := findShadowBinaries(self, pathEnv)
	if !reflect.DeepEqual(got, []string{stale}) {
		t.Fatalf("findShadowBinaries = %v, want [%s]", got, stale)
	}
}
