package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// DefaultAutoCompact is the default autocompact token threshold for worker runs.
const DefaultAutoCompact = 150000

// NewSessionID returns a random UUID v4 suitable for claude --session-id.
func NewSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// ClaudeSessionExists reports whether Claude Code already has a transcript
// file for sessionID under $CLAUDE_CONFIG_DIR/projects/*/<id>.jsonl (or ~/.claude).
func ClaudeSessionExists(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		dir = filepath.Join(home, ".claude")
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "projects", "*", sessionID+".jsonl"))
	return len(matches) > 0
}

// EnsureSession creates a session ID for agentName before the first try so a
// retry can resume the same session even if attempt 1 died before printing init.
func EnsureSession(ctx context.Context, p box.Provider, b *box.Box, agentName string) (string, error) {
	switch agentName {
	case "claude":
		return NewSessionID(), nil
	case "antigravity":
		var out bytes.Buffer
		cmd := "cd \"$TW_REPO\" && agy --no-server --output-format stream-json --input-format stream-json </dev/null"
		rc, err := p.Exec(ctx, b, cmd, nil, &out)
		if err != nil {
			return "", err
		}
		if id, perr := ParseSessionID("antigravity", out.String()); perr == nil {
			return id, nil
		} else if rc != 0 {
			return "", ClassifyOutputError("antigravity", out.String(), rc, time.Now())
		} else {
			return "", perr
		}
	case "opencode":
		var out bytes.Buffer
		cmd := "cd \"$TW_REPO\" && export PWD=\"$TW_REPO\" && opencode api --standalone session.create -d '{}'"
		rc, err := p.Exec(ctx, b, cmd, nil, &out)
		if err != nil {
			return "", err
		}
		if id, perr := ParseSessionID("opencode", out.String()); perr == nil {
			return id, nil
		} else if rc != 0 {
			return "", ClassifyOutputError("opencode", out.String(), rc, time.Now())
		} else {
			return "", perr
		}
	default:
		return "", nil
	}
}

// ParseSessionID extracts the session/conversation ID printed by EnsureSession.
func ParseSessionID(agentName, stdout string) (string, error) {
	switch agentName {
	case "antigravity":
		for _, line := range strings.Split(stdout, "\n") {
			var ev struct {
				Event          string `json:"event"`
				ConversationID string `json:"conversation_id"`
			}
			if json.Unmarshal([]byte(strings.TrimSpace(line)), &ev) == nil && ev.Event == "init" && ev.ConversationID != "" {
				return ev.ConversationID, nil
			}
		}
	case "opencode":
		var created struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(stdout)), &created) == nil && created.Data.ID != "" {
			return created.Data.ID, nil
		}
	}
	return "", fmt.Errorf("no %s session id in: %s", agentName, clipMsg(stdout))
}

// CompactCommand returns the shell command to compact an existing session in-box.
func CompactCommand(agentName, sessionID, model string) string {
	if sessionID == "" {
		return ""
	}
	switch agentName {
	case "claude":
		return "claude -p '/compact' --resume " + shq(sessionID) + " --output-format json </dev/null"
	case "antigravity":
		// agy requires explicit --model on /compact so it does not fall back to
		// the user's default model from settings.
		cmd := "agy --no-server --dangerously-skip-permissions --output-format stream-json"
		if model != "" {
			cmd += " --model " + shq(model)
		}
		return cmd + " --conversation " + shq(sessionID) + " -p '/compact' </dev/null"
	case "opencode":
		return `export PWD="$TW_REPO" && opencode api --standalone session.compact --param ` + shq("sessionID="+sessionID) + " -d '{}'"
	default:
		return ""
	}
}

// ContinuationHeader returns the probe-free continuation header for retry
// attempts (attempt >= 2). Attempt <= 1 returns "".
func ContinuationHeader(attempt int) string {
	if attempt <= 1 {
		return ""
	}
	return fmt.Sprintf(
		"Try %d: an earlier try of this job was interrupted. The session keeps whatever that try did, so continue from there and do not redo finished work; if the session is empty, start. The original instructions follow.\n\n",
		attempt,
	)
}

// ContinuePrompt prepends ContinuationHeader(attempt) to prompt.
func ContinuePrompt(prompt string, attempt int) string {
	return ContinuationHeader(attempt) + prompt
}

// SingleShotSpec describes a tool-less, single-shot LLM judgment call on the host.
type SingleShotSpec struct {
	Agent        string // claude (default), codex, opencode, antigravity
	Model        string
	SystemPrompt string
	Prompt       string
	JSONSchema   string // optional JSON schema; uses --max-turns 2 on claude
}

