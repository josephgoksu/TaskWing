// Package proc starts child processes as a group, so a timeout or Ctrl-C
// stops the whole tree. Without it only the top process (usually bash) dies:
// its children keep running and hold the output pipes open, so Wait blocks
// until they finish on their own.
package proc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"
)

// waitDelay bounds how long Wait waits for output after the group is killed.
const waitDelay = 5 * time.Second

// Group makes cmd the leader of a new process group and, when its context
// ends, kills the whole group instead of only cmd.
func Group(cmd *exec.Cmd) {
	setGroup(cmd)
	cmd.Cancel = func() error { return Kill(cmd) }
	cmd.WaitDelay = waitDelay
}

// Kill stops cmd and every process it started. It is safe to call before
// the command started or after it ended.
func Kill(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return killGroup(cmd)
}

type keepKey struct{}

// KeepBackground makes Run leave alone what a finished command left in the
// background, such as a database that later commands need.
func KeepBackground(ctx context.Context) context.Context {
	return context.WithValue(ctx, keepKey{}, true)
}

// Run runs cmd as a group and stops whatever it leaves behind, so nothing
// outlives it on this machine. Exit 0 with a leftover child holding the output
// open counts as done. A child that starts a session of its own (setsid) gets
// away: only a sandbox stops that.
func Run(ctx context.Context, cmd *exec.Cmd) error {
	Group(cmd)
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil {
		err = nil
	}
	if ctx.Value(keepKey{}) == nil {
		_ = Kill(cmd)
	}
	return err
}

// Lock takes the lock file at path for as long as this process lives: the
// system frees it, however the process ends. It fails while another process
// holds it, but not because one only looked (Locked) at that moment.
func Lock(path string) (f *os.File, err error) {
	for range 5 {
		if f, err = tryLock(path); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return f, err
}
