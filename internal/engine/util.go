package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
	"github.com/josephgoksu/TaskWing/v2/internal/proc"
)

// git runs git in dir and returns trimmed stdout.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := gitRaw(ctx, dir, args...)
	return strings.TrimSpace(out), err
}

// hostGit is put in front of every git command on this machine. The engine
// merges and checks out commits that agents wrote, and agents are untrusted
// (PRINCIPLES.md #5): without these, a worker that edits a hook in a repo
// with core.hooksPath set (husky does this) runs code on the host at join,
// and an fsmonitor or ext:: remote could do the same.
var hostGit = []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "protocol.ext.allow=never"}

// gitRaw runs git in dir and returns stdout untouched. Patches need it: a
// binary patch ends with a blank line that git apply requires.
func gitRaw(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append(append([]string(nil), hostGit...), args...)...)
	cmd.Dir = dir
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return out.String(), ctx.Err()
		}
		return out.String(), withDetail(fmt.Errorf("git %s: %w", strings.Join(args, " "), err), errb.String())
	}
	return out.String(), nil
}

// withDetail adds a command's own words to its error, and nothing when it
// printed none (an error ending in ": " reads as cut off).
func withDetail(err error, detail string) error {
	if detail = strings.TrimSpace(detail); detail == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, detail)
}

// Run folders hold prompts, agent output and bundles of the user's code:
// readable by the user only.
const (
	dirPerm  = 0o700
	filePerm = 0o600
)

// hostAgentTimeout caps one lead, exam or hunter session.
const hostAgentTimeout = 30 * time.Minute

// hostAgent runs a coding agent on this machine (the lead or the exam
// session). The command is a shell command; the prompt arrives on stdin.
func hostAgent(parent context.Context, command, dir, prompt, logPath string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, hostAgentTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", command)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(prompt)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := runGroup(ctx, cmd)
	if logPath != "" {
		_ = os.WriteFile(logPath, []byte("$ "+command+"\n--- prompt\n"+prompt+"\n--- stdout\n"+out.String()+"\n--- stderr\n"+errb.String()), filePerm)
	}
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && parent.Err() == nil {
			return out.String(), fmt.Errorf("ran over %s and was stopped", dur(hostAgentTimeout))
		}
		if parent.Err() != nil {
			return out.String(), parent.Err()
		}
		// Only the CLI's own words: a plan that mentions a /login route must
		// not read as a logged-out CLI.
		if strings.Contains(errb.String(), "Not logged in") || strings.Contains(errb.String(), "Please run /login") {
			return out.String(), errNotLoggedIn
		}
		return out.String(), withDetail(err, lastLines(errb.String()+out.String(), 5))
	}
	return out.String(), nil
}

// runGroup runs cmd in its own process group and stops whatever it leaves
// behind, so nothing outlives it on this machine. Exit 0 with a leftover child
// holding the output open counts as done.
func runGroup(ctx context.Context, cmd *exec.Cmd) error {
	proc.Group(cmd)
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil {
		err = nil
	}
	_ = proc.Kill(cmd)
	return err
}

// events is the run's append-only log (~/.taskwing/runs/<id>/events.jsonl).
type events struct {
	mu sync.Mutex
	f  *os.File
}

func openEvents(dir string) (*events, error) {
	f, err := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, filePerm)
	if err != nil {
		return nil, err
	}
	return &events{f: f}, nil
}

func (e *events) log(kind string, fields map[string]any) {
	_ = e.write(kind, fields, false)
}

// logSync writes an event and flushes it to stable storage before returning.
// Used before every card dispatch so a crash never leaves an unrecorded box
// (PRINCIPLES.md #6, FEATURES P1).
func (e *events) logSync(kind string, fields map[string]any) error {
	return e.write(kind, fields, true)
}

