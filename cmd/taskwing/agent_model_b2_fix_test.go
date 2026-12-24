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
