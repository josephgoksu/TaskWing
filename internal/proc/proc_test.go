//go:build !windows

package proc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A pipe keeps bash's child alive; without the group kill, Run would block
// until sleep ends.
func TestGroupStopsTheWholeTree(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", "sleep 20 | cat")
	var out []byte
	cmd.Stdout = &sink{b: &out}
	Group(cmd)
	start := time.Now()
	_ = cmd.Run()
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("Run took %s after the timeout; the child kept the pipe open", took)
	}
}

func TestKillBeforeStart(t *testing.T) {
	if err := Kill(exec.Command("true")); err != nil {
		t.Fatal(err)
	}
}

func TestKillGroupSendsTermThenKill(t *testing.T) {
	orig := termGrace
	termGrace = 300 * time.Millisecond
	t.Cleanup(func() { termGrace = orig })

	t.Run("traps SIGTERM and exits cleanly", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "got_term")
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		cmd := exec.CommandContext(ctx, "bash", "-c", "trap 'echo ok > "+marker+"; exit 0' TERM; sleep 20 & wait")
		Group(cmd)
		_ = cmd.Run()
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("process never received SIGTERM before SIGKILL: %v", err)
		}
	})

	t.Run("ignores SIGTERM and gets SIGKILL after grace", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		cmd := exec.CommandContext(ctx, "bash", "-c", "trap '' TERM; while true; do sleep 1; done")
		Group(cmd)
		start := time.Now()
		_ = cmd.Run()
		if took := time.Since(start); took < 300*time.Millisecond || took > 3*time.Second {
			t.Fatalf("expected kill after ~300ms grace, took %s", took)
		}
	})
}

type sink struct{ b *[]byte }

func (s *sink) Write(p []byte) (int, error) { *s.b = append(*s.b, p...); return len(p), nil }
