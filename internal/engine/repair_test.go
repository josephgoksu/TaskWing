package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

func TestScrubExamLeakRemovesHiddenPaths(t *testing.T) {
	in := "Check failed in internal/promo/taskwing_exam_test.go:42 because uppercase coupon codes returned ErrNotFound"
	got := scrubExamLeak(in)
	if strings.Contains(strings.ToLower(got), "taskwing_exam") {
		t.Fatalf("hidden exam path survived scrub: %q", got)
	}
	if !strings.Contains(got, "uppercase coupon codes") {
		t.Fatalf("lost plain-English explanation: %q", got)
	}
}

func TestDiagnosePromptForbidsHiddenTestLeak(t *testing.T) {
	plan := &Plan{Cards: []Card{{ID: "c1", Title: "Promo", Owns: []string{"internal/promo/**"}}}}
	checks := []Check{{Text: "Coupons match case-insensitively", Passed: false, Output: "FAIL: got ErrNotFound"}}
	p := diagnosePrompt(plan, checks)
	if !strings.Contains(p, "Never quote hidden test code") || !strings.Contains(p, "c1 (Promo)") {
		t.Fatalf("diagnosePrompt missing guardrails or card context:\n%s", p)
	}
}

func TestMatchFailedCheckNeverStampsPassingChecks(t *testing.T) {
	checks := []Check{
		{ID: "k1", Text: "already passed", Passed: true},
		{ID: "k2", Text: "web LOC", Passed: false},
		{ID: "k3", Text: "web tests", Passed: true},
		{ID: "k4", Text: "go LOC", Passed: false},
	}
	// Exact check_id matches failed check k4 (index 3).
	if got := matchFailedCheck(checks, Diagnosis{CheckID: "k4"}); got != 3 {
		t.Fatalf("match k4 = %d, want 3", got)
	}
	// Positional Check=1 points at passing k1: must return -1, never stamp k1!
	if got := matchFailedCheck(checks, Diagnosis{Check: 1}); got != -1 {
		t.Fatalf("passing check 1 must not match, got %d", got)
	}
	// CheckID pointing at passing k1 must also return -1.
	if got := matchFailedCheck(checks, Diagnosis{CheckID: "k1"}); got != -1 {
		t.Fatalf("passing k1 must not match, got %d", got)
	}
	// Positional fallback works when pointing at an actually failed check (k2 -> index 1).
	if got := matchFailedCheck(checks, Diagnosis{Check: 2}); got != 1 {
		t.Fatalf("match check 2 = %d, want 1", got)
	}
}