func (e *events) write(kind string, fields map[string]any, syncDisk bool) error {
	if e == nil {
		return nil
	}
	m := map[string]any{"ts": time.Now().UTC().Format(time.RFC3339), "event": kind}
	for k, v := range fields {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.f.Write(append(b, '\n')); err != nil || !syncDisk {
		return err
	}
	return e.f.Sync()
}

func (e *events) close() {
	if e != nil {
		e.f.Close()
	}
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// The colon is required, so a line that starts with "PROOFREAD" is not a proof.
var proofRe = regexp.MustCompile(`(?m)^\s*\**PROOF\**\s*:\**\s*(.+)$`)

// proofLine pulls the agent's "PROOF: ..." line out of its final answer.
func proofLine(final string) string {
	m := proofRe.FindAllStringSubmatch(final, -1)
	if len(m) == 0 {
		return ""
	}
	return strings.TrimSpace(strings.Trim(m[len(m)-1][1], "*"))
}

// secretPatterns find credentials that must never be in a box. push marks
// those that let an agent push as the user. Values are never printed.
var secretPatterns = []struct {
	name string
	push bool
	re   *regexp.Regexp
}{
	{"GitHub token", true, regexp.MustCompile(`\b(ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}`)},
	{"GitHub fine-grained token", true, regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`)},
	{"GitHub token variable", true, regexp.MustCompile(`(?m)^(GH_TOKEN|GITHUB_TOKEN)=\S+`)},
	{"gh login", true, regexp.MustCompile(`oauth_token:\s*\S+`)},
	{"saved git login", true, regexp.MustCompile(`(?m)^https?://[^\s:/]+:[^\s@/]+@|^TW_NETRC .*\bpassword\s+\S`)},
	// An SSH key lets an agent push over SSH without any token. (Not
	// SSH_AUTH_SOCK: the scan runs over boat ssh, whose own session may
	// forward the user's agent, which the agent process never gets.)
	{"SSH key", true, regexp.MustCompile(`(?m)^TW_SSH_KEY=\S+`)},
	{"Anthropic API key", false, regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{16,}`)},
	{"OpenAI API key", false, regexp.MustCompile(`\bsk-(proj|svcacct|admin)-[A-Za-z0-9_-]{32,}|\bsk-[A-Za-z0-9]{32,}`)},
	{"OpenRouter API key", false, regexp.MustCompile(`\bsk-or-[A-Za-z0-9_-]{32,}`)},
	{"Gemini API key", false, regexp.MustCompile(`\bAIza[A-Za-z0-9_-]{35}`)},
	{"AWS secret key", false, regexp.MustCompile(`AWS_SECRET_ACCESS_KEY=\S+`)},
}

func canPush(name string) bool {
	for _, p := range secretPatterns {
		if p.name == name {
			return p.push
		}
	}
	return false
}

const secretScanScript = `env 2>/dev/null; for f in ~/.git-credentials ~/.config/gh/hosts.yml; do cat "$f" 2>/dev/null; echo; done; sed 's/^/TW_NETRC /' ~/.netrc 2>/dev/null; for k in ~/.ssh/id_*; do case "$k" in *.pub) ;; *) [ -f "$k" ] && echo "TW_SSH_KEY=$k";; esac; done; true`

// scanBox splits a box's scan into leaks and the expected agent logins (for
// Claude Code CLAUDE_CODE_OAUTH_TOKEN, for Codex OPENAI_API_KEY: box.AgentLogins).
// Expected login variables are ignored unless their value matches a push
// credential, which is always reported. Key-proxy placeholders (tw-proxy-*)
// are never real credentials and are ignored.
func scanBox(text string, agents ...string) (leaks []string, agentLogin bool) {
	var logins, rest []string
	for _, a := range agents {
		logins = append(logins, box.AgentLogins[a]...)
	}
	for _, line := range strings.Split(text, "\n") {
		name, val, hasEq := strings.Cut(line, "=")
		if hasEq && strings.HasPrefix(val, "tw-proxy-") {
			continue
		}
		if hasEq && slices.Contains(logins, name) {
			if slices.ContainsFunc(findSecrets(val), canPush) {
				rest = append(rest, val)
			} else if val != "" {
				agentLogin = true
			}
			continue
		}
		rest = append(rest, line)
	}
	return findSecrets(strings.Join(rest, "\n")), agentLogin
}

func findSecrets(text string) []string {
	var found []string
	for _, p := range secretPatterns {
		if p.re.MatchString(text) {
			found = append(found, p.name)
		}
	}
	return found
}

func dur(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm %02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
}

// truncate puts s on one line of at most n characters, without the escape
// codes an agent may print (they would drive the user's terminal).
func truncate(s string, n int) string {
	s = strings.Map(func(c rune) rune {
		if unicode.IsControl(c) && !unicode.IsSpace(c) {
			return -1
		}
		return c
	}, ansiRe.ReplaceAllString(s, ""))
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// safeName shows a file name an agent chose. git -z hands names over raw, so
// a name may hold a newline (which restyles the pull request text) or an
// escape sequence (which drives the terminal); such a name is shown quoted.
func safeName(f string) string {
	if strings.IndexFunc(f, unicode.IsControl) >= 0 {
		return strconv.Quote(f)
	}
	return f
}

// splitNUL splits the output of a git command run with -z.
func splitNUL(s string) []string {
	var out []string
	for _, f := range strings.Split(s, "\x00") {
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}
