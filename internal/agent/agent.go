// Package agent starts a coding agent in a box (PRINCIPLES.md #1, FEATURES S4):
// through the provider when it runs agents itself (boat), otherwise as the
// agent's own CLI over Exec.
package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

const argMaxSafe = 64 << 10 // avoid ARG_MAX when passing prompts on argv

// LaunchSpec describes one agent session to start inside a box.
type LaunchSpec struct {
	Agent       string            // claude, codex, opencode, gemini, antigravity, ...
	Model       string            // optional model override
	Effort      string            // optional effort level (low, medium, high)
	Prompt      string            // instructions delivered to the agent
	LogPath     string            // host path where agent output is recorded
	Env         map[string]string // key proxy URLs and placeholder tokens (never real keys)
	CustomCmd   string            // shell command of the user's own (prompt on stdin), instead of Agent
	SessionID   string            // optional session/conversation ID for session-first or resume runs
	Resume      bool              // true when resuming an existing session (--resume vs --session-id)
	Tools       []string          // optional tool allow-list (claude --allowedTools; rejected by agy/codex)
	AutoCompact int               // autocompact token threshold (defaults to DefaultAutoCompact)
}

// CommandFor is the shell command that runs an agent's CLI in the repository.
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
	ac := spec.AutoCompact
	if ac <= 0 {
		ac = DefaultAutoCompact
	}
	switch spec.Agent {
	case "claude":
		var sb strings.Builder
		sb.WriteString("claude -p")
		if spec.Prompt != "" && len(spec.Prompt) <= argMaxSafe {
			sb.WriteByte(' ')
			sb.WriteString(shq(spec.Prompt))
		}
		sb.WriteString(" --verbose --output-format stream-json --autocompact ")
		sb.WriteString(strconv.Itoa(ac))
		sb.WriteString(flag("--model", spec.Model))
		sb.WriteString(flag("--effort", spec.Effort))
		if spec.SessionID != "" {
			if spec.Resume || ClaudeSessionExists(spec.SessionID) {
				sb.WriteString(flag("--resume", spec.SessionID))
			} else {
				sb.WriteString(flag("--session-id", spec.SessionID))
			}
		}
		if len(spec.Tools) > 0 {
			sb.WriteString(" --allowedTools")
			for _, t := range spec.Tools {
				sb.WriteByte(' ')
				sb.WriteString(shq(t))
			}
		} else {
			sb.WriteString(" --dangerously-skip-permissions")
		}
		if spec.Prompt != "" && len(spec.Prompt) <= argMaxSafe {
			sb.WriteString(" </dev/null")
		}
		return sb.String()
	case "antigravity":
		var sb strings.Builder
		fmt.Fprintf(&sb, "AGY_CLI_AUTO_COMPACT_OVERRIDE=%d agy --no-server --dangerously-skip-permissions --output-format stream-json", ac)
		sb.WriteString(flag("--model", spec.Model))
		sb.WriteString(flag("--conversation", spec.SessionID))
		sb.WriteString(" --disable-slash-commands -p ")
		if spec.Prompt != "" && len(spec.Prompt) <= argMaxSafe {
			sb.WriteString(shq(spec.Prompt))
			sb.WriteString(" </dev/null")
		} else {
			sb.WriteString(`"$(cat "$pf")" </dev/null`)
		}
		return sb.String()
	case "codex":
		effort := spec.Effort
		if effort != "" {
			effort = "model_reasoning_effort=" + effort // codex refuses --effort
		}
		return "codex exec --dangerously-bypass-approvals-and-sandbox --json" + flag("-m", spec.Model) + flag("-c", effort) + " -"
	case "opencode":
		var sb strings.Builder
		sb.WriteString(`export PWD="$TW_REPO" && opencode run --standalone --format json`)
		sb.WriteString(flag("-m", spec.Model))
		sb.WriteString(flag("--session", spec.SessionID))
		if spec.Prompt != "" {
			if len(spec.Prompt) <= argMaxSafe {
				sb.WriteByte(' ')
				sb.WriteString(shq(spec.Prompt))
				sb.WriteString(" </dev/null")
			} else {
				sb.WriteString(` -f "$pf" 'Follow the instructions in the attached file.' </dev/null`)
			}
		}
		return sb.String()
	case "gemini":
		return "gemini -p '' --yolo --output-format stream-json" + flag("-m", spec.Model)
	}
	return ""
}

