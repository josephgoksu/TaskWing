package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
