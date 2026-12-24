package box

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/proc"
)

// Local runs every "box" as a folder on this machine. It is for testing the
// engine only: there is no isolation, and the agent runs with your own login.
type Local struct {
	Root string // folder that holds the boxes

	mu     sync.Mutex
	active map[string]map[*exec.Cmd]string // boxKey -> running cmd -> execTag
}

func (l *Local) Name() string                { return "local" }
func (l *Local) Sandboxed() bool             { return false }
func (l *Local) Agents() []string            { return cliAgents }
func (l *Local) Check(context.Context) error { return nil }

func (l *Local) HostAddr() (listen, host string) { return "127.0.0.1:0", "127.0.0.1" }

func (l *Local) Create(ctx context.Context, name string) (*Box, error) {
	if err := os.MkdirAll(l.Root, 0o755); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(l.Root, slug(name)+"-")
	if err != nil {
		return nil, err
	}
	return &Box{ID: filepath.Base(dir), Name: name, RepoDir: filepath.Join(dir, "repo"), dir: dir}, nil
}

func (l *Local) boxDir(b *Box) string {
	if b.dir != "" {
		return b.dir
	}
	return filepath.Join(l.Root, b.ID)
}

func (l *Local) boxKey(b *Box) string {
	dir := l.boxDir(b)
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

func (l *Local) trackCmd(boxKey string, cmd *exec.Cmd, execTag string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active == nil {
		l.active = make(map[string]map[*exec.Cmd]string)
	}
	if l.active[boxKey] == nil {
		l.active[boxKey] = make(map[*exec.Cmd]string)
	}
	l.active[boxKey][cmd] = execTag
}

func (l *Local) untrackCmd(boxKey string, cmd *exec.Cmd) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if m := l.active[boxKey]; m != nil {
		delete(m, cmd)
		if len(m) == 0 {
			delete(l.active, boxKey)
		}
	}
}

func (l *Local) stopBox(b *Box) {
	boxKey := l.boxKey(b)
	l.mu.Lock()
	var cmds []*exec.Cmd
	var tags []string
	if m := l.active[boxKey]; len(m) > 0 {
		for cmd, tag := range m {
			cmds = append(cmds, cmd)
			tags = append(tags, tag)
		}
	}
	l.mu.Unlock()
	for _, cmd := range cmds {
		_ = proc.Kill(cmd)
	}
	for _, tag := range tags {
		killTagged(tag)
	}
	if boxKey != "" {
		killTagged("TW_LOCAL_BOX=" + boxKey)
	}
}

func (l *Local) Exec(ctx context.Context, b *Box, script string, stdin io.Reader, stdout io.Writer) (int, error) {
	boxKey := l.boxKey(b)
	execTag := "TW_LOCAL_EXEC=" + nonce()

	cmd := exec.CommandContext(ctx, "bash", "-c", script)
	proc.Group(cmd)
	cmd.Dir = l.boxDir(b)
	env := append(agentEnv(os.Environ()), "TW_REPO="+b.RepoDir, execTag)
	if boxKey != "" {
		env = append(env, "TW_LOCAL_BOX="+boxKey)
	}
	cmd.Env = env
	cmd.Stdin = stdin
	if stdout == nil {
		stdout = io.Discard
	}
	// Using our own pipes lets cmd.Wait return as soon as bash exits, even if a
	// background child inherited stdout or stderr, so we can stop leftover
	// processes immediately instead of waiting for WaitDelay.
	outR, outW, err := os.Pipe()
	if err != nil {
		return -1, fmt.Errorf("local exec: %w", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return -1, fmt.Errorf("local exec: %w", err)
	}
	cmd.Stdout = outW
	cmd.Stderr = errW
	if err := cmd.Start(); err != nil {
		outR.Close()
		outW.Close()
		errR.Close()
		errW.Close()
		if ctx.Err() != nil {
			return -1, fmt.Errorf("local exec: %w", ctx.Err())
		}
		return exitCode("local exec", err, "")
	}
	outW.Close()
	errW.Close()

	l.trackCmd(boxKey, cmd, execTag)
	defer l.untrackCmd(boxKey, cmd)

	var stderr bytes.Buffer
	copyDone := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = io.Copy(stdout, outR)
		}()
		go func() {
			defer wg.Done()
			_, _ = io.Copy(&stderr, errR)
		}()
		wg.Wait()
		close(copyDone)
	}()

	waitErr := cmd.Wait()
	// Stop any background processes the script left behind, whether bash
	// exited normally, failed, or timed out.
	_ = proc.Kill(cmd)
	killTagged(execTag)

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-copyDone:
		outR.Close()
		errR.Close()
	case <-timer.C:
		outR.Close()
		errR.Close()
		<-copyDone
	}

	// A killed script exits with -1 and no error; report the timeout instead.
	if ctx.Err() != nil {
		return -1, fmt.Errorf("local exec: %w", ctx.Err())
	}
	return exitCode("local exec", waitErr, stderr.String())
}

