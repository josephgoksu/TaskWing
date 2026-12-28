// Package box runs work in sandboxes. A Provider creates boxes, runs shell
// scripts in them, starts one coding agent per box and destroys them.
package box

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/josephgoksu/TaskWing/v2/internal/proc"
)

// Defaults for the agent in a boat box. The engine's flags show the same values.
// They apply to Claude Code only: other agents use the model and effort chosen
// for them on the boat dashboard unless a run names its own.
const (
	DefaultAgent  = "claude"
	DefaultModel  = "opus-5-5"
	DefaultEffort = "medium"
)

// Agents are the coding agents TaskWing can drive. Which of them run in a box
// depends on the provider (Provider.Agents).
var Agents = []string{"claude", "codex", "opencode", "gemini", "antigravity", "pi", "prime", "kimi", "mistral"}

// cliAgents run from their own CLI inside a box; internal/agent knows how.
var cliAgents = []string{"claude", "codex", "opencode", "gemini", "antigravity"}

// KnownAgent reports whether name is one of Agents.
func KnownAgent(name string) bool { return slices.Contains(Agents, name) }

// AgentLogins are the environment variables that hold each agent's own login
// in a box. The secret scan expects them: an agent cannot run without its
// login. Any other credential in a box is a leak.
var AgentLogins = map[string][]string{
	"claude":      {"CLAUDE_CODE_OAUTH_TOKEN"},
	"codex":       {"OPENAI_API_KEY", "CODEX_API_KEY"},
	"opencode":    {"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "OPENROUTER_API_KEY"},
	"gemini":      {"GEMINI_API_KEY", "GOOGLE_API_KEY"},
	"antigravity": {"GEMINI_API_KEY", "GOOGLE_API_KEY", "ANTIGRAVITY_API_KEY"},
	"pi":          {"ANTHROPIC_API_KEY", "OPENAI_API_KEY"},
	"prime":       {"ANTHROPIC_API_KEY", "OPENAI_API_KEY"},
	"kimi":        {"MOONSHOT_API_KEY", "KIMI_API_KEY"},
	"mistral":     {"MISTRAL_API_KEY"},
}

// Box is one sandbox.
type Box struct {
	ID      string
	Name    string
	RepoDir string // where the repository lives inside the box, as the box's shell sees it
	dir     string // local provider only
}

// Usage is normalized token, cost, and tool-activity accounting for one agent run.
type Usage struct {
	Input        int
	Output       int
	CacheRead    int
	CacheWrite   int
	CostUSD      float64
	UsageKnown   bool
	Turns        int
	ToolCalls    int
	ToolFailures int
}

// TotalTokens returns input + output + cache read + cache write.
func (u Usage) TotalTokens() int { return u.Input + u.Output + u.CacheRead + u.CacheWrite }

// AgentStatus is what the engine knows about a running agent.
type AgentStatus struct {
	Running       bool
	Failed        bool
	Thought       string // the agent's last action, short
	Final         string // the agent's final answer text
	Err           string
	Usage         Usage     // normalized token/cost/turn/tool accounting
	ContextTokens int       // latest turn's input+cache context size
	LastLineAt    time.Time // time of the most recent stdout line
	TypedErr      error     // typed failure when known (see internal/agent)
}

// Agent is one coding agent working in a box.
type Agent interface {
	Status() AgentStatus
	Stop()
}

// Provider is a sandbox provider.
type Provider interface {
	Name() string
	// Sandboxed is false when the provider gives no isolation (local test mode).
	Sandboxed() bool
	// Agents are the coding agents that can run in this provider's boxes.
	Agents() []string
	// Check finds a setup problem before a run spends time and tokens on a plan.
	Check(ctx context.Context) error
	Create(ctx context.Context, name string) (*Box, error)
	// Exec runs a bash script in the box. stdin may be nil. It returns the script's exit code.
	Exec(ctx context.Context, b *Box, script string, stdin io.Reader, stdout io.Writer) (int, error)
	Destroy(ctx context.Context, b *Box) error
	// List returns boxes whose name starts with prefix.
	List(ctx context.Context, prefix string) ([]Box, error)
}

// The optional capabilities of a provider (PRINCIPLES.md #1) are interfaces:
// the engine asks for one and falls back when the provider lacks it.

// AgentStarter runs agents itself (boat prompt). Without it the agent's own
// CLI runs in the box over Exec.
type AgentStarter interface {
	StartAgent(ctx context.Context, b *Box, agent, model, effort, prompt, logPath string) (Agent, error)
}

// HostReacher has boxes that can reach this machine, so the key proxy works:
// listen on listen, and boxes find it at host.
type HostReacher interface {
	HostAddr() (listen, host string)
}

// Preparer has work to do once before the first box, such as building an image.
type Preparer interface {
	Prepare(ctx context.Context, out io.Writer) error
}

// BrowserPreparer puts a browser into the boxes it creates from then on. It is
// called at most once per run, before the first cards of which one needs a
// browser are built or repaired. On an error the boxes stay as they were.
type BrowserPreparer interface {
	PrepareBrowser(ctx context.Context, out io.Writer) error
}

// runCLI runs a provider's CLI and returns its stdout. An error carries the
// first line of what it printed.
func runCLI(ctx context.Context, bin string, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	proc.Group(cmd)
	cmd.Stdin = stdin
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		// %w: doctor tells a missing CLI (exec.Error) from a failed call.
		return out.Bytes(), fmt.Errorf("%s %s: %w%s", filepath.Base(bin), args[0], err, detail(errb.String()+" "+out.String()))
	}
	return out.Bytes(), nil
}

// ends keeps the start and the end of what a script writes to stderr, where
// the reasons are. All of it could fill this machine's memory: a box is hostile.
type ends struct{ head, tail []byte }

const endsMax = 64 << 10 // bytes of each

func (e *ends) Write(p []byte) (int, error) {
	keep := p[:min(len(p), endsMax-len(e.head))]
	e.head = append(e.head, keep...)
	e.tail = append(e.tail, p[len(keep):]...)
	if over := len(e.tail) - endsMax; over > 0 {
		e.tail = append(e.tail[:0], e.tail[over:]...)
	}
	return len(p), nil
}

func (e *ends) String() string { return string(e.head) + string(e.tail) }

// exitCode splits how a script ended into its exit code and a failure to run
// it at all.
func exitCode(what string, err error, stderr string) (int, error) {
	var ee *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay): // done, but a child kept the output open
		return 0, nil
	case errors.As(err, &ee):
		return ee.ExitCode(), nil
	}
	return -1, fmt.Errorf("%s: %w%s", what, err, detail(stderr))
}

// firstLine returns the first line of s, at most 200 bytes, cut on a rune
// boundary so an error message never ends in a broken UTF-8 sequence.
func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) > 200 {
		i := 200
		for i > 0 && !utf8.RuneStart(s[i]) {
			i--
		}
		s = s[:i]
	}
	return s
}

// detail formats the first line of s as ": line", or "" when there is none,
// so an error never ends in a dangling ": ".
func detail(s string) string {
	if l := firstLine(s); l != "" {
		return ": " + l
	}
	return ""
}