// The agents' repository is the commit the run started on, even when HEAD
// moves (a new commit, a branch switch) while the lead is planning.
func TestBundleBaseIgnoresMovedHead(t *testing.T) {
	repo := newRepo(t)
	r := bareRunner(t, repo, Options{})
	sh(t, repo, "git", "checkout", "-q", "-b", "other")
	if err := os.WriteFile(filepath.Join(repo, "leak.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sh(t, repo, "git", "add", "-A")
	sh(t, repo, "git", "commit", "-q", "-m", "made while planning")
	out := filepath.Join(r.dir, "repo.bundle")
	if err := r.bundleBase(context.Background(), out); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if want := r.base + " " + r.base + "\n"; !strings.HasPrefix(string(b), want) {
		t.Errorf("the copy starts with %.90q, want %q", b, want)
	}
}

// Ctrl-C while git adds the worktree leaves it there, locked. Resuming must
// still work, or a paid plan is lost.
func TestBundleBaseAfterACrash(t *testing.T) {
	repo := newRepo(t)
	r := bareRunner(t, repo, Options{})
	wt := filepath.Join(r.dir, "bundle-wt-repo.bundle")
	sh(t, repo, "git", "worktree", "add", "-q", "--lock", "--detach", wt)
	if err := r.bundleBase(context.Background(), filepath.Join(r.dir, "repo.bundle")); err != nil {
		t.Fatal(err)
	}
	if left := sh(t, repo, "git", "worktree", "list"); strings.Contains(left, "bundle-wt") {
		t.Errorf("left behind: %s", left)
	}
}

// The lead plans for the files the agents get, also when it is asked for a new
// plan after the user committed something.
func TestLeadReadsTheRunsBase(t *testing.T) {
	repo := newRepo(t)
	r := bareRunner(t, repo, Options{MaxCards: 4, LeadCmd: script(t, `echo "{\"task\":\"$(ls | tr '\n' ' ')\",\"cards\":[{\"id\":\"c1\",\"title\":\"One\",\"owns\":[\"a.txt\"],\"prompt\":\"a\"}]}"`)})
	_ = os.WriteFile(filepath.Join(repo, "new.txt"), []byte("x\n"), 0o644)
	sh(t, repo, "git", "add", "-A")
	sh(t, repo, "git", "commit", "-q", "-m", "made while the plan was shown")
	plan, err := r.lead(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plan.Task, "new.txt") || !strings.Contains(plan.Task, "README.md") {
		t.Errorf("the lead saw %q", plan.Task)
	}
}

func TestCommitDuringPlanningStaysOutOfTheRun(t *testing.T) {
	quietSecrets(t)
	repo, home := newRepo(t), t.TempDir()
	base := sh(t, repo, "git", "rev-parse", "HEAD")
	// Someone commits on a new branch while the lead plans.
	lead := script(t, `(cd '`+repo+`' && git checkout -q -b moved && echo leak > leak.txt && git add -A && git commit -q -m leak)
echo '{"task":"one file","cards":[{"id":"c1","title":"Piece one","owns":["a.txt"],"prompt":"write a.txt"}]}'`)
	exam := script(t, `echo true > taskwing_exam.sh
echo '{"checks":[{"text":"a exists","command":"test -f a.txt"}]}'`)
	agent := script(t, `echo good > a.txt; git add -A && git commit -q -m a`)
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Task: "one file", Dir: repo, Home: home, LeadCmd: lead, ExamCmd: exam,
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd: agent, Yes: true, NoPR: true, Out: &out, In: strings.NewReader(""),
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	files := sh(t, repo, "git", "ls-tree", "--name-only", res.Branch)
	if strings.Contains(files, "leak.txt") {
		t.Errorf("a commit made while planning leaked into the joined branch:\n%s", files)
	}
	if !strings.Contains(files, "a.txt") {
		t.Errorf("the piece's work is missing:\n%s", files)
	}
	if mb := sh(t, repo, "git", "merge-base", base, res.Branch); mb != base {
		t.Errorf("joined branch does not build on the base: merge-base %s, base %s", mb, base)
	}
	if strings.Contains(out.String(), "leak.txt") {
		t.Errorf("leak.txt was reported in the run output:\n%s", out.String())
	}
}

func TestStallWatchdogRetriesInSameBox(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	agent := script(t, `if grep -q "Try 2:" <<<"$prompt"; then
  echo recovered > a.txt
  git add -A && git commit -q -m recovered
  echo "PROOF: recovered on try 2"
else
  sleep 30
fi`)
	r := bareRunner(t, repo, Options{
		Provider:     &box.Local{Root: t.TempDir()},
		AgentCmd:     agent,
		StallTimeout: 120 * time.Millisecond,
	})
	bundlePath := filepath.Join(r.dir, "repo.pack")
	if err := r.bundleBase(context.Background(), bundlePath); err != nil {
		t.Fatal(err)
	}
	cr := &cardRun{n: 1, card: Card{ID: "c1", Title: "Stall test", Owns: []string{"a.txt"}, Prompt: "write a.txt"}}
	ok := r.executeCard(context.Background(), cr, bundlePath, func(string) string { return "write a.txt" }, "agent-01", false)
	if !ok || cr.state != stDone || !strings.Contains(cr.proof, "recovered on try 2") {
		t.Fatalf("stall retry failed: ok=%v state=%s err=%q proof=%q", ok, cr.state, cr.err, cr.proof)
	}
}
