package box

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/proc"
)

// Docker runs each box as an isolated local container (FEATURES S7): no Linux
// capabilities, no new privileges, no host credentials. host.docker.internal
// leads to the key proxy, so an agent works without ever seeing a real API key.
type Docker struct {
	Bin        string // path to the docker CLI, default "docker"
	Image      string // image to run, e.g. "taskwing-base:myrepo-1a2b3c4d"
	Dockerfile string // builds Image when this machine does not have it; empty for an image of the user's own
}

const (
	dockerLabelBox  = "taskwing.box=1"
	dockerLabelName = "taskwing.name"
)

func (d *Docker) Name() string     { return "docker" }
func (d *Docker) Sandboxed() bool  { return true }
func (d *Docker) Agents() []string { return cliAgents }

// HostAddr keeps the key proxy off the network where it can: Docker Desktop,
// OrbStack and Colima forward host.docker.internal to this machine's loopback.
// On Linux it is the bridge address, which only a wildcard listener covers.
func (d *Docker) HostAddr() (listen, host string) {
	if runtime.GOOS == "linux" {
		return "0.0.0.0:0", "host.docker.internal"
	}
	return "127.0.0.1:0", "host.docker.internal"
}

func (d *Docker) bin() string { return cmp.Or(d.Bin, "docker") }

func (d *Docker) Check(ctx context.Context) error {
	if _, err := exec.LookPath(d.bin()); err != nil {
		return errors.New("the docker CLI is not installed; install Docker, or try --provider local --no-pr")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, d.bin(), "info", "--format", "{{.ServerVersion}}").CombinedOutput(); err != nil {
		return fmt.Errorf("Docker is not running; start it and try again%s", detail(string(out)))
	}
	return nil
}

// Prepare builds Image on the first run in a repository.
func (d *Docker) Prepare(ctx context.Context, out io.Writer) error {
	if d.Dockerfile == "" {
		return nil
	}
	if _, err := d.run(ctx, "image", "inspect", "--format", "{{.Id}}", d.Image); err == nil {
		return nil
	}
	fmt.Fprintf(out, "Building the sandbox image %s (once per repository, a few minutes)...\n", d.Image)
	args := []string{"build", "-t", d.Image, "-"}
	if f, ok := out.(*os.File); ok {
		if st, err := f.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 {
			args = append(args, "-q") // hundreds of lines in a coding agent's shell; errors still show
		}
	}
	cmd := exec.CommandContext(ctx, d.bin(), args...)
	proc.Group(cmd)
	cmd.Stdin = strings.NewReader(d.Dockerfile)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker build failed: %w", err)
	}
	return nil
}

var goVersionRe = regexp.MustCompile(`(?m)^go (\d+\.\d+)`)

// DetectImage picks the base image for a repository from its marker files.
func DetectImage(root string) (image, stack string) {
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(root, name))
		return err == nil
	}
	switch {
	case has("go.mod"):
		mod, _ := os.ReadFile(filepath.Join(root, "go.mod"))
		if m := goVersionRe.FindSubmatch(mod); m != nil {
			return "golang:" + string(m[1]), "go"
		}
		return "golang:1", "go"
	case has("package.json"):
		return "node:22", "node"
	case has("Cargo.toml"):
		return "rust:1", "rust"
	case has("pyproject.toml"), has("requirements.txt"):
		return "python:3", "python"
	}
	return "ubuntu:24.04", "generic"
}

