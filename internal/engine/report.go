package engine

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// openPR pushes the joined branch from this machine and opens a draft pull
// request. GitHub credentials never enter a box.
func (r *runner) openPR(ctx context.Context, plan *Plan, cards []*cardRun, checks []Check, res *Result, rec *Receipt) (string, error) {
	r.ui.say("  Pushing %s from this machine...", res.Branch)
	// A resumed run made the branch again; the lease refuses to overwrite
	// anything pushed there by someone else.
	if _, err := git(ctx, r.root, "push", "-q", "-u", "--force-with-lease", "origin", res.Branch); err != nil {
		return "", fmt.Errorf("push failed: %w", err)
	}
	if err := r.uploadShots(ctx, res); err != nil {
		return "", err
	}
	body := prBody(plan, cards, checks, res, time.Since(r.start)) + notesSection(rec.Notes, cards) + prReceiptSection(rec)
	bodyPath := filepath.Join(r.dir, "pr-body.md")
	if err := os.WriteFile(bodyPath, []byte(body), 0o600); err != nil {
		return "", fmt.Errorf("could not write the pull request text: %w", err)
	}
	title := plan.Task
	fixed := slices.DeleteFunc(slices.Clone(cards), func(c *cardRun) bool { return c.card.Why == "" || !c.joined })
	if len(fixed) > 0 { // a hunt: its task is only "find bugs in ..."
		title = fmt.Sprintf("Fix %d %s: %s", len(fixed), plural(len(fixed), "bug", "bugs"), fixed[0].card.Title)
	}
	title = noMention(truncate(title, 70))
	cmd := exec.CommandContext(ctx, "gh", "pr", "create", "--draft", "--base", r.meta.Branch, "--head", res.Branch, "--title", title, "--body-file", bodyPath)
	cmd.Dir = r.root
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", withDetail(fmt.Errorf("branch %s is pushed, but gh pr create failed: %w", res.Branch, err), lastLines(errb.String(), 3))
	}
	return strings.TrimSpace(lastLines(out.String(), 1)), nil
}

// prBody is the pull request text: what was asked, who built what, and the exam.
// The task, titles and check output come from agents and worker code, so
// everything is escaped: unescaped they can break the layout, hide text in
// HTML, or @mention people from our PR.
func prBody(plan *Plan, cards []*cardRun, checks []Check, res *Result, took time.Duration) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Task\n\n%s\n\n", plain(plan.Task))
	fmt.Fprintf(&b, "**Exam: %d of %d checks passed** · %d %s · %s\n\n", countPassed(checks), len(checks), len(cards), plural(len(cards), "piece", "pieces"), dur(took))
	b.WriteString(pageSection(plan, res))

	if len(cards) > 0 && cards[0].card.Why != "" { // a hunt: every piece is a bug
		b.WriteString("## Bugs\n\nEach one was proven by a test that failed on the old code. The fixers never saw those tests.\n\n| | Where | What went wrong |\n|---|---|---|\n")
		for _, cr := range cards {
			fmt.Fprintf(&b, "| %02d | %s | %s |\n", cr.n, code(noMention(strings.ReplaceAll(truncate(cr.card.Where, 160), "|", "\\|"))), cell(cr.card.Why))
		}
		b.WriteString("\n")
	}
	b.WriteString("## Pieces\n\n| | Piece | Files | Proof |\n|---|---|---|---|\n")
	for _, cr := range cards {
		mark := "✓"
		proof := cr.proof
		switch {
		case cr.state != stDone:
			mark, proof = "✗", "stuck: "+cr.err
		case !cr.joined:
			mark, proof = "✗", "left out"
			if cr.leftOut != "" {
				proof = "left out: " + cr.leftOut
			}
		case cr.early:
			mark = "◐" // stopped before it said it was done
		}
		fmt.Fprintf(&b, "| %s | %02d %s | %d | %s |\n", mark, cr.n, cell(cr.card.Title), len(cr.files), cell(proof))
	}
	b.WriteString("\n")
	// A list, not "> " lines: consecutive quote lines merge into one paragraph.
	outside := false
	for _, cr := range cards {
		if len(cr.outside) == 0 {
			continue
		}
		files := make([]string, len(cr.outside))
		for i, f := range cr.outside {
			files[i] = code(noMention(safeName(f)))
		}
		fmt.Fprintf(&b, "- Piece %02d changed files outside its area: %s\n", cr.n, strings.Join(files, ", "))
		outside = true
	}
	if outside {
		b.WriteString("\n")
	}

	by := "Written before the build by a separate session. The builders never saw it."
	if slices.ContainsFunc(checks, func(c Check) bool { return c.User }) {
		by = "Written by separate sessions: most checks before the build, the ones you added during it. The builders never saw any of it."
	}
	b.WriteString("## Exam\n\n" + by + "\n\n| | Check |\n|---|---|\n")
	for _, c := range checks {
		mark := "✓"
		if !c.Passed {
			mark = "✗"
		}
		fmt.Fprintf(&b, "| %s | %s |\n", mark, cell(c.Text))
	}
	for _, c := range checks {
		if !c.Passed {
			out := "$ " + c.Command + "\n" + c.Output
			f := fence(out)
			// One line: a blank line in the text would end the HTML block.
			summary := strings.Join(strings.Fields(c.Text), " ")
			if c.Ruling != "" {
				summary += " [ruling: " + c.Ruling + "]"
			}
			diag := ""
			if c.Diagnosis != "" {
				diag = "\n" + plain(c.Diagnosis) + "\n"
			}
			fmt.Fprintf(&b, "\n<details><summary>✗ %s</summary>\n%s\n%s\n%s\n%s\n</details>\n", plain(summary), diag, f, out, f)
		}
	}
	b.WriteString(reviewSection(res.Review))
	fmt.Fprintf(&b, "\n%s.\n\nRun %s\n", plain(scanLine(res)), res.RunID)
	return b.String()
}

