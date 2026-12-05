package box

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/proc"
)

// Docker runs each box as an isolated local Docker container (FEATURES S7).
// Containers run with dropped Linux capabilities, no-new-privileges, no host
// credentials mounted, and host.docker.internal mapped so workers can talk to
// TaskWing's host-side Key Proxy without ever seeing real API keys.
type Docker struct {
	Bin      string // path to the docker CLI, default "docker"
	Image    string // OCI image to run, e.g. "taskwing-base:myrepo" or "golang:1.24"
	AgentCmd string // optional shell command for StartAgent fallback (prompt on stdin)
	Network  string // optional docker network name
}

const (
	dockerLabelBox  = "taskwing.box=1"
	dockerLabelName = "taskwing.name"
)

func (d *Docker) Name() string    { return "docker" }
func (d *Docker) Sandboxed() bool { return true }
func (d *Docker) Caps() Capabilities {
	return Capabilities{Sandboxed: true, Copy: true, NativeAgent: false, HostNetwork: true}
}

func (d *Docker) bin() string {
	if d.Bin != "" {
		return d.Bin
	}
	return "docker"
}

// Check verifies Docker is installed and the daemon is reachable before a run
// spends tokens on planning.
func (d *Docker) Check() error {
	if _, err := exec.LookPath(d.bin()); err != nil {
		return errors.New("the docker CLI is not installed (or not on PATH). Install Docker, or try --provider local --no-pr")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.bin(), "info", "--format", "{{.ServerVersion}}")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker is not running (start Docker Desktop or dockerd)%s", detail(string(out)))
	}
	if strings.TrimSpace(d.Image) == "" {
		return errors.New("no docker image set: run taskwing setup --provider docker, or pass --docker-image <image>")
	}
	return nil
}

// DetectImage picks a sensible default base OCI image for a repository by
// checking common project marker files.
func DetectImage(repoRoot string) (image string, stack string) {
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(repoRoot, name))
		return err == nil
	}
	switch {
	case has("go.mod"):
		return "golang:1.24", "go"
	case has("package.json"):
		return "node:22", "node"
	case has("Cargo.toml"):
		return "rust:1.85", "rust"
	case has("pyproject.toml") || has("requirements.txt"):
		return "python:3.12", "python"
	default:
		return "ubuntu:24.04", "generic"
	}
}

func (d *Docker) run(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, d.bin(), args...)
	proc.Group(cmd)
	cmd.Stdin = stdin
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("docker %s: %w%s", args[0], err, detail(errb.String()+" "+out.String()))
	}
	return out.Bytes(), nil
}