// Start launches the agent and returns at once; it runs until it finishes, is
// stopped, or ctx ends.
func Start(ctx context.Context, p box.Provider, b *box.Box, spec LaunchSpec) (box.Agent, error) {
	if s, ok := p.(box.AgentStarter); ok {
		return s.StartAgent(ctx, b, spec.Agent, spec.Model, spec.Effort, spec.Prompt, spec.LogPath)
	}
	if len(spec.Tools) > 0 && (spec.Agent == "antigravity" || spec.Agent == "codex") {
		return nil, &UnsupportedTools{Agent: spec.Agent, Tools: spec.Tools}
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
	// The prompt goes through a file when needed: avoids quoting/ARG_MAX issues
	// and supports CLIs that read stdin late or twice.
	fmt.Fprintf(&sb, "pf=$(mktemp)\ntrap 'rm -f \"$pf\"' EXIT\nprintf '%%s' %s | base64 -d > \"$pf\"\n(%s) < \"$pf\" 2>&1\n",
		shq(base64.StdEncoding.EncodeToString([]byte(spec.Prompt))), command)

	ledgerAgent := spec.Agent
	if strings.TrimSpace(spec.CustomCmd) != "" {
		ledgerAgent = ""
	}
	actx, cancel := context.WithCancel(ctx)
	a := &execAgent{
		logPath: spec.LogPath,
		cancel:  cancel,
		done:    make(chan struct{}),
		ledger:  NewLedger(ledgerAgent),
	}
	lw := &lineWriter{w: logf, onLine: func(line string) {
		a.mu.Lock()
		a.ledger.Feed(line, time.Now())
		a.mu.Unlock()
	}}
	go func() {
		defer close(a.done)
		defer logf.Close()
		defer cancel()
		rc, err := p.Exec(actx, b, sb.String(), nil, lw)
		lw.Flush()
		if err == nil && rc != 0 {
			err = fmt.Errorf("exit %d", rc)
		}
		a.mu.Lock()
		a.exitErr = err
		a.exitCode = rc
		a.ledger.Finish(rc, err, time.Now())
		a.mu.Unlock()
	}()
	return a, nil
}

type execAgent struct {
	logPath  string
	cancel   context.CancelFunc
	done     chan struct{}
	mu       sync.Mutex
	ledger   *Ledger
	exitErr  error
	exitCode int
}

func (a *execAgent) Status() box.AgentStatus {
	running := true
	select {
	case <-a.done:
		running = false
	default:
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	st := box.AgentStatus{
		Running:       running,
		Thought:       a.ledger.Thought,
		Usage:         a.ledger.Usage,
		ContextTokens: a.ledger.ContextTokens,
		LastLineAt:    a.ledger.LastLineAt,
		TypedErr:      a.ledger.TypedErr,
	}
	if running {
		return st
	}
	st.Final = a.ledger.Final
	if a.exitErr != nil || a.ledger.TypedErr != nil {
		st.Failed = true
		switch {
		case a.exitErr != nil:
			st.Err = a.exitErr.Error()
			// "exit 1" alone hides the reason, which the CLI printed last. A
			// login-expiry line is filtered from the live thought as noise, but
			// on failure it is the reason, so it is kept here.
			if why := box.FailureLine(a.ledger.rawLines.String()); why != "" {
				st.Err = why + " (" + st.Err + ")"
			}
		case a.ledger.TypedErr != nil:
			st.Err = a.ledger.TypedErr.Error()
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

type lineWriter struct {
	w      io.Writer
	onLine func(string)
	mu     sync.Mutex
	buf    bytes.Buffer
}

func (lw *lineWriter) Write(p []byte) (int, error) {
	n, err := lw.w.Write(p)
	lw.mu.Lock()
	defer lw.mu.Unlock()
	lw.buf.Write(p[:n])
	for {
		data := lw.buf.Bytes()
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		line := strings.TrimRight(string(data[:i]), "\r")
		lw.buf.Next(i + 1)
		lw.onLine(line)
	}
	return n, err
}

func (lw *lineWriter) Flush() {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	if lw.buf.Len() > 0 {
		line := strings.TrimRight(lw.buf.String(), "\r")
		lw.buf.Reset()
		lw.onLine(line)
	}
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