// SingleShotResult is the parsed answer from a single-shot CLI call.
type SingleShotResult struct {
	Text             string
	StructuredOutput json.RawMessage
	Usage            box.Usage
}

// HostCommand builds the argv slice for a clean single-shot host call across
// claude, codex, opencode, and antigravity.
func HostCommand(spec SingleShotSpec) []string {
	ag := spec.Agent
	if ag == "" {
		ag = "claude"
	}
	combined := spec.Prompt
	if spec.SystemPrompt != "" && ag != "claude" {
		combined = spec.SystemPrompt + "\n\n" + spec.Prompt
	}
	switch ag {
	case "claude":
		maxTurns := "1"
		if spec.JSONSchema != "" {
			maxTurns = "2"
		}
		argv := []string{"claude", "-p", spec.Prompt, "--tools", "", "--max-turns", maxTurns, "--strict-mcp-config", "--output-format", "json"}
		if spec.Model != "" {
			argv = append(argv, "--model", spec.Model)
		}
		if spec.SystemPrompt != "" {
			argv = append(argv, "--system-prompt", spec.SystemPrompt)
		}
		if spec.JSONSchema != "" {
			argv = append(argv, "--json-schema", spec.JSONSchema)
		}
		return argv
	case "codex":
		argv := []string{"codex", "exec", "--dangerously-bypass-approvals-and-sandbox", "--json"}
		if spec.Model != "" {
			argv = append(argv, "-m", spec.Model)
		}
		if combined != "" {
			argv = append(argv, combined)
		} else {
			argv = append(argv, "-")
		}
		return argv
	case "opencode":
		argv := []string{"opencode", "run", "--standalone", "--format", "json"}
		if spec.Model != "" {
			argv = append(argv, "-m", spec.Model)
		}
		if combined != "" {
			argv = append(argv, combined)
		}
		return argv
	case "antigravity":
		argv := []string{"agy", "--no-server", "--dangerously-skip-permissions", "--output-format", "stream-json"}
		if spec.Model != "" {
			argv = append(argv, "--model", spec.Model)
		}
		return append(argv, "--disable-slash-commands", "-p", combined)
	default:
		return nil
	}
}

// SingleShotCommand renders HostCommand(spec) as a shell command with stdin closed.
func SingleShotCommand(spec SingleShotSpec) string {
	argv := HostCommand(spec)
	if len(argv) == 0 {
		return ""
	}
	parts := make([]string, len(argv))
	parts[0] = argv[0]
	for i := 1; i < len(argv); i++ {
		parts[i] = shq(argv[i])
	}
	return strings.Join(parts, " ") + " </dev/null"
}

// ParseSingleShot parses stdout from a HostCommand / SingleShotCommand invocation.
func ParseSingleShot(agentName, stdout string) (SingleShotResult, error) {
	if agentName == "" {
		agentName = "claude"
	}
	if agentName == "claude" {
		var res struct {
			IsError          bool            `json:"is_error"`
			Subtype          string          `json:"subtype"`
			Result           string          `json:"result"`
			StructuredOutput json.RawMessage `json:"structured_output"`
			TotalCostUSD     float64         `json:"total_cost_usd"`
			Usage            claudeUsage     `json:"usage"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &res); err != nil {
			return SingleShotResult{}, fmt.Errorf("claude printed no json result: %s", clipMsg(stdout))
		}
		if res.IsError {
			return SingleShotResult{}, ClassifyOutputError("claude", res.Result, 1, time.Now())
		}
		return SingleShotResult{
			Text:             res.Result,
			StructuredOutput: res.StructuredOutput,
			Usage: box.Usage{
				Input:      res.Usage.InputTokens,
				Output:     res.Usage.OutputTokens,
				CacheRead:  res.Usage.CacheReadInputTokens,
				CacheWrite: res.Usage.CacheCreationInputTokens,
				CostUSD:    res.TotalCostUSD,
				UsageKnown: true,
				Turns:      1,
			},
		}, nil
	}
	l := NewLedger(agentName)
	now := time.Now()
	for _, line := range strings.Split(stdout, "\n") {
		l.Feed(line, now)
	}
	if err := l.Finish(0, nil, now); err != nil {
		return SingleShotResult{}, err
	}
	return SingleShotResult{Text: l.Final, Usage: l.Usage}, nil
}
