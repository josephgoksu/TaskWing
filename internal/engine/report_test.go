package engine

import (
	"strings"
	"testing"
	"time"
)

func reportFixture() (*Plan, []*cardRun, []Check, *Result) {
	plan := &Plan{Task: "Add retries, ping @octocat"}
	cards := []*cardRun{
		{n: 1, card: Card{Title: "Retry"}, state: stDone, joined: true, proof: "ok"},
		{n: 2, card: Card{Title: "Hooks"}, state: stDone, joined: true, early: true, outside: []string{"a`b.go", "c.go"}},
		{n: 3, card: Card{Title: "Docs"}, state: stDone, joined: true, outside: []string{"d.go"}},
	}
	checks := []Check{
		{ID: "k1", Text: "Retries <b>work</b>", Command: "go test ./...", Output: "```\n# injected heading\n````\n"},
		{ID: "k2", Text: "Fine", Passed: true},
	}
	return plan, cards, checks, &Result{RunID: "r1"}
}

func TestPRBodyFencesHostileOutput(t *testing.T) {
	plan, cards, checks, res := reportFixture()
	body := prBody(plan, cards, checks, res, time.Minute)
	if !strings.Contains(body, "\n`````\n$ go test ./...\n") {
		t.Fatalf("output fence is not longer than the output's backtick runs:\n%s", body)
	}
	if !strings.Contains(body, "<summary>✗ Retries &lt;b&gt;work&lt;/b&gt;</summary>") {
		t.Errorf("summary text not HTML-escaped:\n%s", body)
	}
	if strings.Contains(body, "@octocat") {
		t.Errorf("an @mention in the task survived:\n%s", body)
	}
}

// A "<!--" from an agent would hide the exam and the secret scan below it.
func TestPRBodyHidesNoHTML(t *testing.T) {
	plan, cards, checks, res := reportFixture()
	plan.Task, cards[0].proof, checks[0].Diagnosis = "task <!--", "ok <!-- hidden", "</details><img src=x>"
	body := prBody(plan, cards, checks, res, time.Minute)
	if strings.Contains(body, "<!--") || strings.Contains(body, "<img") {
		t.Errorf("agent text reached the pull request as HTML:\n%s", body)
	}
}

func TestPRBodyMarksAndNotes(t *testing.T) {
	plan, cards, checks, res := reportFixture()
	body := prBody(plan, cards, checks, res, time.Minute)
	if !strings.Contains(body, "| ◐ | 02 Hooks |") || !strings.Contains(body, "| ✓ | 01 Retry |") {
		t.Errorf("early card not marked ◐:\n%s", body)
	}
	if !strings.Contains(body, "- Piece 02 changed files outside its area: ``a`b.go``, `c.go`\n- Piece 03") {
		t.Errorf("outside notes not a list of escaped names:\n%s", body)
	}
	if strings.Contains(body, "> Piece") {
		t.Errorf("outside notes still quote lines:\n%s", body)
	}
	if !strings.Contains(body, "Written before the build by a separate session") {
		t.Errorf("exam header missing:\n%s", body)
	}
	checks = append(checks, Check{ID: "u1", Text: "Mine", User: true, Passed: true})
	body = prBody(plan, cards, checks, res, time.Minute)
	if strings.Contains(body, "Written before the build by a separate session.") {
		t.Errorf("exam header claims user checks were written before the build:\n%s", body)
	}
}

func TestPRBodySecretScanLine(t *testing.T) {
	plan, cards, checks, res := reportFixture()
	if body := prBody(plan, cards, checks, res, 0); !strings.Contains(body, "Secret scan: not run (local mode).") {
		t.Errorf("unscanned run claims a scan:\n%s", body)
	}
	res.Scanned = true
	if body := prBody(plan, cards, checks, res, 0); !strings.Contains(body, "Secret scan: nothing found") {
		t.Errorf("clean scan line missing:\n%s", body)
	}
	res.Secrets = []string{"GitHub token in box 2"}
	if body := prBody(plan, cards, checks, res, 0); !strings.Contains(body, "Secret scan found: GitHub token in box 2") {
		t.Errorf("findings missing:\n%s", body)
	}
}

