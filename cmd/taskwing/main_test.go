package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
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
	clean(t)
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
		{[]string{"engine"}, exitUsage},
		{[]string{"approve", "tw-1"}, exitError},
		{[]string{"config", "provider", "moon"}, exitUsage},
		{[]string{"config", "agent", "codx"}, exitUsage},
		{[]string{"config", "routes", "low="}, exitUsage},
		{[]string{"config", "colour", "red"}, exitUsage},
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

// clean gives the test a TaskWing home of its own, without the shell's settings.
func clean(t *testing.T) string {
	t.Helper()
	for _, s := range settings {
		t.Setenv("TASKWING_"+strings.ToUpper(strings.ReplaceAll(s.key, "-", "_")), "")
	}
	for _, name := range []string{"LOCAL_AGENT", "LEAD_CMD", "EXAM_CMD", "HUNT_CMD", "JOIN_CMD", "PREPARE"} {
		t.Setenv("TASKWING_"+name, "")
	}
	dir := t.TempDir()
	t.Setenv("TASKWING_HOME", dir)
	return dir
}

func flags(t *testing.T, cmd string, args ...string) *runFlags {
	t.Helper()
	f := newRunFlags(cmd)
	if _, err := parseAnywhere(f.FlagSet, args); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestOptions(t *testing.T) {
	clean(t)
	o, err := flags(t, "run", "x", "--provider", "docker", "--agent", " OpenCode ", "--route", "high=claude", "--fast").options(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d, ok := o.Provider.(*box.Docker)
	if !ok || !strings.Contains(d.Dockerfile, "claude-code") || !strings.Contains(d.Dockerfile, "opencode.ai") {
		t.Errorf("the image lacks an agent the run uses: %+v", o.Provider)
	}
	if o.Agent != "opencode" || o.MaxCards != 4 || o.MaxRepairs != 1 || !o.ResolveConflicts || !strings.HasSuffix(o.LeadCmd, "--model 'sonnet'") {
		t.Errorf("options = %+v", o)
	}
	// The session that reads untrusted work on this machine has no shell, also
	// when the user's own exam command has one.
	t.Setenv("TASKWING_EXAM_CMD", "my-exam --bash")
	if o, _ := flags(t, "run", "--provider", "local").options(t.TempDir()); !strings.Contains(o.JoinCmd, `--disallowedTools "Bash"`) || o.HuntCmd != "my-exam --bash" {
		t.Errorf("join session = %s, hunt = %s", o.JoinCmd, o.HuntCmd)
	}
	for args, want := range map[string]string{
		"--provider boat --agent codx":   "unknown agent",
		"--provider moon":                "unknown provider",
		"--provider boat --route low=no": "unknown agent",
	} {
		if _, err := flags(t, "run", strings.Fields(args)...).options(t.TempDir()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", args, err, want)
		}
	}
	// --agent on the command line wins over routes saved some other day.
	t.Setenv("TASKWING_ROUTES", "2xcodex")
	for args, want := range map[string]string{"": "codex", "--agent opencode": "opencode"} {
		o, err := flags(t, "run", append(strings.Fields(args), "--provider", "boat")...).options(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if got := o.Router.Agents(o.Agent); !reflect.DeepEqual(got, []string{want}) {
			t.Errorf("%q with saved routes runs %v, want %s", args, got, want)
		}
	}
	t.Setenv("TASKWING_ROUTES", "")
	// An image of the user's own is used as it is; one that alpha.9's setup
	// built for some other repository is not.
	for image, own := range map[string]bool{"me/dev:1": true, "taskwing-base:other-claude": false} {
		o, err := flags(t, "run", "--provider", "docker", "--docker-image", image).options(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if d := o.Provider.(*box.Docker); (d.Image == image && d.Dockerfile == "") != own {
			t.Errorf("--docker-image %s runs %s", image, d.Image)
		}
	}
}

// The sandbox is picked by what the agents can run in, not by what is there.
func TestPickedSandboxFitsTheAgent(t *testing.T) {
	clean(t)
	ok := filepath.Join(t.TempDir(), "ok")
	if err := os.WriteFile(ok, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"TASKWING_BOAT_BIN": ok, "TASKWING_DOCKER_BIN": ok, "TASKWING_BOAT_BASE": "bx_1", "GEMINI_API_KEY": "k"} {
		t.Setenv(k, v)
	}
	for agent, want := range map[string]string{"gemini": "docker", "kimi": "boat"} {
		o, err := flags(t, "run", "--agent", agent).options(t.TempDir())
		if err != nil || o.Provider.Name() != want {
			t.Errorf("%s runs in %v, %v, want %s", agent, o.Provider, err, want)
		}
	}
	t.Setenv("TASKWING_BOAT_BASE", "")
	if _, err := flags(t, "run", "--agent", "kimi").options(t.TempDir()); err == nil || !strings.Contains(err.Error(), "Pick one") {
		t.Errorf("kimi without boat: %v", err)
	}
}

// approve and resume need no flags: they repeat the run's own settings, and a
// flag given again wins.
func TestApproveRepeatsTheRunsSettings(t *testing.T) {
	home := clean(t)
	id := "tw-20261224-120000-abcd"
	planned := flags(t, "run", "task", "--provider", "local", "--no-pr", "--yes", "--plan-only", "--max-repairs", "3", "--model", "opus", "--route", "low=gemini")
	raw, _ := json.Marshal(map[string]any{"version": 2, "flags": planned.saved()})
	_ = os.MkdirAll(filepath.Join(home, "runs", id), 0o700)
	if err := os.WriteFile(filepath.Join(home, "runs", id, "run.meta.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	f := flags(t, "approve", id, "--model", "sonnet")
	if err := f.restore(id); err != nil {
		t.Fatal(err)
	}
	o, err := f.options(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if o.Provider.Name() != "local" || !o.NoPR || o.MaxRepairs != 3 || o.Model != "sonnet" {
		t.Errorf("approve runs with %+v", o)
	}
	// Another agent means that agent everywhere, not where the old routes send it.
	f = flags(t, "approve", id, "--agent", "codex")
	if err := f.restore(id); err != nil {
		t.Fatal(err)
	}
	if o, err := f.options(t.TempDir()); err != nil || !reflect.DeepEqual(o.Router.Agents(o.Agent), []string{"codex"}) {
		t.Errorf("approve --agent codex runs %v, %v", o.Router.Agents(o.Agent), err)
	}
	if o.Yes || o.PlanOnly {
		t.Error("the answers to the first run's questions were repeated")
	}
}

// A flag nobody can find does not exist.
func TestEveryFlagIsDocumented(t *testing.T) {
	clean(t)
	for _, cmd := range []string{"run", "hunt", "approve", "resume"} {
		newRunFlags(cmd).VisitAll(func(x *flag.Flag) {
			if !strings.Contains(runUsage, "--"+x.Name+" ") {
				t.Errorf("taskwing run -h does not list --%s", x.Name)
			}
		})
	}
}

func TestHomeAndConfigFile(t *testing.T) {
	dir := clean(t)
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

func TestSetupDryRunAndHints(t *testing.T) {
	home := clean(t)
	devnull, _ := os.Open(os.DevNull)
	defer devnull.Close()
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = devnull, devnull
	docker := run([]string{"init", "--provider", "docker", "--agent", "codex", "--dry-run"})
	boat := run([]string{"setup", "--provider", "boat", "--dry-run"})
	for _, args := range []string{"--provider docker --agent kimi", "--provider boat --agent gemini", "--provider local"} {
		if got := run(append([]string{"setup", "--dry-run"}, strings.Fields(args)...)); got != exitUsage {
			t.Errorf("setup %s exited %d", args, got)
		}
	}
	os.Stdout, os.Stderr = stdout, stderr
	if docker != 0 || boat != 0 {
		t.Errorf("exit codes: docker %d, boat %d", docker, boat)
	}
	if left, _ := os.ReadDir(home); len(left) != 0 {
		t.Errorf("a dry run saved %v", left)
	}

	dir := t.TempDir()
	if f, _ := prepareHint(dir); f != "" {
		t.Errorf("empty folder hints at %s", f)
	}
	_ = os.WriteFile(filepath.Join(dir, "buf.gen.yaml"), nil, 0o644)
	if f, cmd := prepareHint(dir); f != "buf.gen.yaml" || cmd != "buf generate" {
		t.Errorf("hint = %q %q", f, cmd)
	}
	_ = os.WriteFile(filepath.Join(dir, ".taskwing.yaml"), nil, 0o644)
	if f, _ := prepareHint(dir); f != "" {
		t.Error("a hint although .taskwing.yaml is there")
	}
}

func TestWithHostModel(t *testing.T) {
	for cmd, want := range map[string]string{
		"claude -p":               "claude -p --model 'sonnet'",
		"claude -p --model x":     "claude -p --model x",
		"codex exec --sandbox ro": "codex exec --sandbox ro --model 'sonnet'",
		"agy -p --no-server":      "agy -p --no-server --model 'sonnet'",
		"my-lead":                 "my-lead",
	} {
		if got := withHostModel(cmd, "sonnet"); got != want {
			t.Errorf("%s -> %s, want %s", cmd, got, want)
		}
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

// A damaged config.json is reported and never overwritten.
func TestDamagedConfigIsKept(t *testing.T) {
	dir := clean(t)
	path := filepath.Join(dir, "config.json")
	damaged := []byte(`{"provider": "docker", "agent": "codex",}`)
	if err := os.WriteFile(path, damaged, 0o600); err != nil {
		t.Fatal(err)
	}
	var syntax *json.SyntaxError
	parseErr := json.Unmarshal(damaged, &map[string]string{}).Error()
	check := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), configPath()) || !strings.Contains(err.Error(), parseErr) || !errors.As(err, &syntax) {
			t.Errorf("%s: %v", what, err)
		}
		if _, ok := err.(errUsage); ok {
			t.Errorf("%s: a usage error", what)
		}
		if b, _ := os.ReadFile(path); !bytes.Equal(b, damaged) {
			t.Errorf("%s changed config.json to %s", what, b)
		}
	}

	bin := t.TempDir()
	called := filepath.Join(bin, "called")
	script := filepath.Join(bin, "tool")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+called+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TASKWING_BOAT_BIN", script)
	t.Setenv("TASKWING_DOCKER_BIN", script)
	t.Setenv("OPENAI_API_KEY", "k")

	devnull, _ := os.Open(os.DevNull)
	defer devnull.Close()
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = devnull, devnull
	check("saveConfig", saveConfig("model", "x"))
	check("config", cmdConfig([]string{"model", "x"}))
	check("setup --dry-run", cmdSetup([]string{"--provider", "docker", "--dry-run"}))
	check("setup docker", cmdSetup([]string{"--provider", "docker", "--agent", "codex"}))
	check("setup boat", cmdSetup([]string{"--provider", "boat"}))
	check("setup", cmdSetup(nil))
	code := run([]string{"config", "model", "x"})
	usage := run([]string{"config", "colour", "red"})
	c := readConfig()
	os.Stdout, os.Stderr = stdout, stderr
	if code != 1 || usage != exitUsage {
		t.Errorf("exit codes: %d and %d", code, usage)
	}
	if len(c) != 0 {
		t.Errorf("readConfig = %v", c)
	}
	if _, err := os.Stat(called); err == nil {
		t.Error("setup ran boat or docker with a damaged config.json")
	}
	if b, _ := os.ReadFile(path); !bytes.Equal(b, damaged) {
		t.Errorf("config.json is now %s", b)
	}

	for _, bad := range []string{"", `{"model": 3}`, `["a"]`} {
		_ = os.WriteFile(path, []byte(bad), 0o600)
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("loadConfig of %q: %v", bad, err)
		}
		if err := saveConfig("model", "x"); err == nil {
			t.Errorf("saved over %q", bad)
		}
		if b, _ := os.ReadFile(path); string(b) != bad {
			t.Errorf("%q became %s", bad, b)
		}
	}
}

func TestSaveKeepsOtherSettings(t *testing.T) {
	dir := clean(t)
	path := filepath.Join(dir, "config.json")
	if c, err := loadConfig(); err != nil || c == nil || len(c) != 0 {
		t.Fatalf("missing file: %v, %v", c, err)
	}
	_ = os.WriteFile(path, []byte(`{"provider": "docker", "agent": "codex"}`), 0o600)
	if err := saveConfig("model", "x"); err != nil {
		t.Fatal(err)
	}
	if err := saveConfig("agent", ""); err != nil {
		t.Fatal(err)
	}
	if c, err := loadConfig(); err != nil || !reflect.DeepEqual(c, config{"provider": "docker", "model": "x"}) {
		t.Errorf("config = %v, %v", c, err)
	}
	_ = os.WriteFile(path, []byte("null"), 0o600)
	if c, err := loadConfig(); err != nil || c == nil {
		t.Errorf("null: %v, %v", c, err)
	}
	if err := saveConfig("model", "y"); err != nil {
		t.Fatal(err)
	}
	if c, _ := loadConfig(); !reflect.DeepEqual(c, config{"model": "y"}) {
		t.Errorf("after null: %v", c)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", st.Mode().Perm())
	}
}

func TestPrepareHintSeesBothFileNames(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "buf.gen.yaml"), nil, 0o644)
	if f, cmd := prepareHint(dir); f != "buf.gen.yaml" || cmd != "buf generate" {
		t.Errorf("hint = %q %q", f, cmd)
	}
	_ = os.WriteFile(filepath.Join(dir, ".taskwing.yml"), nil, 0o644)
	if f, cmd := prepareHint(dir); f != "" || cmd != "" {
		t.Errorf("a hint although .taskwing.yml is there: %q %q", f, cmd)
	}
}

// --no-review is saved with the run, approve and resume repeat it, and
// --no-review=false given again wins.
func TestApproveAndResumeRepeatNoReview(t *testing.T) {
	home := clean(t)
	id := "tw-20261225-120000-abcd"
	planned := flags(t, "run", "task", "--provider", "local", "--no-pr", "--no-review", "--plan-only")
	if planned.saved()["no-review"] != "true" {
		t.Fatalf("saved flags: %v", planned.saved())
	}
	if o, err := planned.options(t.TempDir()); err != nil || !o.NoReview {
		t.Fatalf("run --no-review: %+v, %v", o.NoReview, err)
	}
	raw, _ := json.Marshal(map[string]any{"version": 2, "flags": planned.saved()})
	_ = os.MkdirAll(filepath.Join(home, "runs", id), 0o700)
	if err := os.WriteFile(filepath.Join(home, "runs", id, "run.meta.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"approve", "resume"} {
		for args, want := range map[string]bool{"": true, "--no-review=false": false} {
			f := flags(t, cmd, append([]string{id}, strings.Fields(args)...)...)
			if err := f.restore(id); err != nil {
				t.Fatal(err)
			}
			o, err := f.options(t.TempDir())
			if err != nil || o.NoReview != want {
				t.Errorf("%s %s: NoReview = %v, %v; want %v", cmd, args, o.NoReview, err, want)
			}
		}
	}
	if o, err := flags(t, "run", "task", "--provider", "local").options(t.TempDir()); err != nil || o.NoReview {
		t.Errorf("the review is off by default: %v, %v", o.NoReview, err)
	}
}

// A model saved for one agent is not handed to another agent picked with
// --agent; it still applies to the agent it was saved for.
func TestAgentDropsAnotherAgentsSavedModel(t *testing.T) {
	clean(t)
	// Saved in the config, for the default agent.
	t.Setenv("TASKWING_MODEL", "opus")
	for args, want := range map[string]string{
		"":                            "opus",
		"--agent claude":              "opus",
		"--agent codex":               "",
		"--agent codex --model gpt-5": "gpt-5",
	} {
		f := flags(t, "run", append(strings.Fields(args), "--provider", "local")...)
		o, err := f.options(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if o.Model != want || o.Flags["model"] != want {
			t.Errorf("config model opus, %q: model %q, saved %q, want %q", args, o.Model, o.Flags["model"], want)
		}
	}
	// Saved for codex in the config: kept for codex.
	t.Setenv("TASKWING_AGENT", "codex")
	t.Setenv("TASKWING_MODEL", "gpt-5")
	if o, err := flags(t, "run", "--agent", "codex", "--provider", "local").options(t.TempDir()); err != nil || o.Model != "gpt-5" {
		t.Errorf("codex model for codex: %q, %v", o.Model, err)
	}
	if o, err := flags(t, "run", "--agent", "claude", "--provider", "local").options(t.TempDir()); err != nil || o.Model != "" {
		t.Errorf("codex model for claude: %q, %v", o.Model, err)
	}
	t.Setenv("TASKWING_AGENT", "")
	t.Setenv("TASKWING_MODEL", "")
}

// A run that dropped the model saved for another agent keeps it dropped: a
// bare approve or resume must not take it from the config again.
func TestApproveKeepsWhatTheRunLeftAtItsDefault(t *testing.T) {
	home := clean(t)
	for k, v := range map[string]string{"agent": "claude", "model": "opus", "effort": "max", "routes": "low=gemini"} {
		if err := saveConfig(k, v); err != nil {
			t.Fatal(err)
		}
	}
	o, err := flags(t, "run", "task", "--agent", "codex", "--provider", "local").options(t.TempDir())
	if err != nil || o.Model != "" || o.Effort != "" {
		t.Fatalf("run: model %q, effort %q, %v", o.Model, o.Effort, err)
	}
	id := "tw-20261224-120000-b3b3"
	raw, _ := json.Marshal(map[string]any{"version": 2, "flags": o.Flags})
	_ = os.MkdirAll(filepath.Join(home, "runs", id), 0o700)
	if err := os.WriteFile(filepath.Join(home, "runs", id, "run.meta.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"approve", "resume"} {
		f := flags(t, cmd, id)
		if err := f.restore(id); err != nil {
			t.Fatal(err)
		}
		o, err := f.options(t.TempDir())
		if err != nil || o.Agent != "codex" || o.Model != "" || o.Effort != "" || len(o.Router.Agents(o.Agent)) != 1 {
			t.Errorf("%s: agent %q, model %q, effort %q, agents %v, %v", cmd, o.Agent, o.Model, o.Effort, o.Router.Agents(o.Agent), err)
		}
	}
	// TASKWING_AGENT picks another agent just as --agent does.
	_ = saveConfig("routes", "")
	t.Setenv("TASKWING_AGENT", "codex")
	if o, err := flags(t, "run", "--provider", "local").options(t.TempDir()); err != nil || o.Agent != "codex" || o.Model != "" || o.Effort != "" {
		t.Errorf("TASKWING_AGENT: agent %q, model %q, effort %q, %v", o.Agent, o.Model, o.Effort, err)
	}
	t.Setenv("TASKWING_MODEL", "gpt-5") // set next to it, so for codex
	if o, err := flags(t, "run", "--provider", "local").options(t.TempDir()); err != nil || o.Model != "gpt-5" {
		t.Errorf("TASKWING_MODEL next to TASKWING_AGENT: model %q, %v", o.Model, err)
	}
}

func TestApproveAgentDropsThePlansModel(t *testing.T) {
	home := clean(t)
	id := "tw-20261224-120000-b2b2"
	planned := flags(t, "run", "task", "--provider", "local", "--model", "opus")
	raw, _ := json.Marshal(map[string]any{"version": 2, "flags": planned.saved()})
	_ = os.MkdirAll(filepath.Join(home, "runs", id), 0o700)
	if err := os.WriteFile(filepath.Join(home, "runs", id, "run.meta.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]string{
		"":                            "opus",
		"--agent claude":              "opus",
		"--agent codex":               "",
		"--agent codex --model gpt-5": "gpt-5",
	} {
		f := flags(t, "approve", append([]string{id}, strings.Fields(args)...)...)
		if err := f.restore(id); err != nil {
			t.Fatal(err)
		}
		o, err := f.options(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if o.Model != want || o.Flags["model"] != want {
			t.Errorf("approve %q: model %q, saved %q, want %q", args, o.Model, o.Flags["model"], want)
		}
	}
}

// A setting the run left at its default stays so on approve and resume, even
// when taskwing config saves a value for it after the run started.
func TestRestoreKeepsDefaultsWhenConfigChangesLater(t *testing.T) {
	home := clean(t)
	o, err := flags(t, "run", "task", "--provider", "local", "--no-pr").options(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := "tw-20261224-120000-d0d0"
	raw, _ := json.Marshal(map[string]any{"version": 2, "flags": o.Flags})
	_ = os.MkdirAll(filepath.Join(home, "runs", id), 0o700)
	if err := os.WriteFile(filepath.Join(home, "runs", id, "run.meta.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	later := map[string]string{
		"exam-model":   "haiku",
		"lead-model":   "sonnet",
		"docker-image": "other-project:latest",
		"boat-env":     "env-x",
		"boat-base":    "base-x",
	}
	for k, v := range later {
		if err := saveConfig(k, v); err != nil {
			t.Fatal(err)
		}
	}
	for _, cmd := range []string{"approve", "resume"} {
		f := flags(t, cmd, id)
		if err := f.restore(id); err != nil {
			t.Fatal(err)
		}
		for k, v := range later {
			if got := f.str(k); got != "" {
				t.Errorf("%s: %s is %q from the later config (saved %q), want the run's default", cmd, k, got, v)
			}
		}
		o, err := f.options(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(o.ExamCmd, "haiku") || strings.Contains(o.LeadCmd, "sonnet") {
			t.Errorf("%s: exam %q, lead %q took the later config", cmd, o.ExamCmd, o.LeadCmd)
		}
		// A flag given again still wins.
		f = flags(t, cmd, id, "--exam-model", "opus")
		if err := f.restore(id); err != nil {
			t.Fatal(err)
		}
		if got := f.str("exam-model"); got != "opus" {
			t.Errorf("%s --exam-model opus: %q", cmd, got)
		}
	}
}

func TestNewCLIFlagsAndHardenedDefaults(t *testing.T) {
	clean(t)
	for name, cmd := range map[string]string{"lead": defaultLead, "exam": defaultExam, "join": defaultJoin} {
		if !strings.Contains(cmd, "--strict-mcp-config") {
			t.Errorf("default %s missing --strict-mcp-config: %s", name, cmd)
		}
	}
	if !strings.Contains(defaultLead, "taskwing validate-plan") {
		t.Errorf("defaultLead missing validate-plan allowlist: %s", defaultLead)
	}
	o, err := flags(t, "hunt", "--provider", "local", "--max-concurrent", "claude=2,agy=3", "--stall-timeout", "5m", "--lead-agent", "codex", "--hunt-variations", "3").options(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if o.MaxConcurrent["claude"] != 2 || o.MaxConcurrent["antigravity"] != 3 || o.StallTimeout.String() != "5m0s" || o.LeadAgent != "codex" || o.HuntVariations != 3 {
		t.Fatalf("unexpected options: %+v", o)
	}
	if !strings.HasPrefix(o.LeadCmd, "codex ") {
		t.Errorf("LeadCmd = %q, want codex prefix", o.LeadCmd)
	}
}
