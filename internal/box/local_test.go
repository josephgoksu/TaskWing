//go:build !windows

package box

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// alive reports whether pid is a live process (a zombie counts as gone).
func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true // no /proc (macOS): trust kill
	}
	// The state follows the parenthesised command name.
	s := string(stat)
	if i := strings.LastIndexByte(s, ')'); i >= 0 && len(s) > i+2 {
		return s[i+2] != 'Z'
	}
	return true
}

// waitPid reads the pid the script wrote to path.
func waitPid(t *testing.T, path string) int {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		data, _ := os.ReadFile(path)
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			return pid
		}
	}
	t.Fatal("the script never wrote its child pid")
	return 0
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if !alive(pid) {
			return
		}
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("child %d still running", pid)
}

func TestLocalExecTimeoutKillsTree(t *testing.T) {
	dir := t.TempDir()
	l := &Local{Root: dir}
	b, _ := l.Create(context.Background(), "t")
	pidFile := filepath.Join(dir, "pid")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	rc, err := l.Exec(ctx, b, "sleep 30 & echo $! > "+pidFile+"; wait", nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got rc=%d err=%v, want a deadline error", rc, err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("Exec took %s after the timeout", took)
	}
	waitGone(t, waitPid(t, pidFile))
}

func TestLocalExecExitCode(t *testing.T) {
	l := &Local{Root: t.TempDir()}
	b, _ := l.Create(context.Background(), "t")
	if rc, err := l.Exec(context.Background(), b, "exit 7", nil, nil); rc != 7 || err != nil {
		t.Fatalf("got %d, %v", rc, err)
	}
}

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