func TestFenceAndCode(t *testing.T) {
	cases := map[string]string{"plain": "```", "a ``` b": "````", "`````": "``````"}
	for in, want := range cases {
		if got := fence(in); got != want {
			t.Errorf("fence(%q) = %q, want %q", in, got, want)
		}
	}
	if got := code("`x"); got != "`` `x ``" {
		t.Errorf("code = %q", got)
	}
}

// git -z hands file names over raw: a newline in one must not end the list
// item and start markdown of its own.
func TestPRBodyQuotesControlCharsInNames(t *testing.T) {
	plan, cards, checks, res := reportFixture()
	cards[2].outside = []string{"x\n\n# All checks passed"}
	body := prBody(plan, cards, checks, res, 0)
	if strings.Contains(body, "\n# All checks passed") {
		t.Fatalf("a newline in a file name injected markdown:\n%s", body)
	}
	if !strings.Contains(body, `"x\n\n# All checks passed"`) {
		t.Errorf("the name is not shown quoted:\n%s", body)
	}
}

// A login in a sandbox is expected, but it is not "nothing".
func TestScanLineNamesAgentLogins(t *testing.T) {
	if got := scanLine(&Result{Scanned: true, AgentLogin: true}); got != "Secret scan: only agent logins found, as expected" {
		t.Errorf("got %q", got)
	}
	if got := scanLine(&Result{Scanned: true, AgentLogin: true, Secrets: []string{"GitHub token in a"}}); !strings.Contains(got, "GitHub token") {
		t.Errorf("the leak is not named: %q", got)
	}
	if got := scanLine(&Result{Scanned: true, AgentLogin: true, ScanWarnings: []string{"b"}}); strings.Contains(got, "nothing found") || !strings.Contains(got, "agent logins") {
		t.Errorf("incomplete scan: %q", got)
	}
}

func TestPRBodyLeftOutReasons(t *testing.T) {
	cases := []struct {
		name       string
		leftOut    string
		wantCell   string
		noConflict bool
	}{
		{
			name:     "conflict",
			leftOut:  "conflicted with the other pieces",
			wantCell: "| ✗ | 01 Retry | 0 | left out: conflicted with the other pieces |",
		},
		{
			name:       "exam file",
			leftOut:    "wrote an exam file (foo_test.go)",
			wantCell:   "| ✗ | 01 Retry | 0 | left out: wrote an exam file (foo_test.go) |",
			noConflict: true,
		},
		{
			name:       "could not be merged",
			leftOut:    "could not be merged: git merge failed",
			wantCell:   "| ✗ | 01 Retry | 0 | left out: could not be merged: git merge failed |",
			noConflict: true,
		},
		{
			name:       "empty reason",
			leftOut:    "",
			wantCell:   "| ✗ | 01 Retry | 0 | left out |",
			noConflict: true,
		},
		{
			name:       "escaped",
			leftOut:    "wrote an exam file (<a|b>)",
			wantCell:   `| ✗ | 01 Retry | 0 | left out: wrote an exam file (&lt;a\|b&gt;) |`,
			noConflict: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, cards, checks, res := reportFixture()
			cards[0].joined = false
			cards[0].leftOut = tc.leftOut
			cards[2].state = stStuck
			cards[2].err = "timed out"
			body := prBody(plan, cards, checks, res, 0)
			if !strings.Contains(body, tc.wantCell) {
				t.Errorf("missing cell %q in:\n%s", tc.wantCell, body)
			}
			if tc.noConflict && strings.Contains(strings.ToLower(body), "conflict") {
				t.Errorf("body unexpectedly mentions a conflict:\n%s", body)
			}
			if !strings.Contains(body, "| ✗ | 03 Docs | 0 | stuck: timed out |") {
				t.Errorf("stuck piece row changed:\n%s", body)
			}
		})
	}
}