// RepoImage describes the sandbox image for the repository at root: its
// toolchain, git and the CLI of every agent. The tag holds a hash of the
// Dockerfile, so another toolchain or agent is another image, never a stale one.
func RepoImage(root string, agents []string) (tag, dockerfile string) {
	image, stack := DetectImage(root)
	npm := map[string]string{"claude": "@anthropic-ai/claude-code", "codex": "@openai/codex", "gemini": "@google/gemini-cli"}
	var pkgs []string
	for _, a := range agents {
		if p := npm[a]; p != "" {
			pkgs = append(pkgs, p)
		}
	}
	slices.Sort(pkgs)
	const apt = "apt-get install -y --no-install-recommends "
	var b strings.Builder
	fmt.Fprintf(&b, "FROM %s\nENV DEBIAN_FRONTEND=noninteractive\n", image)
	fmt.Fprintf(&b, "RUN apt-get update && %sgit bash curl ca-certificates && rm -rf /var/lib/apt/lists/*\n", apt)
	if stack == "go" {
		// The golang image pins GOTOOLCHAIN=local, which refuses a repository
		// that asks for a newer patch release.
		b.WriteString("ENV GOTOOLCHAIN=auto\n")
	}
	if len(pkgs) > 0 {
		fmt.Fprintf(&b, "RUN command -v npm >/dev/null || (curl -fsSL https://deb.nodesource.com/setup_22.x | bash - && %snodejs && rm -rf /var/lib/apt/lists/*)\n", apt)
		fmt.Fprintf(&b, "RUN npm install -g %s\n", strings.Join(pkgs, " "))
	}
	if slices.Contains(agents, "opencode") {
		b.WriteString("RUN curl -fsSL https://opencode.ai/install | bash\nENV PATH=\"/root/.opencode/bin:${PATH}\"\n")
	}
	b.WriteString("WORKDIR /workspace\n")
	sum := sha256.Sum256([]byte(b.String()))
	return fmt.Sprintf("taskwing-base:%s-%x", cmp.Or(slug(filepath.Base(root)), "repo"), sum[:4]), b.String()
}

func (d *Docker) run(ctx context.Context, args ...string) ([]byte, error) {
	return runCLI(ctx, d.bin(), nil, args...)
}

func (d *Docker) Create(ctx context.Context, name string) (*Box, error) {
	id := "taskwing-" + nonce()
	args := []string{
		"run", "-d", "--name", id,
		"--label", dockerLabelBox,
		"--label", dockerLabelName + "=" + name,
		"--add-host", "host.docker.internal:host-gateway",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		// Claude Code refuses to skip its permission prompts as root unless it
		// is told that it runs in a sandbox. This container is one.
		"-e", "IS_SANDBOX=1",
		"-w", "/workspace",
		d.Image, "sleep", "infinity",
	}
	if _, err := d.run(ctx, args...); err != nil {
		// Cut off by Ctrl-C, docker may still have started the container.
		dctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = d.Destroy(dctx, &Box{ID: id})
		return nil, err
	}
	return &Box{ID: id, Name: name, RepoDir: "/workspace/repo"}, nil
}

// notRun is docker saying that the script never started: the container is
// gone, the user's own image has no bash, or the CLI cannot reach the daemon
// at all (it stopped, restarted, or its socket is not ours to use). Each ends
// docker with exit code 1, which must not pass for a script that failed.
var notRun = regexp.MustCompile(`^\s*(Error response from daemon|Error: No such container|OCI runtime exec failed|` +
	`(?i:Cannot connect to the Docker daemon|error during connect|failed to connect to the docker API|` +
	`request returned .* for API route|(Got )?permission denied while trying to connect to the docker))`)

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
		// Only the docker CLI on this machine died. What it started in the
		// container would run on, and write to the repository we read next.
		kctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = d.run(kctx, "restart", "-t", "0", b.ID)
		return -1, fmt.Errorf("docker exec %s: %w", b.ID, ctx.Err())
	}
	if err != nil && notRun.MatchString(errb.String()) {
		return -1, fmt.Errorf("docker exec %s%s", b.ID, detail(errb.String()))
	}
	return exitCode("docker exec "+b.ID, err, errb.String())
}

func (d *Docker) Destroy(ctx context.Context, b *Box) error {
	_, err := d.run(ctx, "rm", "-f", b.ID)
	return err
}

func (d *Docker) List(ctx context.Context, prefix string) ([]Box, error) {
	out, err := d.run(ctx, "ps", "-a", "--filter", "label="+dockerLabelBox, "--format", "{{.ID}}\t{{.Label \""+dockerLabelName+"\"}}\t{{.Status}}")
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
