package box

import (
	"regexp"
	"strings"
)

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// noisePrefixes are CLI startup banners, deprecation notices and login-expiry
// warnings that coding-agent CLIs emit to stderr before doing real work.
// Showing them on the one-line live board hides actual agent progress.
var noisePrefixes = []string{
	"warning:",
	"deprecated:",
	"note:",
	"tip:",
	"update available",
	"notice:",
}

var noiseSubstrings = []string{
	"this sign-in ends between",
	"code mode (experimental) isn't available",
	"run claude auth login before then",
	"claude_code_experimental_code_mode",
	"your access token could not be refreshed",
	"failed to refresh token",
}

// MeaningfulLine returns the last non-empty, non-banner line of text with ANSI
// escape codes stripped. It returns "" if every line is blank or CLI noise.
func MeaningfulLine(text string) string {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(ansiRe.ReplaceAllString(lines[i], ""))
		if line == "" {
			continue
		}
		if isBannerNoise(line) {
			continue
		}
		return line
	}
	return ""
}

// authFailureSubstrings mark lines saying the CLI's login is no longer valid.
// While an agent runs they are hidden like other banner noise (some CLIs print
// them and then recover), but when the agent fails they are usually the reason,
// and the user has to act on them: sign in again.
// Advance warnings ("this sign-in ends between ...") are not failures.
var authFailureSubstrings = []string{
	"your access token could not be refreshed",
	"failed to refresh token",
	"refresh token has expired",
	"refresh token was already used",
	"token has expired",
	"token expired",
	"session expired",
	"login expired",
	"login has expired",
	"sign in again",
	"sign-in again",
	"log in again",
	"login again",
	"log out and sign in",
	"not logged in",
	"please run /login",
	"please login",
	"please log in",
	"please sign in",
	"re-authenticate",
	"reauthenticate",
}

// IsAuthFailure reports whether a line says the CLI's login expired or is
// missing, so the user must sign in again.
func IsAuthFailure(line string) bool {
	low := strings.ToLower(strings.TrimSpace(ansiRe.ReplaceAllString(line, "")))
	for _, sub := range authFailureSubstrings {
		if strings.Contains(low, sub) {
			return true
		}
	}
	return false
}

// FailureLine returns the line of a failed agent's output that best explains
// the failure: the last line that is either real output or a login failure.
// Unlike MeaningfulLine it keeps login-expiry lines, which are noise while the
// agent works but are the reason when it exits with an error.
func FailureLine(text string) string {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(ansiRe.ReplaceAllString(lines[i], ""))
		if line == "" {
			continue
		}
		if !isBannerNoise(line) || IsAuthFailure(line) {
			return line
		}
	}
	return ""
}

// IsBannerNoise reports whether a single status line is CLI startup noise
// rather than agent progress.
func IsBannerNoise(line string) bool {
	return isBannerNoise(strings.TrimSpace(ansiRe.ReplaceAllString(line, "")))
}

func isBannerNoise(line string) bool {
	if line == "" {
		return true
	}
	// Pure separator lines ("---", "===", "───").
	if strings.Trim(line, "-=_*─━│| ") == "" {
		return true
	}
	low := strings.ToLower(line)
	for _, p := range noisePrefixes {
		if strings.HasPrefix(low, p) {
			return true
		}
	}
	for _, sub := range noiseSubstrings {
		if strings.Contains(low, sub) {
			return true
		}
	}
	return false
}
