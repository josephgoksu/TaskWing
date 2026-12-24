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
	"strings"

	"github.com/josephgoksu/TaskWing/v2/internal/proc"
)

// Local runs every "box" as a folder on this machine. It is for testing the
// engine only: there is no isolation, and the agent runs with your own login.
type Local struct {
	Root string // folder that holds the boxes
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

func (l *Local) Exec(ctx context.Context, b *Box, script string, stdin io.Reader, stdout io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, "bash", "-c", script)
	proc.Group(cmd)
	cmd.Dir = l.boxDir(b)
	cmd.Env = append(agentEnv(os.Environ()), "TW_REPO="+b.RepoDir)
	cmd.Stdin = stdin
	if stdout == nil {
		stdout = io.Discard
	}
	var stderr bytes.Buffer
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	// A killed script exits with -1 and no error; report the timeout instead.
	if ctx.Err() != nil {
		return -1, fmt.Errorf("local exec: %w", ctx.Err())
	}
	return exitCode("local exec", err, stderr.String())
}

func (l *Local) Destroy(ctx context.Context, b *Box) error {
	return os.RemoveAll(l.boxDir(b))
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
