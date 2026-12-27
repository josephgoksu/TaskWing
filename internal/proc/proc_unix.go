//go:build !windows

package proc

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// termGrace is how long killGroup waits after SIGTERM before sending SIGKILL.
var termGrace = 2 * time.Second

// Locked reports whether another process holds the lock file at path. Two
// processes may ask at once.
func Locked(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil
}

// tryLock takes the lock file at path, or fails while another process has it.
func tryLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func setGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func killGroup(cmd *exec.Cmd) error {
	pid := cmd.Process.Pid
	// SIGTERM the whole group first so coders can clean up children they
	// started in their own groups, then SIGKILL unconditionally after the
	// grace window in case a child ignored SIGTERM. Fall back to the process
	// itself when it is not a group leader (Group was not called).
	if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			if syscall.Kill(pid, 0) != nil {
				return nil
			}
			_ = cmd.Process.Signal(syscall.SIGTERM)
			waitGone(pid, false)
			return cmd.Process.Kill()
		}
		return cmd.Process.Kill()
	}
	waitGone(pid, true)
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return cmd.Process.Kill()
	}
	return nil
}

func waitGone(pid int, group bool) {
	target := pid
	if group {
		target = -pid
	}
	deadline := time.Now().Add(termGrace)
	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(target, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}
