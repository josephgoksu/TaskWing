// Package box runs work in sandboxes. A Provider creates boxes, runs shell
// scripts in them, starts one coding agent per box and destroys them.
package box

import (
	"context"
	"io"
	"strings"
	"unicode/utf8"
)

// Defaults for the agent in a boat box. The engine's flags show the same values.
// They apply to Claude Code only: other agents use the model and effort chosen
// for them on the boat dashboard unless a run names its own.
const (
	DefaultAgent  = "claude"
	DefaultModel  = "opus-5-5"
	DefaultEffort = "medium"
)

// Agents are the coding agents TaskWing can drive.
var Agents = []string{"claude", "codex", "opencode", "gemini", "antigravity", "pi", "prime", "kimi", "mistral"}

// KnownAgent reports whether name is one of Agents.
func KnownAgent(name string) bool {
	for _, a := range Agents {
		if a == name {
			return true
		}
	}
	return false
}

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

// Capabilities declares optional features a Box provider supports
// (PRINCIPLES.md #1). The core falls back cleanly when a capability is false.
type Capabilities struct {
	Sandboxed   bool // true when the box isolates filesystem/credentials from the host
	Copy        bool // true when the provider implements Copier natively
	NativeAgent bool // true when StartAgent uses a provider-managed agent harness (e.g. boat prompt)
	HostNetwork bool // true when containers can reach the host key proxy (e.g. host.docker.internal)
}

// Copier is an optional capability for providers that copy files directly into
// or out of a box without base64 over Exec.
type Copier interface {
	CopyIn(ctx context.Context, b *Box, hostPath, boxPath string) error
	CopyOut(ctx context.Context, b *Box, boxPath, hostPath string) error
}

// CapabilityReporter is optionally implemented by providers to declare their
// Capabilities.
type CapabilityReporter interface {
	Caps() Capabilities
}

// CapsOf returns the declared capabilities of p, with safe defaults when p
// does not implement CapabilityReporter.
func CapsOf(p Provider) Capabilities {
	if cr, ok := p.(CapabilityReporter); ok {
		return cr.Caps()
	}
	return Capabilities{Sandboxed: p.Sandboxed(), NativeAgent: true}
}

// Box is one sandbox.
type Box struct {
	ID      string
	Name    string
	RepoDir string // where the repository lives inside the box, as the box's shell sees it
	dir     string // local provider only
}

// AgentStatus is what the engine knows about a running agent.
type AgentStatus struct {
	Running bool
	Failed  bool
	Thought string // the agent's last action, short
	Final   string // the agent's final answer text
	Err     string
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
	Create(ctx context.Context, name string) (*Box, error)
	// Exec runs a bash script in the box. stdin may be nil. It returns the script's exit code.
	Exec(ctx context.Context, b *Box, script string, stdin io.Reader, stdout io.Writer) (int, error)
	StartAgent(ctx context.Context, b *Box, prompt, logPath string) (Agent, error)
	Destroy(ctx context.Context, b *Box) error
	// List returns boxes whose name starts with prefix.
	List(ctx context.Context, prefix string) ([]Box, error)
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
