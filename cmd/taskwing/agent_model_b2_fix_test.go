package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