func (d *Docker) Create(ctx context.Context, name string) (*Box, error) {
	if strings.TrimSpace(d.Image) == "" {
		return nil, errors.New("no docker image set: run taskwing setup --provider docker, or pass --docker-image <image>")
	}
	args := []string{
		"run", "-d",
		"--label", dockerLabelBox,
		"--label", dockerLabelName + "=" + name,
		"--add-host", "host.docker.internal:host-gateway",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"-w", "/workspace",
	}
	if d.Network != "" {
		args = append(args, "--network", d.Network)
	}
	args = append(args, d.Image, "sleep", "infinity")
	out, err := d.run(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	id := firstLine(string(out))
	if id == "" {
		return nil, errors.New("docker run returned no container id")
	}
	if len(id) > 12 {
		id = id[:12]
	}
	return &Box{ID: id, Name: name, RepoDir: "/workspace/repo"}, nil
}

func (d *Docker) Exec(ctx context.Context, b *Box, script string, stdin io.Reader, stdout io.Writer) (int, error) {
	args := []string{"exec"}
	if stdin != nil {
		args = append(args, "-i")
	}
	args = append(args, "-e", "TW_REPO="+b.RepoDir, b.ID, "bash", "-c", script)
	cmd := exec.CommandContext(ctx, d.bin(), args...)
	proc.Group(cmd)
	cmd.Stdin = stdin
	if stdout == nil {
		stdout = io.Discard
	}
	var errb bytes.Buffer
	cmd.Stdout = stdout
	cmd.Stderr = &errb
	err := cmd.Run()
	if ctx.Err() != nil {
		return -1, fmt.Errorf("docker exec %s: %w", b.ID, ctx.Err())
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, fmt.Errorf("docker exec %s: %v%s", b.ID, err, detail(errb.String()))
	}
	return 0, nil
}

// CopyIn copies a host file into the container using `docker cp`.
func (d *Docker) CopyIn(ctx context.Context, b *Box, hostPath, boxPath string) error {
	dir := filepath.ToSlash(filepath.Dir(boxPath))
	if _, err := d.Exec(ctx, b, "mkdir -p '"+strings.ReplaceAll(dir, "'", `'\''`)+"'", nil, nil); err != nil {
		return err
	}
	_, err := d.run(ctx, nil, "cp", hostPath, b.ID+":"+boxPath)
	return err
}

// CopyOut copies a file out of the container using `docker cp`.
func (d *Docker) CopyOut(ctx context.Context, b *Box, boxPath, hostPath string) error {
	_, err := d.run(ctx, nil, "cp", b.ID+":"+boxPath, hostPath)
	return err
}

// StartAgent runs AgentCmd inside the Docker container over Exec. Normally the
// engine drives Docker boxes through internal/agent.ExecRuntime so per-card
// routing and key-proxy env vars apply; StartAgent keeps Provider complete.
func (d *Docker) StartAgent(ctx context.Context, b *Box, prompt, logPath string) (Agent, error) {
	cmdStr := strings.TrimSpace(d.AgentCmd)
	if cmdStr == "" {
		cmdStr = "claude -p --dangerously-skip-permissions"
	}
	logf, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}
	actx, cancel := context.WithCancel(ctx)
	a := &dockerAgent{logPath: logPath, cancel: cancel, done: make(chan struct{})}
	enc := base64.StdEncoding.EncodeToString([]byte(prompt))
	script := fmt.Sprintf("cd \"$TW_REPO\" || exit 3\npf=$(mktemp)\ntrap 'rm -f \"$pf\"' EXIT\nprintf '%%s' '%s' | base64 -d > \"$pf\"\n(%s) < \"$pf\" 2>&1\n", enc, cmdStr)
	go func() {
		defer close(a.done)
		defer logf.Close()
		defer cancel()
		rc, err := d.Exec(actx, b, script, nil, logf)
		a.mu.Lock()
		if err != nil {
			a.exitErr = err
		} else if rc != 0 {
			a.exitErr = fmt.Errorf("agent exited with code %d", rc)
		}
		a.mu.Unlock()
	}()
	return a, nil
}

type dockerAgent struct {
	logPath string
	cancel  context.CancelFunc
	done    chan struct{}
	mu      sync.Mutex
	exitErr error
}

func (a *dockerAgent) Status() AgentStatus {
	data, _ := os.ReadFile(a.logPath)
	text := strings.TrimSpace(string(data))
	thought := MeaningfulLine(text)
	select {
	case <-a.done:
		a.mu.Lock()
		defer a.mu.Unlock()
		st := AgentStatus{Final: text, Thought: thought}
		if a.exitErr != nil {
			st.Failed = true
			st.Err = a.exitErr.Error()
		}
		return st
	default:
		return AgentStatus{Running: true, Thought: thought}
	}
}

func (a *dockerAgent) Stop() {
	a.cancel()
	select {
	case <-a.done:
	case <-time.After(5 * time.Second):
	}
}

func (d *Docker) Destroy(ctx context.Context, b *Box) error {
	_, err := d.run(ctx, nil, "rm", "-f", b.ID)
	return err
}

func (d *Docker) List(ctx context.Context, prefix string) ([]Box, error) {
	out, err := d.run(ctx, nil, "ps", "-a", "--filter", "label="+dockerLabelBox, "--format", "{{.ID}}\t{{.Label \""+dockerLabelName+"\"}}\t{{.Status}}")
	if err != nil {
		return nil, err
	}
	var boxes []Box
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) < 2 {
			continue
		}
		id, name := parts[0], parts[1]
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		if len(parts) == 3 && parts[2] != "" {
			name += " (" + parts[2] + ")"
		}
		boxes = append(boxes, Box{ID: id, Name: name, RepoDir: "/workspace/repo"})
	}
	return boxes, nil
}
