package agent

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Failure is a typed agent failure that reports whether a retry can succeed.
type Failure interface {
	error
	Retryable() bool
}

// IsRetryable reports whether err is a retryable typed Failure.
func IsRetryable(err error) bool {
	var f Failure
	return errors.As(err, &f) && f.Retryable()
}

// RateLimited means the provider rejected a request due to quota or rate limits.
type RateLimited struct {
	ResetsAt time.Time
	Msg      string
}

func (e *RateLimited) Retryable() bool { return true }
func (e *RateLimited) Error() string {
	if !e.ResetsAt.IsZero() {
		return fmt.Sprintf("rate limited until %s", e.ResetsAt.UTC().Format(time.RFC3339))
	}
	if e.Msg != "" {
		return "rate limited: " + e.Msg
	}
	return "rate limited"
}

// Stalled means the agent produced no stdout lines for longer than the stall limit.
type Stalled struct {
	After time.Duration
	Msg   string
}

func (e *Stalled) Retryable() bool { return true }
func (e *Stalled) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	if e.After > 0 {
		return fmt.Sprintf("stalled with no output for %s", e.After)
	}
	return "agent stalled"
}

// ContextPressure means the session hit or exceeded the context window threshold.
type ContextPressure struct {
	Tokens int
	Msg    string
}

func (e *ContextPressure) Retryable() bool { return true }
func (e *ContextPressure) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	if e.Tokens > 0 {
		return fmt.Sprintf("context pressure at %d tokens", e.Tokens)
	}
	return "context pressure"
}

// AuthExpired means the agent's credentials or subscription session expired.
type AuthExpired struct {
	Msg string
}

func (e *AuthExpired) Retryable() bool { return false }
func (e *AuthExpired) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	return "authentication expired"
}

// CoderNotFound means the agent CLI binary is not installed in the box.
type CoderNotFound struct {
	Agent string
	Msg   string
}

func (e *CoderNotFound) Retryable() bool { return false }
func (e *CoderNotFound) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	if e.Agent != "" {
		return fmt.Sprintf("coder %q not found", e.Agent)
	}
	return "coder not found"
}

// UnsupportedTools means the agent cannot enforce a requested tool allow-list.
type UnsupportedTools struct {
	Agent string
	Tools []string
}

func (e *UnsupportedTools) Retryable() bool { return false }
func (e *UnsupportedTools) Error() string {
	return fmt.Sprintf("%s does not support tool allow-list (%s)", e.Agent, strings.Join(e.Tools, ", "))
}

// CoderCrashed means the agent exited non-zero or terminated without a final result event.
type CoderCrashed struct {
	ExitCode int
	Msg      string
}

func (e *CoderCrashed) Retryable() bool { return true }
func (e *CoderCrashed) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("%s (exit %d)", e.Msg, e.ExitCode)
	}
	return fmt.Sprintf("coder exited with code %d", e.ExitCode)
}

var (
	quotaWords = []string{"resource_exhausted", "quota", "429", "rate limit", "rate_limit", "exhausted your capacity", "too many requests"}
	authWords  = []string{
		"your access token could not be refreshed",
		"failed to refresh token",
		"session has expired",
		"please re-authenticate",
		"invalid api key",
		"authentication failed",
		"unauthorized",
		"not logged in",
	}
	contextWords = []string{"context window", "context_length_exceeded", "prompt is too long", "maximum context length", "contextwindowexceeded"}
	resetAfterRe = regexp.MustCompile(`(?i)resets?\s+(?:in|after)\s+((?:\d+(?:\.\d+)?(?:ns|us|µs|μs|ms|s|m|h))+)`)
)

// ParseRateLimitReset extracts when a rate limit lifts from an error message
// (e.g. agy's "resets after 44m27s" Go duration).
func ParseRateLimitReset(msg string, now time.Time) (time.Time, bool) {
	low := strings.ToLower(msg)
	if !containsAny(low, quotaWords) {
		return time.Time{}, false
	}
	m := resetAfterRe.FindStringSubmatch(msg)
	if len(m) < 2 {
		return time.Time{}, false
	}
	d, err := time.ParseDuration(strings.ReplaceAll(m[1], "μs", "us"))
	if err != nil {
		return time.Time{}, false
	}
	return now.UTC().Add(d), true
}

// ResetFromEpoch converts Claude's epoch-seconds resetsAt value to UTC time.
func ResetFromEpoch(sec float64) time.Time {
	if sec <= 0 {
		return time.Time{}
	}
	whole := int64(sec)
	nsec := int64((sec - float64(whole)) * 1e9)
	return time.Unix(whole, nsec).UTC()
}

// ClassifyOutputError turns raw agent output and exit code into a typed Failure.
func ClassifyOutputError(agentName, msg string, exitCode int, now time.Time) error {
	low := strings.ToLower(msg)
	if containsAny(low, authWords) {
		return &AuthExpired{Msg: clipMsg(msg)}
	}
	if exitCode == 127 || strings.Contains(low, "command not found") || strings.Contains(low, "executable file not found") {
		return &CoderNotFound{Agent: agentName, Msg: clipMsg(msg)}
	}
	if at, ok := ParseRateLimitReset(msg, now); ok {
		return &RateLimited{ResetsAt: at, Msg: clipMsg(msg)}
	}
	if containsAny(low, contextWords) {
		return &ContextPressure{Msg: clipMsg(msg)}
	}
	if containsAny(low, quotaWords) {
		return &RateLimited{Msg: clipMsg(msg)}
	}
	return &CoderCrashed{ExitCode: exitCode, Msg: clipMsg(msg)}
}

func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

func clipMsg(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 400 {
		return s[:400]
	}
	return s
}
