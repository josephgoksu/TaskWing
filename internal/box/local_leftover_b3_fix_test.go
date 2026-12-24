//go:build !windows

package box

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestLocalExecKillsBackgroundProcessesOnNormalExit(t *testing.T) {
	cases := []struct {
		name      string
		script    func(pidFile string) string
		wantRC    int
		wantOut   string
		needTools []string
	}{
		{
			name: "detached stdio",
			script: func(pidFile string) string {
				return "echo ok; sleep 60 </dev/null >/dev/null 2>&1 & echo $! > " + pidFile
			},
			wantRC:  0,
			wantOut: "ok\n",
		},
		{
			name: "inherited stdio",
			script: func(pidFile string) string {
				return "echo ready; sleep 60 & echo $! > " + pidFile
			},
			wantRC:  0,
			wantOut: "ready\n",
		},
		{
			name: "nonzero exit preserves code and kills child",
			script: func(pidFile string) string {
				return "sleep 60 </dev/null >/dev/null 2>&1 & echo $! > " + pidFile + "; exit 7"
			},
			wantRC: 7,
		},
		{
			name: "nohup background process",
			script: func(pidFile string) string {
				return "nohup sleep 60 </dev/null >/dev/null 2>&1 & echo $! > " + pidFile
			},
			wantRC:    0,
			needTools: []string{"nohup"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, bin := range tc.needTools {
				if _, err := exec.LookPath(bin); err != nil {
					t.Skipf("%s not installed", bin)
				}
			}

			dir := t.TempDir()
			l := &Local{Root: dir}
			b, err := l.Create(context.Background(), "bg")
			if err != nil {
				t.Fatal(err)
			}
			pidFile := filepath.Join(dir, "pid")

			var out bytes.Buffer
			start := time.Now()
			rc, err := l.Exec(context.Background(), b, tc.script(pidFile), nil, &out)
			if err != nil || rc != tc.wantRC {
				t.Fatalf("Exec got rc=%d err=%v, want rc=%d err=nil", rc, err, tc.wantRC)
			}
			if tc.wantOut != "" && out.String() != tc.wantOut {
				t.Fatalf("stdout = %q, want %q", out.String(), tc.wantOut)
			}
			if took := time.Since(start); took > 8*time.Second {
				t.Fatalf("Exec took %s for a script that exited immediately", took)
			}

			pid := waitPid(t, pidFile)
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
			waitGone(t, pid)

			if err := l.Destroy(context.Background(), b); err != nil {
				t.Fatal(err)
			}
			if alive(pid) {
				t.Fatalf("background process %d still alive after Destroy", pid)
			}
		})
	}
}
