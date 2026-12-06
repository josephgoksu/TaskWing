package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// RepoConfig holds optional per-repository settings loaded from .taskwing.yaml
// (or .taskwing.yml) at the trusted host commit r.base. It is never read from
// worker output (PRINCIPLES.md #5).
type RepoConfig struct {
	Prepare     string // shell command run inside worker & exam boxes after upload (e.g. "make gen")
	BoatBase    string
	BoatEnv     string
	DockerImage string
	Routes      string
}

// ReadRepoConfig loads optional .taskwing.yaml or .taskwing.yml from dir.
// Uses a minimal zero-dependency line parser supporting plain "key: value"
// entries, quoted values, and # comments.
func ReadRepoConfig(dir string) RepoConfig {
	var data []byte
	for _, name := range []string{".taskwing.yaml", ".taskwing.yml"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			data = b
			break
		}
	}
	if len(data) == 0 {
		return RepoConfig{}
	}
	var cfg RepoConfig
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = stripYAMLQuotes(strings.TrimSpace(v))
		switch k {
		case "prepare", "prepare_cmd":
			cfg.Prepare = v
		case "boat_base", "boat-base":
			cfg.BoatBase = v
		case "boat_env", "boat-env":
			cfg.BoatEnv = v
		case "docker_image", "docker-image":
			cfg.DockerImage = v
		case "routes", "route":
			cfg.Routes = v
		}
	}
	return cfg
}

func stripYAMLQuotes(v string) string {
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		return v[1 : len(v)-1]
	}
	if i := strings.Index(v, " #"); i >= 0 {
		v = strings.TrimSpace(v[:i])
	}
	return v
}

// prepareBox runs the trusted repository prepare command (from --prepare,
// TASKWING_PREPARE, or .taskwing.yaml) inside b right after upload so
// gitignored generated code (OpenAPI gen, Prisma, deps) exists before agents
// or the hidden exam run.
func (r *runner) prepareBox(ctx context.Context, b *box.Box) error {
	cmd := strings.TrimSpace(r.prepareCmd)
	if cmd == "" {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	script := fmt.Sprintf("set -e\ncd \"$TW_REPO\" || exit 3\n(\n%s\n) </dev/null\n", cmd)
	var out strings.Builder
	rc, err := r.o.Provider.Exec(pctx, b, script, nil, &out)
	if err != nil {
		return fmt.Errorf("prepare command failed: %w", err)
	}
	if rc != 0 {
		return fmt.Errorf("prepare command exited %d: %s", rc, lastLines(out.String(), 5))
	}
	r.ev.log("box.prepared", map[string]any{"box": b.ID})
	return nil
}
