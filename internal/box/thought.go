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
