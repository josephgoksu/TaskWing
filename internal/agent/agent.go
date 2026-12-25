// Package agent starts a coding agent in a box (PRINCIPLES.md #1, FEATURES S4):
// through the provider when it runs agents itself (boat), otherwise as the
// agent's own CLI over Exec.
package agent

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"os"
	"slices"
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
	Env       map[string]string // key proxy URLs and placeholder tokens (never real keys)
	CustomCmd string            // shell command of the user's own (prompt on stdin), instead of Agent
}

// CommandFor is the shell command that runs an agent's CLI in the repository,
// with its prompt on stdin.
func CommandFor(spec LaunchSpec) string {
	if strings.TrimSpace(spec.CustomCmd) != "" {
		return spec.CustomCmd
	}
	flag := func(name, val string) string {
		if val == "" {
			return ""
		}
		return " " + name + " " + shq(val)
	}
	switch spec.Agent {
	case "claude":
		return "claude -p --dangerously-skip-permissions" + flag("--model", spec.Model) + flag("--effort", spec.Effort)
	case "codex":
		effort := spec.Effort
		if effort != "" {
			effort = "model_reasoning_effort=" + effort // codex refuses --effort
		}
		return "codex exec --dangerously-bypass-approvals-and-sandbox" + flag("-m", spec.Model) + flag("-c", effort) + " -"
	case "opencode":
		return "opencode run" + flag("-m", spec.Model) + ` "$(cat)"`
	case "gemini":
		return "gemini -p '' --yolo" + flag("-m", spec.Model)
	}
	return ""
}

// Start launches the agent and returns at once; it runs until it finishes, is
// stopped, or ctx ends.
func Start(ctx context.Context, p box.Provider, b *box.Box, spec LaunchSpec) (box.Agent, error) {
	if s, ok := p.(box.AgentStarter); ok {
		return s.StartAgent(ctx, b, spec.Agent, spec.Model, spec.Effort, spec.Prompt, spec.LogPath)
	}
	command := CommandFor(spec)
	if command == "" {
		return nil, fmt.Errorf("%s does not run in %s", spec.Agent, p.Name())
	}
	logf, err := os.Create(spec.LogPath)
	if err != nil {
		return nil, err
	}
	var sb strings.Builder
	sb.WriteString("cd \"$TW_REPO\" || exit 3\n")
	for _, k := range slices.Sorted(maps.Keys(spec.Env)) {
		fmt.Fprintf(&sb, "export %s=%s\n", k, shq(spec.Env[k]))
	}
	// The prompt goes through a file: some CLIs read stdin late or twice.
	fmt.Fprintf(&sb, "pf=$(mktemp)\ntrap 'rm -f \"$pf\"' EXIT\nprintf '%%s' %s | base64 -d > \"$pf\"\n(%s) < \"$pf\" 2>&1\n",
		shq(base64.StdEncoding.EncodeToString([]byte(spec.Prompt))), command)

	actx, cancel := context.WithCancel(ctx)
	a := &execAgent{logPath: spec.LogPath, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(a.done)
		defer logf.Close()
		defer cancel()
		rc, err := p.Exec(actx, b, sb.String(), nil, logf)
		if err == nil && rc != 0 {
			err = fmt.Errorf("exit %d", rc)
		}
		a.mu.Lock()
		a.exitErr = err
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
	// Ended first, then the log: the other way round, what the agent printed in
	// between (its proof, or why it failed) would be missing for good.
	running := true
	select {
	case <-a.done:
		running = false
	default:
	}
	data, _ := os.ReadFile(a.logPath)
	text := strings.TrimSpace(string(data))
	st := box.AgentStatus{Running: running, Thought: box.MeaningfulLine(text)}
	if running {
		return st
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	st.Final = text
	if a.exitErr != nil {
		st.Failed, st.Err = true, a.exitErr.Error()
		// "exit 1" alone hides the reason, which the CLI printed last. A
		// login-expiry line is filtered from the live thought as noise, but
		// on failure it is the reason, so it is kept here.
		if why := box.FailureLine(text); why != "" {
			st.Err = why + " (" + st.Err + ")"
		}
	}
	return st
}

func (a *execAgent) Stop() {
	a.cancel()
	select {
	case <-a.done:
	case <-time.After(15 * time.Second):
	}
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
