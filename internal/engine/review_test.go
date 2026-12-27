//go:build !windows

package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// reviewExam writes the exam: both pieces' files exist, and a.txt does not say "broken".
const reviewExam = `echo true > taskwing_exam.sh
echo '{"checks":[{"text":"a is there","command":"test -f a.txt"},{"text":"b is there","command":"test -f b.txt"},{"text":"a is not broken","command":"! grep -q broken a.txt"}]}'`

// reviewAgent writes "first" into its piece's file, and on a repair round
// what $FIX says (default "fixed"), keeping its prompt in $PROMPTS.
func reviewAgent(t *testing.T, prompts string) string {
	return script(t, fmt.Sprintf(`f=a.txt; grep -q "Piece two" <<<"$prompt" && f=b.txt
if grep -q "TaskWing repair round" <<<"$prompt"; then
  printf '%%s\n' "$prompt" > %s/repair-$f
  echo "${FIX:-fixed}" > $f
else echo first > $f; fi
git add -A && git commit -q -m "$f"`, prompts))
}

type reviewRun struct {
	res     *Result
	err     error
	out     string
	repo    string
	home    string
	prompts string
}

// runWithReview runs two pieces with this review command.
func runWithReview(t *testing.T, ctx context.Context, join string, set func(*Options)) reviewRun {
	t.Helper()
	quietSecrets(t)
	repo, home, prompts := newRepo(t), t.TempDir(), t.TempDir()
	var out bytes.Buffer
	o := Options{
		Task: "two files", Dir: repo, Home: home, LeadCmd: script(t, twoCards), ExamCmd: script(t, reviewExam), JoinCmd: join,
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd: reviewAgent(t, prompts), MaxRepairs: 1, Yes: true, NoPR: true, Out: &out, In: strings.NewReader(""),
	}
	if set != nil {
		set(&o)
	}
	res, err := Run(ctx, o)
	return reviewRun{res: res, err: err, out: out.String(), repo: repo, home: home, prompts: prompts}
}