// scanLine says what the secret scan of the boxes found.
func scanLine(res *Result) string {
	missed, found, where := "", "nothing found", " in any sandbox"
	if res.AgentLogin {
		found, where = "only agent logins found", ", as expected"
	}
	if len(res.ScanWarnings) > 0 {
		missed = " (could not scan: " + strings.Join(res.ScanWarnings, ", ") + ")"
	}
	switch {
	case !res.Scanned:
		return "Secret scan: not run (local mode)"
	case len(res.Secrets) > 0:
		return "Secret scan found: " + strings.Join(res.Secrets, "; ") + missed
	case missed != "":
		return "Secret scan: incomplete" + missed + "; " + found + " in the other sandboxes"
	}
	return "Secret scan: " + found + where
}

func cell(s string) string {
	return inTable(truncate(s, 160))
}

// inTable keeps agent text in its table cell. The backslash too: in "\|" it
// would escape the escape, and the pipe would end the cell.
func inTable(s string) string {
	return strings.NewReplacer("\\", "\\\\", "|", "\\|").Replace(plain(s))
}

// plain shows agent text as text: a "<!--" in it would hide the exam and the
// secret scan below it from the reviewer.
func plain(s string) string {
	return noMention(strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s))
}

// noMention stops @name in agent text from pinging people: a zero-width
// joiner after the @ keeps the text readable but breaks the mention.
func noMention(s string) string {
	return strings.ReplaceAll(s, "@", "@\u200d")
}

// longestRun is the longest run of backticks in s.
func longestRun(s string) int {
	most, n := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == '`' {
			n++
			most = max(most, n)
		} else {
			n = 0
		}
	}
	return most
}

// fence returns a code fence longer than any backtick run in s, so output
// containing ``` cannot close the block and turn the rest into markdown.
func fence(s string) string {
	return strings.Repeat("`", max(3, longestRun(s)+1))
}

// code wraps s in an inline code span that its own backticks cannot end.
func code(s string) string {
	t := strings.Repeat("`", longestRun(s)+1)
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") {
		s = " " + s + " "
	}
	return t + s + t
}

func prReceiptSection(rec *Receipt) string {
	var b strings.Builder
	b.WriteString("\n<details><summary>Receipt</summary>\n\n")
	fmt.Fprintf(&b, "- Provider: `%s` · Total: `%.1fs`", rec.Provider, rec.DurationSec)
	if rec.RepairRounds > 0 {
		fmt.Fprintf(&b, " · Repairs: `%d` (initial exam %d/%d → final %d/%d)", rec.RepairRounds, rec.InitialPassed, rec.Total, rec.Passed, rec.Total)
	}
	if rec.ResolvedConfl > 0 {
		fmt.Fprintf(&b, " · Conflicts resolved: `%d`", rec.ResolvedConfl)
	}
	if rec.InputTokens > 0 || rec.OutputTokens > 0 {
		fmt.Fprintf(&b, " · Tokens: `%d in / %d out` (~$%.2f)", rec.InputTokens, rec.OutputTokens, rec.EstimatedUSD)
	}
	b.WriteString("\n\n| Piece | Agent | Model | Duration | Files |\n|---|---|---|---:|---:|\n")
	for _, c := range rec.Cards {
		mod := c.Model
		if mod == "" {
			mod = "default"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %.1fs | %d |\n", cell(c.Title), cell(c.Agent), cell(mod), c.DurationSec, c.Files)
	}
	b.WriteString("\n</details>\n")
	return b.String()
}