func (l *Local) Destroy(ctx context.Context, b *Box) error {
	l.stopBox(b)
	return os.RemoveAll(l.boxDir(b))
}

// killTagged stops any live process whose /proc/<pid>/environ contains tag
// (an exact "KEY=VALUE" entry). This catches background processes that left
// bash's process group (e.g. via setsid or detached spawn) and waits briefly
// for already-signaled group members to finish exiting. On systems without
// /proc it is a no-op.
func killTagged(tag string) {
	if tag == "" {
		return
	}
	needle := []byte(tag)
	self := os.Getpid()
	for range 20 {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return
		}
		found := false
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			pid, err := strconv.Atoi(e.Name())
			if err != nil || pid <= 0 || pid == self {
				continue
			}
			env, err := os.ReadFile("/proc/" + e.Name() + "/environ")
			if err != nil || !hasEnvEntry(env, needle) {
				continue
			}
			if procZombie(e.Name()) {
				continue
			}
			found = true
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Kill()
			}
		}
		if !found {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func hasEnvEntry(env, entry []byte) bool {
	for len(env) > 0 {
		var item []byte
		if i := bytes.IndexByte(env, 0); i >= 0 {
			item, env = env[:i], env[i+1:]
		} else {
			item, env = env, nil
		}
		if bytes.Equal(item, entry) {
			return true
		}
	}
	return false
}

func procZombie(pid string) bool {
	stat, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return false
	}
	if i := bytes.LastIndexByte(stat, ')'); i >= 0 && len(stat) > i+2 {
		return stat[i+2] == 'Z'
	}
	return false
}

func (l *Local) List(ctx context.Context, prefix string) ([]Box, error) {
	entries, err := os.ReadDir(l.Root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Box
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), slug(prefix)) {
			out = append(out, Box{ID: e.Name(), Name: e.Name()})
		}
	}
	return out, nil
}

// agentEnv is environ without the credentials a local agent has no business
// holding: GitHub tokens (TaskWing pushes, never the agent), the SSH agent,
// cloud keys and anything that looks like a token or secret. ANTHROPIC_* and
// CLAUDE_* stay, because the local agent uses the user's own Claude login on
// purpose. Local mode is still not a sandbox: files under HOME stay readable.
func agentEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if !credentialVar(strings.ToUpper(name)) {
			out = append(out, kv)
		}
	}
	return out
}

func credentialVar(name string) bool {
	if strings.HasPrefix(name, "ANTHROPIC_") || strings.HasPrefix(name, "CLAUDE_") {
		return false
	}
	switch name {
	case "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN",
		"SSH_AUTH_SOCK", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_SECURITY_TOKEN":
		return true
	}
	return strings.HasSuffix(name, "_TOKEN") || strings.Contains(name, "SECRET")
}

func slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
				b.WriteByte('-')
			}
		}
		if b.Len() >= 40 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}
