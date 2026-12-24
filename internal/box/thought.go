package box

import (
	"regexp"
	"slices"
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
}

// loginExpired is noise while an agent works (some CLIs recover), but the
// reason when it fails.
var loginExpired = []string{
	"your access token could not be refreshed",
	"failed to refresh token",
}

// MeaningfulLine returns the last non-empty, non-banner line of text with ANSI
// escape codes stripped. It returns "" if every line is blank or CLI noise.
func MeaningfulLine(text string) string { return lastLine(text, isBannerNoise) }

// FailureLine is the line of a failed agent's output that says why.
func FailureLine(text string) string {
	return lastLine(text, func(line string) bool {
		return isBannerNoise(line) && !containsAny(strings.ToLower(line), loginExpired)
	})
}

func lastLine(text string, skip func(string) bool) string {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(ansiRe.ReplaceAllString(lines[i], ""))
		if line != "" && !skip(line) {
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
	return containsAny(low, noiseSubstrings) || containsAny(low, loginExpired)
}

func containsAny(s string, subs []string) bool {
	return slices.ContainsFunc(subs, func(sub string) bool { return strings.Contains(s, sub) })
}
