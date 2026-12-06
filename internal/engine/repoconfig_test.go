package engine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadRepoConfig(t *testing.T) {
	dir := t.TempDir()
	// Empty dir returns zero config.
	if cfg := ReadRepoConfig(dir); cfg.Prepare != "" {
		t.Fatalf("unexpected cfg in empty dir: %+v", cfg)
	}
	yaml := `
# Repo settings for TaskWing
prepare: "make gen && bun install --frozen-lockfile"
boat_base: bx_abc123 # pinned base
boat-env: tw-agents
routes: '2xclaude:opus-5-5,2xantigravity:gemini-4-neon:high'
`
	if err := os.WriteFile(filepath.Join(dir, ".taskwing.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := ReadRepoConfig(dir)
	if cfg.Prepare != "make gen && bun install --frozen-lockfile" {
		t.Errorf("Prepare = %q", cfg.Prepare)
	}
	if cfg.BoatBase != "bx_abc123" {
		t.Errorf("BoatBase = %q", cfg.BoatBase)
	}
	if cfg.BoatEnv != "tw-agents" {
		t.Errorf("BoatEnv = %q", cfg.BoatEnv)
	}
	if cfg.Routes != "2xclaude:opus-5-5,2xantigravity:gemini-4-neon:high" {
		t.Errorf("Routes = %q", cfg.Routes)
	}
}
