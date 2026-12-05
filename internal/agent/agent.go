// Package agent separates coding-agent execution from sandbox providers
// (PRINCIPLES.md #1, FEATURES S4). A Runtime runs any supported coding agent
// CLI (claude, codex, opencode, gemini, or a custom shell command) inside any
// box.Provider over Exec, injecting key-proxy placeholder environment variables
// when provided.
package agent

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// LaunchSpec describes one agent session to start inside a box.
type LaunchSpec struct {
	Agent     string            // claude, codex, opencode, gemini, ...
	Model     string            // optional model override
	Effort    string            // optional effort level (low, medium, high)
	Prompt    string            // instructions delivered to the agent
	LogPath   string            // host path where agent output is recorded
	Env       map[string]string // safe proxy URLs + placeholder tokens (never real keys)
	CustomCmd string            // explicit shell command (prompt on stdin), overrides Agent
}

// Runtime starts and manages one coding agent inside a box.
type Runtime interface {
	Name() string
	Start(ctx context.Context, p box.Provider, b *box.Box, spec LaunchSpec) (box.Agent, error)
}

// PerCardStarter is an optional interface a Provider with native agent support
// (like boat) may implement to accept per-card routed Agent/Model/Effort.
type PerCardStarter interface {
	StartAgentSpec(ctx context.Context, b *box.Box, agent, model, effort, prompt, logPath string) (box.Agent, error)
}

// CommandFor builds the shell command that runs the named agent CLI inside a
// box, reading its prompt from stdin and running in "$TW_REPO".
func CommandFor(spec LaunchSpec) string {
	if strings.TrimSpace(spec.CustomCmd) != "" {
		return spec.CustomCmd
	}
	name := strings.ToLower(strings.TrimSpace(spec.Agent))
	if name == "" {
		name = box.DefaultAgent
	}
	switch name {
	case "claude":
		cmd := "claude -p --dangerously-skip-permissions"
		if spec.Model != "" {
			cmd += " --model " + shq(spec.Model)
		}
		if spec.Effort != "" {
			cmd += " --effort " + shq(spec.Effort)
		}
		return cmd
	case "codex":
		cmd := "codex exec --dangerously-bypass-approvals-and-sandbox"
		if spec.Model != "" {
			cmd += " -m " + shq(spec.Model)
		}
		return cmd + " -"
	case "opencode":
		cmd := "opencode run"
		if spec.Model != "" {
			cmd += " -m " + shq(spec.Model)
		}
		return cmd + ` "$(cat)"`
	case "gemini":
		cmd := "gemini -p '' --yolo"
		if spec.Model != "" {
			cmd += " -m " + shq(spec.Model)
		}
		return cmd
	default:
		// Generic fallback for any other CLI that accepts prompt on stdin.
		return name
	}
}

// ExecRuntime runs any coding agent CLI inside any box.Provider over Exec.
// This lets every box provider (Docker, E2B, AWS, Local) run any agent without
// implementing agent-specific logic.
type ExecRuntime struct{}

func (ExecRuntime) Name() string { return "exec" }

