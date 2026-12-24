//go:build !windows

package box

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
		needProc  bool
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
			name: "inherited stdio does not block on WaitDelay",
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
		{
			name: "new session via setsid",
			script: func(pidFile string) string {
				return "setsid bash -c 'echo $$ > " + pidFile + "; exec sleep 60' </dev/null >/dev/null 2>&1 & while [ ! -s " + pidFile + " ]; do sleep 0.01; done"
			},
			wantRC:    0,
			needProc:  true,
			needTools: []string{"setsid"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.needProc {
				if _, err := os.Stat("/proc/self/environ"); err != nil {
					t.Skip("/proc/self/environ unavailable")
				}
			}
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
			if took := time.Since(start); took > 3*time.Second {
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

func TestLocalCleanupIsolatesOtherBoxes(t *testing.T) {
	dir := t.TempDir()
	l := &Local{Root: dir}
	b1, err := l.Create(context.Background(), "box1")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := l.Create(context.Background(), "box2")
	if err != nil {
		t.Fatal(err)
	}

	b2PidFile := filepath.Join(dir, "b2.pid")
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	b2Done := make(chan error, 1)
	go func() {
		_, err := l.Exec(ctx2, b2, "sleep 60 & echo $! > "+b2PidFile+"; wait", nil, nil)
		b2Done <- err
	}()
	b2Pid := waitPid(t, b2PidFile)
	t.Cleanup(func() {
		cancel2()
		<-b2Done
		_ = syscall.Kill(b2Pid, syscall.SIGKILL)
	})

	b1PidFile := filepath.Join(dir, "b1.pid")
	rc, err := l.Exec(context.Background(), b1, "sleep 60 </dev/null >/dev/null 2>&1 & echo $! > "+b1PidFile, nil, nil)
	if err != nil || rc != 0 {
		t.Fatalf("b1 Exec got rc=%d err=%v", rc, err)
	}
	b1Pid := waitPid(t, b1PidFile)
	t.Cleanup(func() { _ = syscall.Kill(b1Pid, syscall.SIGKILL) })
	waitGone(t, b1Pid)

	if err := l.Destroy(context.Background(), b1); err != nil {
		t.Fatal(err)
	}
	if !alive(b2Pid) {
		t.Fatalf("cleaning up box1 killed running process %d in box2", b2Pid)
	}
}

func TestLocalDestroyStopsActiveExec(t *testing.T) {
	dir := t.TempDir()
	l := &Local{Root: dir}
	b, err := l.Create(context.Background(), "active")
	if err != nil {
		t.Fatal(err)
	}

	pidFile := filepath.Join(dir, "active.pid")
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = l.Exec(context.Background(), b, "sleep 60 & echo $! > "+pidFile+"; wait", nil, nil)
	}()

	pid := waitPid(t, pidFile)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	if err := l.Destroy(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	waitGone(t, pid)

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Exec did not return after Destroy")
	}

	if _, err := os.Stat(l.boxDir(b)); !os.IsNotExist(err) {
		t.Fatalf("box directory still exists after Destroy: %v", err)
	}
}

func TestHasEnvEntryExactMatch(t *testing.T) {
	env := []byte(strings.Join([]string{
		"PATH=/usr/bin",
		"TW_LOCAL_BOX=/tmp/boxes/app-10",
		"TW_LOCAL_EXEC=abcdef0123456789",
	}, "\x00") + "\x00")

	if !hasEnvEntry(env, []byte("TW_LOCAL_BOX=/tmp/boxes/app-10")) {
		t.Fatal("expected exact match to succeed")
	}
	if hasEnvEntry(env, []byte("TW_LOCAL_BOX=/tmp/boxes/app-1")) {
		t.Fatal("prefix match must not succeed")
	}
	if hasEnvEntry(env, []byte("LOCAL_EXEC=abcdef0123456789")) {
		t.Fatal("suffix match must not succeed")
	}
}