func (x reviewRun) file(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(x.res.RunDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (x reviewRun) receipt(t *testing.T) Receipt {
	t.Helper()
	var rec Receipt
	if err := json.Unmarshal([]byte(x.file(t, "receipt.json")), &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// reviewer answers the first session with first and the second with second.
func reviewer(t *testing.T, first, second string) string {
	return script(t, fmt.Sprintf(`if grep -q "Check these review findings again" <<<"$prompt"; then
cat <<'JSON'
%s
JSON
else
cat <<'JSON'
%s
JSON
fi`, second, first))
}

func TestReviewNothingFound(t *testing.T) {
	x := runWithReview(t, context.Background(), reviewer(t, `Looks fine. {"findings": []}`, ""), nil)
	if x.err != nil || x.res.Passed != 3 {
		t.Fatalf("%v\n%s", x.err, x.out)
	}
	rev := x.res.Review
	if rev == nil || len(rev.Findings) != 0 || rev.Error != "" || rev.Partial || rev.Note != "" {
		t.Fatalf("review = %+v", rev)
	}
	if !strings.Contains(x.out, "Review: nothing found\n") {
		t.Errorf("no summary line:\n%s", x.out)
	}
	log := x.file(t, "logs/review-1.log")
	for _, want := range []string{"Review the joined change", "+first", "a.txt", "c1 (Piece one): owns a.txt", "change no file", `"code_findings":[]`} {
		if !strings.Contains(strings.ToLower(log), strings.ToLower(want)) {
			t.Errorf("the prompt lacks %q:\n%s", want, log)
		}
	}
	for _, leak := range []string{"taskwing_exam", "a is not broken"} {
		if strings.Contains(log, leak) {
			t.Errorf("the review prompt shows the exam (%q)", leak)
		}
	}
	if _, err := os.Stat(filepath.Join(x.res.RunDir, "logs", "review-2.log")); err == nil {
		t.Error("a second session ran with nothing to check")
	}
	rec := x.receipt(t)
	if rec.Review == nil || rec.Review.Findings == nil {
		t.Errorf("receipt review = %+v", rec.Review)
	}
	if _, ok := rec.StageSec["review"]; !ok {
		t.Errorf("stage_seconds = %v", rec.StageSec)
	}
	ev := x.file(t, "events.jsonl")
	if !strings.Contains(ev, `"event":"review.started"`) || !strings.Contains(ev, `"event":"review.done"`) {
		t.Errorf("events:\n%s", ev)
	}
	if strings.Index(ev, "review.done") > strings.Index(ev, "run.done") {
		t.Error("the review was logged after the run ended")
	}
}

// One finding is fixed and confirmed, the other is still there. The fixer
// never sees the exam's paths, and the fix round is not an exam repair.
func TestReviewFixRoundIsConfirmed(t *testing.T) {
	first := `{"findings":[{"card":"c1","file":"a.txt","line":1,"problem":"a says first; see taskwing_exam/check.sh"},{"card":"c2","file":"b.txt","line":"x","problem":"b loses data when empty"}]}`
	x := runWithReview(t, context.Background(), reviewer(t, first, `{"findings":[{"n":2,"problem":"still"}]}`), nil)
	if x.err != nil {
		t.Fatalf("%v\n%s", x.err, x.out)
	}
	rev := x.res.Review
	if rev == nil || len(rev.Findings) != 2 || rev.Note != "" || rev.Error != "" {
		t.Fatalf("review = %+v\n%s", rev, x.out)
	}
	if f := rev.Findings[0]; f.Status != "fixed" || f.Card != "c1" || f.Line != 1 || f.Problem != "a says first; see [hidden-exam]" {
		t.Errorf("first finding = %+v", f)
	}
	if f := rev.Findings[1]; f.Status != "open" || f.Line != 0 {
		t.Errorf("an odd line lost the finding, or it was marked fixed: %+v", f)
	}
	if !strings.Contains(x.out, "Review: 2 findings, 1 fixed, 1 still open") {
		t.Errorf("summary:\n%s", x.out)
	}
	if got := sh(t, x.repo, "git", "show", x.res.Branch+":a.txt"); got != "fixed" {
		t.Errorf("a.txt on the branch = %q", got)
	}
	if x.res.Repairs != 0 || x.receipt(t).RepairRounds != 0 {
		t.Errorf("the fix round counts as an exam repair: %d", x.res.Repairs)
	}
	prompt, err := os.ReadFile(filepath.Join(x.prompts, "repair-a.txt"))
	if err != nil {
		t.Fatal("no fix round for piece one")
	}
	for _, want := range []string{"TaskWing repair round", "a says first; see [hidden-exam]"} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("the fixer's prompt lacks %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(string(prompt), "taskwing_exam/") {
		t.Errorf("the fixer saw an exam path:\n%s", prompt)
	}
	if _, err := os.Stat(filepath.Join(x.res.RunDir, "logs", "agent-01-repair-2.log")); err != nil {
		t.Errorf("the fix round's log is not named after round MaxRepairs+1: %v", err)
	}
	log2 := x.file(t, "logs/review-2.log")
	if !strings.Contains(log2, "Check these review findings again") || strings.Contains(log2, "Review the joined change") || !strings.Contains(log2, "1. [c1] a.txt:1") || !strings.Contains(log2, "+fixed") {
		t.Errorf("second prompt:\n%s", log2)
	}
	// Ids on the branch are those of the kept version.
	if at := sh(t, x.repo, "git", "rev-parse", AgentRefPrefix+x.res.RunID+"/c1"); sh(t, x.repo, "git", "show", at+":a.txt") != "fixed" {
		t.Error("the card ref is not the fixed version")
	}
}

// An answer the engine cannot trust never marks a finding fixed.
func TestReviewUnconfirmedFixClaimsNothing(t *testing.T) {
	first := `{"findings":[{"card":"c1","file":"a.txt","line":1,"problem":"a says first"}]}`
	for name, second := range map[string]string{
		"no list":        `all good`,
		"null":           `{"findings":null}`,
		"unknown item":   `{"findings":[{"n":7,"file":"zzz.txt","problem":"something new"}]}`,
		"not an object":  `{"findings":["x"]}`,
		"session failed": `exit 1`,
	} {
		t.Run(name, func(t *testing.T) {
			join := reviewer(t, first, second)
			if name == "session failed" {
				join = script(t, `grep -q "Check these review findings again" <<<"$prompt" && exit 1
echo '`+first+`'`)
			}
			x := runWithReview(t, context.Background(), join, nil)
			if x.err != nil {
				t.Fatalf("%v\n%s", x.err, x.out)
			}
			rev := x.res.Review
			if len(rev.Findings) != 1 || rev.Findings[0].Status != "open" || !strings.Contains(rev.Note, "could not be confirmed") {
				t.Errorf("review = %+v", rev)
			}
		})
	}
	// Matched by file and line, or by the same problem text.
	x := runWithReview(t, context.Background(), reviewer(t, first, `{"findings":[{"file":"a.txt","line":1,"problem":"reworded"}]}`), nil)
	if f := x.res.Review.Findings[0]; x.err != nil || f.Status != "open" || x.res.Review.Note != "" {
		t.Errorf("by file and line: %+v, %v", x.res.Review, x.err)
	}
	x = runWithReview(t, context.Background(), reviewer(t, first, `{"findings":[{"problem":"a says first"}]}`), nil)
	if f := x.res.Review.Findings[0]; x.err != nil || f.Status != "open" || x.res.Review.Note != "" {
		t.Errorf("by problem: %+v, %v", x.res.Review, x.err)
	}
}

// A fix that makes fewer checks pass is thrown away: branch, card refs,
// checks and score are those of before.
func TestReviewFixThatBreaksAChecksIsUndone(t *testing.T) {
	t.Setenv("FIX", "broken")
	first := `{"findings":[{"card":"c1","file":"a.txt","line":1,"problem":"a says first"}]}`
	var refBefore string
	x := runWithReview(t, context.Background(), script(t, `ref=$(git rev-parse "refs/taskwing/$(basename "$(dirname "$PWD")")/c1")
echo "$ref" > ../ref-before
echo '`+first+`'`), nil)
	if x.err != nil {
		t.Fatalf("%v\n%s", x.err, x.out)
	}
	refBefore = strings.TrimSpace(x.file(t, "ref-before"))
	if x.res.Passed != 3 || x.res.Total != 3 {
		t.Errorf("score after the undone round: %d of %d", x.res.Passed, x.res.Total)
	}
	if got := sh(t, x.repo, "git", "show", x.res.Branch+":a.txt"); got != "first" {
		t.Errorf("a.txt on the branch = %q", got)
	}
	if got := sh(t, x.repo, "git", "rev-parse", AgentRefPrefix+x.res.RunID+"/c1"); got != refBefore {
		t.Errorf("card ref = %s, want %s from before the fix round", got, refBefore)
	}
	var meta runMeta
	if err := json.Unmarshal([]byte(x.file(t, runMetaFile)), &meta); err != nil || meta.Joined != sh(t, x.repo, "git", "rev-parse", x.res.Branch) {
		t.Errorf("run.meta.json joined = %s, %v", meta.Joined, err)
	}
	var checks []Check
	if err := json.Unmarshal([]byte(x.file(t, "exam-results.json")), &checks); err != nil || countPassed(checks) != 3 {
		t.Errorf("exam-results.json: %v %+v", err, checks)
	}
	rev := x.res.Review
	if rev.Findings[0].Status != "open" || !strings.Contains(rev.Note, "fewer checks passed") {
		t.Errorf("review = %+v", rev)
	}
	if _, err := os.Stat(filepath.Join(x.res.RunDir, "logs", "review-2.log")); err == nil {
		t.Error("a thrown-away fix was checked again")
	}
	if rec := x.receipt(t); rec.Passed != 3 {
		t.Errorf("receipt passed = %d", rec.Passed)
	}
}

// A review that cannot run is reported, and the run goes on as before.
func TestReviewThatCannotRun(t *testing.T) {
	for name, join := range map[string]string{
		"nonsense":        `echo "I looked at it and it is great"`,
		"other object":    `echo '{"verdict":"ok"}'`,
		"findings null":   `echo '{"findings":null}'`,
		"empty problems":  `echo '{"findings":[{"card":"c1","problem":"  "}]}'`,
		"command fails":   "echo $'\\x1b[31mboom\\x1b[0m' >&2; exit 2",
		"findings string": `echo '{"findings":"none"}'`,
	} {
		t.Run(name, func(t *testing.T) {
			x := runWithReview(t, context.Background(), script(t, join), nil)
			if x.err != nil || x.res.Passed != 3 {
				t.Fatalf("%v\n%s", x.err, x.out)
			}
			rev := x.res.Review
			if rev == nil || rev.Error == "" || len(rev.Findings) != 0 {
				t.Fatalf("review = %+v", rev)
			}
			if !strings.Contains(x.out, "Review: could not run: ") || strings.Contains(x.out, "\x1b") {
				t.Errorf("summary:\n%q", x.out)
			}
			if x.receipt(t).Review.Error == "" {
				t.Error("receipt.json does not say why")
			}
		})
	}
}

// A finding for a piece the plan does not have is listed, never handed to an
// agent, also with a single piece.
func TestReviewUnknownPieceStartsNoAgent(t *testing.T) {
	x := runWithReview(t, context.Background(), reviewer(t, `{"findings":[{"card":"c9","file":"a.txt","line":1,"problem":"a says first"},{"card":" c1","file":"a.txt","problem":"close but not exact"}]}`, `{"findings":[]}`), func(o *Options) {
		o.LeadCmd = script(t, `echo '{"task":"one","cards":[{"id":"c1","title":"Piece one","owns":["a.txt"],"prompt":"write a.txt"}]}'`)
		o.ExamCmd = script(t, `echo true > taskwing_exam.sh; echo '{"checks":[{"text":"a is there","command":"test -f a.txt"}]}'`)
	})
	if x.err != nil {
		t.Fatalf("%v\n%s", x.err, x.out)
	}
	if entries, _ := os.ReadDir(x.prompts); len(entries) > 0 {
		t.Error("an agent was started for a piece the review could not name")
	}
	rev := x.res.Review
	if len(rev.Findings) != 2 || rev.Findings[0].Status != "open" || rev.Findings[0].Card != "c9" {
		t.Errorf("review = %+v", rev)
	}
	if !strings.Contains(x.out, "Review: 2 findings, 0 fixed, 2 still open") {
		t.Errorf("summary:\n%s", x.out)
	}
}

// --max-repairs 0 still reviews, with no fix round and no second session.
func TestReviewWithoutRepairs(t *testing.T) {
	x := runWithReview(t, context.Background(), reviewer(t, `{"findings":[{"card":"c1","file":"a.txt","line":1,"problem":"a says first"}]}`, `{"findings":[]}`), func(o *Options) { o.MaxRepairs = 0 })
	if x.err != nil {
		t.Fatalf("%v\n%s", x.err, x.out)
	}
	if entries, _ := os.ReadDir(x.prompts); len(entries) > 0 {
		t.Error("a fix round ran with --max-repairs 0")
	}
	if _, err := os.Stat(filepath.Join(x.res.RunDir, "logs", "review-2.log")); err == nil {
		t.Error("a second session ran")
	}
	if rev := x.res.Review; len(rev.Findings) != 1 || rev.Findings[0].Status != "open" {
		t.Errorf("review = %+v", rev)
	}
	if !strings.Contains(x.out, "Review: 1 finding, 0 fixed, 1 still open") {
		t.Errorf("summary:\n%s", x.out)
	}
}

// A diff over the cap is cut at a line, and the review says so.
func TestReviewOfATooLargeDiffIsPartial(t *testing.T) {
	x := runWithReview(t, context.Background(), reviewer(t, `{"findings":[]}`, ""), func(o *Options) {
		o.AgentCmd = script(t, `f=a.txt; grep -q "Piece two" <<<"$prompt" && f=b.txt
for i in $(seq 1 6000); do echo "line $i of a long file with some words in it"; done > $f
git add -A && git commit -q -m "$f"`)
	})
	if x.err != nil {
		t.Fatalf("%v\n%s", x.err, x.out)
	}
	if rev := x.res.Review; !rev.Partial || rev.Error != "" {
		t.Errorf("review = %+v", rev)
	}
	log := x.file(t, "logs/review-1.log")
	diff := log[strings.Index(log, "--- diff\n")+len("--- diff\n") : strings.Index(log, "--- end of diff")]
	if len(diff) > reviewDiffCap || !strings.HasSuffix(diff, "\n") {
		t.Errorf("diff of %d bytes, ends %q", len(diff), diff[max(0, len(diff)-20):])
	}
	if !strings.Contains(log, "- a.txt\n- b.txt\n") || !strings.Contains(log, "is cut") {
		t.Errorf("the prompt does not say it is cut or name every file")
	}
	if !strings.Contains(x.out, "Review: nothing found in the part that was reviewed (only part of the change was reviewed)") {
		t.Errorf("summary:\n%s", x.out)
	}
}

// Nothing a review session writes in the join worktree survives it.
func TestReviewSessionLeavesNothing(t *testing.T) {
	r := bareRunner(t, newRepo(t), Options{JoinCmd: `echo new > new.txt; mkdir -p d; echo x > d/f; echo ignored > .ignored; echo '.ignored' > .gitignore
echo changed >> README.md; git add -A; git commit -q -m sneaky; echo '{"findings":[]}'`})
	wt := filepath.Join(r.dir, "join")
	sh(t, r.root, "git", "worktree", "add", "-q", "-b", "taskwing/tw-test", wt, r.base)
	r.meta.Joined = r.base
	if _, err := r.reviewSession(context.Background(), "Review the joined change", 1, false); err != nil {
		t.Fatal(err)
	}
	if got := sh(t, wt, "git", "status", "--porcelain", "--ignored"); got != "" {
		t.Errorf("left behind:\n%s", got)
	}
	if got := sh(t, wt, "git", "rev-parse", "HEAD"); got != r.base {
		t.Error("the session's commit stayed")
	}
}

// Reviewer text cannot restyle the pull request or ping anyone, nor drive
// the terminal.
func TestReviewTextIsEscaped(t *testing.T) {
	f := func(st, file string, line int, problem string) Finding {
		return Finding{Card: "c1", File: file, Line: line, Problem: problem, Status: st}
	}
	res := &Result{RunID: "tw-x", Review: &Review{Findings: []Finding{
		f("fixed", "a.go", 12, "nil map when empty"),
		f("open", "b`c.go", 0, "<!-- hide --> @octocat **bold**"),
	}, Note: "a <b>note</b>"}}
	body := prBody(&Plan{Task: "t"}, nil, []Check{{Text: "ok", Passed: true}}, res, time.Second)
	for _, want := range []string{
		"## Review\n",
		"- **Fixed** · `a.go:12` · nil map when empty\n",
		"- **Still open** · ``b`c.go`` · &lt;!-- hide --&gt; @\u200doctocat **bold**\n",
		"a &lt;b&gt;note&lt;/b&gt;",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in:\n%s", want, body)
		}
	}
	if strings.Index(body, "## Review") < strings.Index(body, "## Exam") || strings.Index(body, "## Review") > strings.Index(body, "Secret scan") {
		t.Errorf("the review section is out of place:\n%s", body)
	}
	many := &Review{}
	for i := 0; i < 25; i++ {
		many.Findings = append(many.Findings, f("open", "x.go", i+1, "p"))
	}
	res.Review = many
	body = prBody(&Plan{Task: "t"}, nil, nil, res, time.Second)
	if strings.Count(body, "- **Still open**") != 20 || !strings.Contains(body, "and 5 more in receipt.json") {
		t.Errorf("long list:\n%s", body)
	}
	for rev, want := range map[*Review]string{
		{Findings: []Finding{}}:                "Nothing found.",
		{Findings: []Finding{}, Partial: true}: "Nothing found in the part that was reviewed.",
		{Error: "no JSON"}:                     "The review could not run: no JSON",
	} {
		res.Review = rev
		if body := prBody(&Plan{}, nil, nil, res, 0); !strings.Contains(body, want) || (rev.Partial && !strings.Contains(body, "\nOnly part of the change was reviewed")) {
			t.Errorf("missing %q in:\n%s", want, body)
		}
	}
	res.Review = nil
	if strings.Contains(prBody(&Plan{}, nil, nil, res, 0), "## Review") {
		t.Error("a review section without a review")
	}
	if got := reviewLine(&Review{Error: "bad\x1b[2J\nanswer"}); got != "Review: could not run: bad answer" && got != "Review: could not run: badanswer" {
		t.Errorf("terminal line = %q", got)
	}
	items, err := parseReview(`{"findings":[{"card":"c1","file":"src/x\u001b[31m.go\n","line":3.5,"problem":"line one\nline two \u0007taskwing_` + `exam/t.go"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	got, _, _ := firstFindings(items)
	if len(got) != 1 || got[0].File != "src/x.go" || got[0].Line != 0 || got[0].Problem != "line one line two [hidden-exam]" {
		t.Errorf("findings = %+v", got)
	}
}

// Ctrl-C during the review stops the run like any other stage, and leaves
// no receipt, so the run can be resumed.
func TestReviewCanBeStopped(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	ctx := stopWhen(t, marker)
	x := runWithReview(t, ctx, script(t, "touch "+marker+"; sleep 30"), nil)
	if !errors.Is(x.err, context.Canceled) {
		t.Fatalf("err = %v\n%s", x.err, x.out)
	}
	if _, err := os.Stat(filepath.Join(x.res.RunDir, "receipt.json")); err == nil {
		t.Error("a stopped review wrote receipt.json")
	}
	if _, err := os.Stat(filepath.Join(x.res.RunDir, "exam-results.json")); err == nil {
		t.Error("a stopped review wrote exam-results.json")
	}
}

// --no-review starts no session and reports nothing.
func TestNoReviewStartsNoSession(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	x := runWithReview(t, context.Background(), script(t, "touch "+marker+`; echo '{"findings":[]}'`), func(o *Options) { o.NoReview = true })
	if x.err != nil {
		t.Fatalf("%v\n%s", x.err, x.out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a review session ran")
	}
	if x.res.Review != nil || strings.Contains(x.out, "Review:") || strings.Contains(x.file(t, "receipt.json"), `"review"`) {
		t.Errorf("review reported: %+v", x.res.Review)
	}
	if strings.Contains(prBody(&Plan{}, nil, nil, x.res, 0), "## Review") {
		t.Error("the pull request has a review section")
	}
}

// stopWhen is a context that ends (the user's Ctrl-C) once marker exists.
func stopWhen(t *testing.T, marker string) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(marker); err == nil {
				cancel()
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	return ctx
}

const blameC2 = `{"findings":[{"card":"c2","file":"b.txt","line":1,"problem":"b says first"}]}`

// The score can stay the same while the fix round costs a joined piece or a
// check that passed: both undo it.
func TestReviewFixThatCostsSomethingElseIsUndone(t *testing.T) {
	for name, tc := range map[string]struct{ fix, checks, why string }{
		"piece left out": {"echo stray > a.txt; echo fixed > b.txt", `{"text":"a is there","command":"test -f a.txt"}`, "piece 02 could no longer be joined"},
		"checks swapped": {"echo fixed > b.txt", `{"text":"b is first","command":"grep -q first b.txt"},{"text":"b is fixed","command":"grep -q fixed b.txt"}`, "a check that passed before it now fails: b is first"},
	} {
		t.Run(name, func(t *testing.T) {
			// The exam's own repair round must not run first: its diagnosis blames the check.
			join := script(t, `case "$prompt" in
*"Check these review findings again"*) echo '{"findings":[]}';;
*"Review the joined change"*) echo '`+blameC2+`';;
*) echo '{"diagnoses":[{"check_id":"k2","card":"c2","ruling":"check","explanation":"the check is wrong"}]}';;
esac`)
			x := runWithReview(t, context.Background(), join, func(o *Options) {
				o.ExamCmd = script(t, "echo true > taskwing_exam.sh\necho '{\"checks\":["+tc.checks+"]}'")
				o.AgentCmd = script(t, `f=a.txt; grep -q "Piece two" <<<"$prompt" && f=b.txt
if grep -q "TaskWing repair round" <<<"$prompt"; then `+tc.fix+`; else echo first > $f; fi
git add -A && git commit -q -m "$f"`)
			})
			if x.err != nil {
				t.Fatalf("%v\n%s", x.err, x.out)
			}
			if rev := x.res.Review; rev.Findings[0].Status != "open" || !strings.Contains(rev.Note, tc.why) {
				t.Errorf("review = %+v\n%s", rev, x.out)
			}
			if got := sh(t, x.repo, "git", "show", x.res.Branch+":b.txt"); got != "first" {
				t.Errorf("b.txt on the branch = %q", got)
			}
		})
	}
}

// Ctrl-C while the exam runs on the fix: a resume builds on the version from
// before the fix round, with that version's proof.
func TestResumeAfterAStoppedFixRound(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "exam on the fix")
	var opts Options
	x := runWithReview(t, stopWhen(t, marker), reviewer(t, blameC2, `{"findings":[]}`), func(o *Options) {
		o.ExamCmd = script(t, `echo true > taskwing_exam.sh
echo '{"checks":[{"text":"quick","command":"if grep -q fixed b.txt; then touch \"`+marker+`\"; sleep 30; fi"}]}'`)
		o.AgentCmd = script(t, `f=a.txt; grep -q "Piece two" <<<"$prompt" && f=b.txt
say=first; grep -q "TaskWing repair round" <<<"$prompt" && say=fixed
echo $say > $f; git add -A && git commit -q -m "$f"; echo "PROOF: wrote $say"`)
		opts = *o
	})
	if !errors.Is(x.err, context.Canceled) {
		t.Fatalf("err = %v\n%s", x.err, x.out)
	}
	opts.Resume, opts.JoinCmd = x.res.RunID, script(t, `echo '{"findings":[]}'`)
	res, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := sh(t, x.repo, "git", "show", res.Branch+":b.txt"); got != "first" {
		t.Errorf("b.txt after resume = %q", got)
	}
	x.res = res
	for _, c := range x.receipt(t).Cards {
		if c.Repaired {
			t.Errorf("the receipt describes the rejected fix: %+v", c)
		}
	}
}

// What the second session says is matched to a finding, or not trusted.
func TestMarkFixed(t *testing.T) {
	abc := func() []Finding {
		return []Finding{{File: "a.go", Line: 1, Problem: "A"}, {File: "b.go", Problem: "B"}, {File: "b.go", Problem: "C"}}
	}
	for name, tc := range map[string]struct {
		still reviewed
		open  string // problems still open; "" means the answer is refused
	}{
		"number":                    {reviewed{n: 2, problem: "reworded"}, "B"},
		"numbered from 1 again":     {reviewed{n: 1, file: "b.go", problem: "C"}, ""},
		"number of another file":    {reviewed{n: 1, file: "b.go", problem: "reworded"}, ""},
		"text over a shared place":  {reviewed{file: "b.go", problem: "C"}, "C"},
		"a place with two findings": {reviewed{file: "b.go", problem: "reworded"}, ""},
		"a place with one finding":  {reviewed{file: "a.go", line: 1, problem: "reworded"}, "A"},
	} {
		f := abc()
		err := markFixed(f, []reviewed{tc.still}, func(int) bool { return true })
		open := ""
		for _, x := range f {
			if x.Status != findingFixed {
				open += x.Problem
			}
		}
		if (err != nil) != (tc.open == "") || (err == nil && open != tc.open) || (err != nil && open != "ABC") {
			t.Errorf("%s: open %q, err %v", name, open, err)
		}
	}
	// Nobody worked on B and C: not listing them again proves nothing.
	f := abc()
	if err := markFixed(f, nil, func(i int) bool { return i == 0 }); err != nil || f[0].Status != findingFixed || f[1].Status == findingFixed {
		t.Errorf("findings = %+v, %v", f, err)
	}
	for _, answer := range []string{
		`An empty list {"findings":[]} would mean all is fixed, but: {"findings":[{"n":1}]}`,
		`{"findings":[{"n":1,"problem":"it takes {"findings":[]} as valid"}]}`,
	} {
		if items, err := parseReview(answer); err == nil {
			t.Errorf("%s: read as %+v", answer, items)
		}
	}
	if items, err := parseReview(`{"findings":[{"problem":"it takes {\"findings\":[]} as valid"}]}`); err != nil || len(items) != 1 {
		t.Errorf("a quoted list inside a problem: %+v, %v", items, err)
	}
}

// Twenty fixed findings must not hide the open ones, and a review that never
// ran did not see "part of the change".
func TestReviewSectionIsHonest(t *testing.T) {
	rev := &Review{}
	for i := range 25 {
		st := findingFixed
		if i >= 20 {
			st = findingOpen
		}
		rev.Findings = append(rev.Findings, Finding{Problem: "p", Status: st})
	}
	if s := reviewSection(rev); strings.Count(s, "**Still open**") != 5 || !strings.Contains(s, "25 findings, 20 fixed, 5 still open") {
		t.Errorf("section:\n%s", s)
	}
	failed := &Review{Error: "no answer", Partial: true}
	if s := reviewSection(failed) + reviewLine(failed); strings.Contains(s, "art of the change") || strings.Contains(s, "session read") {
		t.Errorf("a failed review claims it read something: %s", s)
	}
}

// The files named beside a cut diff: both sides of a rename, and not without end.
func TestReviewNamesFiles(t *testing.T) {
	r := bareRunner(t, newRepo(t), Options{})
	sh(t, r.root, "git", "mv", "README.md", "NEW.md")
	sh(t, r.root, "git", "commit", "-q", "-m", "rename")
	r.meta.Joined = sh(t, r.root, "git", "rev-parse", "HEAD")
	if _, files, _, err := r.reviewDiff(context.Background()); err != nil || len(files) != 2 {
		t.Errorf("files = %v, %v", files, err)
	}
	p := reviewPrompt(&Plan{}, "", make([]string, reviewNamesMax+5), true)
	if !strings.Contains(p, "- and 5 more\n") {
		t.Error("the list of names has no end")
	}
}

// Split review findings: code_findings go to the fix round, while test_findings
// stay in receipt.json and the PR section and are never dispatched to workers.
func TestReviewSplitCodeAndTestFindings(t *testing.T) {
	first := `{"code_findings":[{"card":"c1","file":"a.txt","line":1,"problem":"wrong value in a"}],"test_findings":[{"card":"c2","file":"b_test.go","line":5,"problem":"missing edge case test for b"}]}`
	second := `{"findings":[]}`
	x := runWithReview(t, context.Background(), reviewer(t, first, second), nil)
	if x.err != nil {
		t.Fatalf("%v\n%s", x.err, x.out)
	}
	if len(x.res.Review.Findings) != 1 || x.res.Review.Findings[0].Status != findingFixed {
		t.Fatalf("code findings = %+v", x.res.Review.Findings)
	}
	if len(x.res.Review.TestFindings) != 1 || x.res.Review.TestFindings[0].Problem != "missing edge case test for b" {
		t.Fatalf("test findings = %+v", x.res.Review.TestFindings)
	}
	// Worker for c2 (which only had a test_finding) must NOT have been dispatched for repair.
	if _, err := os.Stat(filepath.Join(x.prompts, "repair-b.txt")); err == nil {
		t.Error("test_finding was dispatched to worker c2")
	}
	// Receipt and PR section both include the test finding.
	rec := x.receipt(t)
	if rec.Review == nil || len(rec.Review.TestFindings) != 1 {
		t.Fatalf("receipt missing test_findings: %+v", rec.Review)
	}
	sec := reviewSection(x.res.Review)
	if !strings.Contains(sec, "### Test findings (human review only)") || !strings.Contains(sec, "missing edge case test for b") {
		t.Errorf("reviewSection missing test findings:\n%s", sec)
	}
}