func (ExecRuntime) Start(ctx context.Context, p box.Provider, b *box.Box, spec LaunchSpec) (box.Agent, error) {
	if strings.TrimSpace(spec.Prompt) == "" {
		return nil, fmt.Errorf("agent: empty prompt")
	}
	logf, err := os.Create(spec.LogPath)
	if err != nil {
		return nil, err
	}
	actx, cancel := context.WithCancel(ctx)
	a := &execAgent{
		logPath: spec.LogPath,
		cancel:  cancel,
		done:    make(chan struct{}),
	}

	// Build a self-contained script that exports safe proxy env vars,
	// decodes the prompt into a temp file, and pipes it to the agent CLI.
	var sb strings.Builder
	sb.WriteString("set -o pipefail\n")
	sb.WriteString("cd \"$TW_REPO\" || exit 3\n")
	keys := make([]string, 0, len(spec.Env))
	for k := range spec.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&sb, "export %s=%s\n", k, shq(spec.Env[k]))
	}
	encPrompt := base64.StdEncoding.EncodeToString([]byte(spec.Prompt))
	fmt.Fprintf(&sb, "pf=$(mktemp)\ntrap 'rm -f \"$pf\"' EXIT\nprintf '%%s' %s | base64 -d > \"$pf\"\n(%s) < \"$pf\" 2>&1\n", shq(encPrompt), CommandFor(spec))
	script := sb.String()

	go func() {
		defer close(a.done)
		defer logf.Close()
		defer cancel()
		rc, err := p.Exec(actx, b, script, nil, logf)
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

type execAgent struct {
	logPath string
	cancel  context.CancelFunc
	done    chan struct{}
	mu      sync.Mutex
	exitErr error
}

func (a *execAgent) Status() box.AgentStatus {
	data, _ := os.ReadFile(a.logPath)
	text := strings.TrimSpace(string(data))
	thought := box.MeaningfulLine(text)
	select {
	case <-a.done:
		a.mu.Lock()
		defer a.mu.Unlock()
		st := box.AgentStatus{Final: text, Thought: thought}
		if a.exitErr != nil {
			st.Failed = true
			st.Err = a.exitErr.Error()
		}
		return st
	default:
		return box.AgentStatus{Running: true, Thought: thought}
	}
}

func (a *execAgent) Stop() {
	a.cancel()
	select {
	case <-a.done:
	case <-time.After(5 * time.Second):
	}
}

// Start launches an agent in b using the best strategy for p:
//   - If p has NativeAgent capability (e.g. boat) and implements PerCardStarter,
//     uses StartAgentSpec so per-card routing works natively.
//   - If p has NativeAgent capability and no custom env/model override needs Exec,
//     uses p.StartAgent (preserving existing Boat and Local test behavior).
//   - Otherwise runs via ExecRuntime over p.Exec (Docker, or routed local/proxy runs).
func Start(ctx context.Context, p box.Provider, b *box.Box, spec LaunchSpec) (box.Agent, error) {
	caps := box.CapsOf(p)
	if caps.NativeAgent && len(spec.Env) == 0 {
		if pcs, ok := p.(PerCardStarter); ok {
			return pcs.StartAgentSpec(ctx, b, spec.Agent, spec.Model, spec.Effort, spec.Prompt, spec.LogPath)
		}
		if spec.CustomCmd == "" && spec.Model == "" && (spec.Agent == "" || spec.Agent == box.DefaultAgent) {
			return p.StartAgent(ctx, b, spec.Prompt, spec.LogPath)
		}
	}
	return ExecRuntime{}.Start(ctx, p, b, spec)
}

// CopyFile copies hostPath into boxPath using p's native Copier when available,
// falling back to base64 over Exec.
func CopyFile(ctx context.Context, p box.Provider, b *box.Box, hostPath, boxPath string) error {
	if c, ok := p.(box.Copier); ok && box.CapsOf(p).Copy {
		return c.CopyIn(ctx, b, hostPath, boxPath)
	}
	f, err := os.Open(hostPath)
	if err != nil {
		return err
	}
	defer f.Close()
	pr, pw := io.Pipe()
	go func() {
		enc := base64.NewEncoder(base64.StdEncoding, pw)
		_, cerr := io.Copy(enc, f)
		if cerr == nil {
			cerr = enc.Close()
		}
		pw.CloseWithError(cerr)
	}()
	rc, err := p.Exec(ctx, b, fmt.Sprintf("mkdir -p \"$(dirname %s)\" && base64 -d > %s", shq(boxPath), shq(boxPath)), pr, nil)
	pr.Close()
	if err != nil {
		return err
	}
	if rc != 0 {
		return fmt.Errorf("copy into box failed (exit %d)", rc)
	}
	return nil
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
