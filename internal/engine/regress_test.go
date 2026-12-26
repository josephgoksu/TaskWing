//go:build !windows

package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// script writes a bash script and returns the command that runs it.
func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.sh")
	if err := os.WriteFile(p, []byte("#!/usr/bin/env bash\nprompt=$(cat)\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return "bash " + p
}

const twoCards = `echo '{"task":"two files","cards":[{"id":"c1","title":"Piece one","owns":["a.txt"],"prompt":"write a.txt"},{"id":"c2","title":"Piece two","owns":["b.txt"],"prompt":"write b.txt"}]}'`

// A repair round that fails must not throw away the piece's first version.
func TestFailedRepairKeepsTheFirstVersion(t *testing.T) {
	quietSecrets(t)
	repo, home := newRepo(t), t.TempDir()
	exam := script(t, `if grep -q "exam checks failed" <<<"$prompt"; then
  echo '{"diagnoses":[{"check_id":"k1","card":"c1","ruling":"work","explanation":"a is wrong"},{"check_id":"k2","card":"c2","ruling":"work","explanation":"b is wrong"}]}'
  exit 0
fi
echo true > taskwing_exam.sh
echo '{"checks":[{"text":"a is good","command":"grep -q good a.txt"},{"text":"b is good","command":"grep -q good b.txt"}]}'`)
	agent := script(t, `f=a.txt; grep -q "Piece two" <<<"$prompt" && f=b.txt
if grep -q "repair round" <<<"$prompt"; then
  [ $f = b.txt ] && exit 1
  echo good > $f
else echo first > $f; fi
git add -A && git commit -q -m "$f"`)
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Task: "two files", Dir: repo, Home: home, LeadCmd: script(t, twoCards), ExamCmd: exam,
		Provider:   &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd:   agent,
		MaxRepairs: 1, Yes: true, NoPR: true, Out: &out, In: strings.NewReader(""),
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if got := sh(t, repo, "git", "ls-tree", "--name-only", res.Branch); !strings.Contains(got, "b.txt") {
		t.Errorf("piece two's finished work was dropped after its repair failed; branch has:\n%s", got)
	}
}

// Nothing starts before the user approved the plan (PRINCIPLES.md #8).
func TestResumeRefusesAnUnapprovedPlan(t *testing.T) {
	quietSecrets(t)
	repo, home := newRepo(t), t.TempDir()
	var out bytes.Buffer
	o := Options{
		Task: "x", Dir: repo, Home: home, LeadCmd: "bash " + testdata(t, "lead.sh"), ExamCmd: "bash " + testdata(t, "exam.sh"),
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd: "bash " + testdata(t, "agent.sh"),
		PlanOnly: true, NoPR: true, Out: &out, In: strings.NewReader(""),
	}
	res, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	o.PlanOnly, o.Resume = false, res.RunID
	if _, err = Run(context.Background(), o); err == nil || !strings.Contains(err.Error(), "taskwing approve") {
		t.Errorf("resume built a plan nobody approved: err = %v", err)
	}
}

// An interrupted run says so, and resuming it keeps the checks the user added.
func TestInterruptedRunKeepsUserChecks(t *testing.T) {
	quietSecrets(t)
	repo, home := newRepo(t), t.TempDir()
	var out bytes.Buffer
	o := Options{
		Task: "add a greeting and a farewell", Dir: repo, Home: home, LeadCmd: "bash " + testdata(t, "lead.sh"), ExamCmd: "bash " + testdata(t, "exam.sh"),
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd: "bash " + testdata(t, "agent.sh"),
		PlanOnly: true, NoPR: true, Out: &out, In: strings.NewReader(""),
	}
	res, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	id := res.RunID
	t.Setenv("FAKE_AGENT_SLEEP", "30")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	o.PlanOnly, o.Approve, o.Checks = false, id, []string{"The greeting ends with a newline"}
	if _, err = Run(ctx, o); err == nil {
		t.Fatal("the run was not interrupted")
	}
	st, err := InspectRun(context.Background(), home, id, o.Provider)
	if err != nil {
		t.Fatal(err)
	}
	var shown bytes.Buffer
	RenderStatus(&shown, st)
	if !strings.Contains(shown.String(), "taskwing resume "+id) {
		t.Errorf("status of an interrupted run does not say how to go on:\n%s", shown.String())
	}
	t.Setenv("FAKE_AGENT_SLEEP", "0")
	o.Approve, o.Checks, o.Resume, o.ExamCmd = "", nil, id, "false" // its tests are written already
	res, err = Run(context.Background(), o)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if res.Total != 4 || res.Passed != 4 {
		t.Errorf("resume passed %d of %d checks, want 4 of 4 with the user's own", res.Passed, res.Total)
	}
}

// "Not now" keeps the plan and the checks typed before it. Asking for a new
// plan that then fails leaves nothing to approve.
func TestNotNowKeepsTheUsersChecks(t *testing.T) {
	quietSecrets(t)
	repo, home := newRepo(t), t.TempDir()
	var out bytes.Buffer
	o := Options{
		Task: "add a greeting and a farewell", Dir: repo, Home: home, LeadCmd: "bash " + testdata(t, "lead.sh"), ExamCmd: "bash " + testdata(t, "exam.sh"),
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd: "bash " + testdata(t, "agent.sh"),
		NoPR:     true, Out: &out, In: strings.NewReader("The greeting ends with a newline\nn\n"),
	}
	res, err := Run(context.Background(), o)
	if err != nil || !res.Stopped {
		t.Fatalf("%v\n%s", err, out.String())
	}
	o.Approve = res.RunID
	if res, err = Run(context.Background(), o); err != nil || res.Total != 4 {
		t.Errorf("approve: %v, %+v: the user's own check is gone", err, res)
	}

	o.Approve, o.In = "", strings.NewReader("r\n")
	o.LeadCmd = script(t, "mkdir "+filepath.Join(home, "planned")+" || exit 1\n"+twoCards)
	if res, err = Run(context.Background(), o); err == nil {
		t.Fatal("the second plan did not fail")
	}
	if st, _ := InspectRun(context.Background(), home, res.RunID, nil); st.State != RunStopped {
		t.Errorf("a plan whose exam was deleted is %q", st.State)
	}
}

// However an agent leaves its repository, its work comes back.
func TestAgentsWorkIsNotLost(t *testing.T) {
	quietSecrets(t)
	for name, agent := range map[string]string{
		"uncommitted, and a linter hook that fails": "echo hi > a.txt",
		"committed, then a staged file deleted":     "echo hi > a.txt; git add a.txt; git commit -q --no-verify -m a; echo x > tmp; git add tmp; rm tmp",
	} {
		t.Run(name, func(t *testing.T) {
			repo, home := newRepo(t), t.TempDir()
			var out bytes.Buffer
			res, err := Run(context.Background(), Options{
				Task: "a file", Dir: repo, Home: home,
				LeadCmd:    script(t, `echo '{"cards":[{"id":"c1","title":"One","owns":["a.txt"],"prompt":"write a.txt"}]}'`),
				ExamCmd:    script(t, `echo true > taskwing_exam.sh; echo '{"checks":[{"text":"a exists","command":"test -f a.txt"}]}'`),
				Provider:   &box.Local{Root: filepath.Join(home, "boxes")},
				AgentCmd:   script(t, agent),
				PrepareCmd: "printf '#!/bin/sh\\necho running hooks; exit 1\\n' > .git/hooks/pre-commit; chmod +x .git/hooks/pre-commit",
				Yes:        true, NoPR: true, Out: &out, In: strings.NewReader(""),
			})
			if err != nil || res.Passed != 1 {
				t.Errorf("%v\n%s", err, out.String())
			}
		})
	}
}

// bareRunner is a runner in repo that is past its preflight.
// A piece that cannot be merged says why in git's words, not with the command.
func TestUnmergeablePieceSaysWhy(t *testing.T) {
	repo := newRepo(t)
	r := bareRunner(t, repo, Options{})
	branch := sh(t, repo, "git", "rev-parse", "--abbrev-ref", "HEAD")
	sh(t, repo, "git", "checkout", "-q", "--orphan", "alone")
	sh(t, repo, "git", "commit", "-q", "-m", "no shared history")
	ref := AgentRefPrefix + r.id + "/c1"
	sh(t, repo, "git", "update-ref", ref, "HEAD")
	sh(t, repo, "git", "checkout", "-q", branch)
	cr := &cardRun{card: Card{ID: "c1", Title: "Add a retry schedule for failed payments"}, n: 1, state: stDone, ref: ref}
	_ = r.join(context.Background(), &Plan{}, []*cardRun{cr}, "taskwing/tw-test")
	if cr.joined || cr.leftOut != "could not be merged: fatal: refusing to merge unrelated histories" {
		t.Errorf("left out: %q", cr.leftOut)
	}
}

// Git's memory of a resolved conflict must not cost the piece its place when
// the pieces are joined again.
func TestJoinAgainWithRerere(t *testing.T) {
	repo := newRepo(t)
	sh(t, repo, "git", "config", "rerere.enabled", "true")
	sh(t, repo, "git", "config", "rerere.autoupdate", "true")
	r := bareRunner(t, repo, Options{ResolveConflicts: true, JoinCmd: "printf 'one\ntwo\n' > a.txt"})
	one, two := built(t, r, 1, "a.txt", map[string]string{"a.txt": "one\n"}), built(t, r, 2, "a.txt", map[string]string{"a.txt": "two\n"})
	for round := 1; round <= 2; round++ {
		if err := r.join(context.Background(), &Plan{}, []*cardRun{one, two}, "taskwing/tw-test"); err != nil || !two.joined {
			t.Fatalf("round %d: joined %v, %q, %v", round, two.joined, two.leftOut, err)
		}
	}
}

// goneBox loses its sandbox when the first check starts.
type goneBox struct{ box.Local }

func (g *goneBox) Exec(ctx context.Context, b *box.Box, script string, in io.Reader, out io.Writer) (int, error) {
	if strings.Contains(script, "check.log") {
		return -1, errors.New("Cannot connect to the Docker daemon")
	}
	return g.Local.Exec(ctx, b, script, in, out)
}

// A sandbox that went away is no verdict on the work: no score, an error.
func TestExamWithoutASandboxIsNotAFailure(t *testing.T) {
	r := bareRunner(t, newRepo(t), Options{CheckTimeout: time.Minute})
	sh(t, r.root, "git", "worktree", "add", "-q", "--detach", filepath.Join(r.dir, "join"), "HEAD")
	r.o.Provider = &goneBox{box.Local{Root: filepath.Join(t.TempDir(), "boxes")}}
	err := r.exam(context.Background(), []Check{{Text: "ok", Command: "true"}}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "the exam could not run: Cannot connect") {
		t.Errorf("err = %v", err)
	}
}

// What prepare starts in the background is there for the agent and the checks;
// what they leave behind themselves is stopped.
func TestPrepareMayStartAService(t *testing.T) {
	r := bareRunner(t, newRepo(t), Options{})
	b, err := r.o.Provider.Create(context.Background(), "svc")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(b.RepoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.prepareCmd = "sleep 60 >/dev/null 2>&1 &\necho $! > ../pid"
	if err := r.prepareBox(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if rc, err := r.o.Provider.Exec(context.Background(), b, "kill $(cat pid)", nil, nil); rc != 0 || err != nil {
		t.Errorf("the service was gone: %d, %v", rc, err)
	}
}

// The end of a long output says why prepare failed, and only that is read.
func TestPrepareThatPrintsTooMuch(t *testing.T) {
	r := bareRunner(t, newRepo(t), Options{})
	b, err := r.o.Provider.Create(context.Background(), "loud")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(b.RepoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for cmd, want := range map[string]string{
		"seq 100000; echo 'no such package' >&2\nfalse\necho went on": "prepare command exited 1: 99997\n99998\n99999\n100000\nno such package",
		"head -c 200000 /dev/zero | tr '\\0' x; exit 4":               "prepare command exited 4: its last lines are too long to show",
	} {
		r.prepareCmd = cmd
		if err := r.prepareBox(context.Background(), b); err == nil || err.Error() != want {
			t.Errorf("err = %.200q, want %q", err, want)
		}
	}
}

func bareRunner(t *testing.T, repo string, o Options) *runner {
	t.Helper()
	o.Provider, o.Out = &box.Local{Root: filepath.Join(t.TempDir(), "boxes")}, &bytes.Buffer{}
	r := newRunner(o)
	r.id, r.root, r.dir, r.base = "tw-test", repo, t.TempDir(), sh(t, repo, "git", "rev-parse", "HEAD")
	r.author = [2]string{"Test Person", "test@example.com"}
	if err := os.MkdirAll(filepath.Join(r.dir, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = r.gitWrite(context.Background(), "worktree", "remove", "--force", filepath.Join(r.dir, "join"))
	})
	return r
}

// built is a finished card that owns one file and changed these.
func built(t *testing.T, r *runner, n int, owns string, files map[string]string) *cardRun {
	t.Helper()
	wt, ref := filepath.Join(t.TempDir(), "wt"), AgentRefPrefix+"tw-test/c"+strconv.Itoa(n)
	sh(t, r.root, "git", "worktree", "add", "-q", "--detach", wt, r.base)
	for f, body := range files {
		if err := os.WriteFile(filepath.Join(wt, f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sh(t, wt, "git", "add", "-A")
	sh(t, wt, "git", "commit", "-q", "-m", "work")
	sh(t, wt, "git", "update-ref", ref, "HEAD")
	sh(t, r.root, "git", "worktree", "remove", "--force", wt)
	cr := &cardRun{n: n, state: stDone, card: Card{ID: "c" + strconv.Itoa(n), Title: "Card " + strconv.Itoa(n), Owns: []string{owns}}}
	if err := r.landed(context.Background(), cr, ref); err != nil {
		t.Fatal(err)
	}
	return cr
}

// In a conflict the piece that strayed loses, not the owner of the file. A
// piece that writes an exam file would stop the hidden tests from applying.
func TestJoinPrefersTheOwner(t *testing.T) {
	r := bareRunner(t, newRepo(t), Options{})
	stray := built(t, r, 1, "a.txt", map[string]string{"a.txt": "1\n", "b.txt": "stray\n"})
	owner := built(t, r, 2, "b.txt", map[string]string{"b.txt": "owner\n"})
	cheat := built(t, r, 3, "c.txt", map[string]string{"Taskwing_Exam_Test.java": "x\n"})
	if err := r.join(context.Background(), &Plan{}, []*cardRun{stray, owner, cheat}, "taskwing/tw-test"); err != nil {
		t.Fatal(err)
	}
	if stray.joined || !owner.joined || cheat.joined {
		t.Errorf("joined: stray %v, owner %v, exam writer %v", stray.joined, owner.joined, cheat.joined)
	}
	if stray.leftOut != "conflicted with the other pieces" {
		t.Errorf("stray.leftOut = %q, want %q", stray.leftOut, "conflicted with the other pieces")
	}
	if !strings.HasPrefix(cheat.leftOut, "wrote an exam file (") {
		t.Errorf("cheat.leftOut = %q, want prefix %q", cheat.leftOut, "wrote an exam file (")
	}
	if owner.leftOut != "" {
		t.Errorf("owner.leftOut = %q, want empty", owner.leftOut)
	}
	if got := sh(t, r.root, "git", "show", "taskwing/tw-test:b.txt"); got != "owner" {
		t.Errorf("b.txt = %q", got)
	}
	// The user commits on the branch: joining again must not throw that away.
	sh(t, r.root, "git", "update-ref", "refs/heads/taskwing/tw-test", r.base)
	if err := r.join(context.Background(), &Plan{}, []*cardRun{owner}, "taskwing/tw-test"); err == nil || !strings.Contains(err.Error(), "commits of your own") {
		t.Errorf("the user's branch was rebuilt: %v", err)
	}
}

// Conflict markers never reach the branch, whether the session left them in
// the file or even committed them.
func TestUnresolvedConflictIsLeftOut(t *testing.T) {
	for name, cmd := range map[string]string{
		"did nothing":      "true",
		"committed itself": "git add -A && git commit -q --no-edit",
		"file with spaces": "true",
	} {
		t.Run(name, func(t *testing.T) {
			r := bareRunner(t, newRepo(t), Options{ResolveConflicts: true, JoinCmd: cmd})
			f := map[bool]string{true: "my file.txt", false: "a.txt"}[strings.Contains(name, "spaces")]
			one, two := built(t, r, 1, f, map[string]string{f: "one\n"}), built(t, r, 2, f, map[string]string{f: "two\n"})
			if err := r.join(context.Background(), &Plan{}, []*cardRun{one, two}, "taskwing/tw-test"); err != nil {
				t.Fatal(err)
			}
			if got := sh(t, r.root, "git", "show", "taskwing/tw-test:"+f); got != "one" || two.joined {
				t.Errorf("second piece joined=%v, %s:\n%s", two.joined, f, got)
			}
		})
	}
	r := bareRunner(t, newRepo(t), Options{ResolveConflicts: true, JoinCmd: "printf 'one\ntwo\n' > 'my file.txt'"})
	one, two := built(t, r, 1, "my file.txt", map[string]string{"my file.txt": "one\n"}), built(t, r, 2, "my file.txt", map[string]string{"my file.txt": "two\n"})
	if err := r.join(context.Background(), &Plan{}, []*cardRun{one, two}, "taskwing/tw-test"); err != nil || !two.joined {
		t.Errorf("a resolved conflict in a file with a space in its name was left out: %v", err)
	}
}

// Ctrl-C while pieces are joined a second time leaves a branch that is still
// TaskWing's: resume must be able to join again.
func TestInterruptedJoinCanBeRepeated(t *testing.T) {
	r := bareRunner(t, newRepo(t), Options{ResolveConflicts: true, JoinCmd: "true"})
	cards := []*cardRun{built(t, r, 1, "a.txt", map[string]string{"a.txt": "one\n"}), built(t, r, 2, "a.txt", map[string]string{"a.txt": "two\n"}), built(t, r, 3, "c.txt", map[string]string{"c.txt": "three\n"})}
	join := func(ctx context.Context) error { return r.join(ctx, &Plan{}, cards, "taskwing/tw-test") }
	if err := join(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r.o.JoinCmd = "sleep 30"
	if err := join(ctx); err == nil {
		t.Fatal("the second join was not interrupted")
	}
	r.o.JoinCmd = "true"
	if err := join(context.Background()); err != nil {
		t.Errorf("after an interrupted join: %v", err)
	}
}

// A check that hangs is the one whose output the user needs most.
func TestTimedOutCheckKeepsItsOutput(t *testing.T) {
	quietSecrets(t)
	r := bareRunner(t, newRepo(t), Options{CheckTimeout: 500 * time.Millisecond})
	sh(t, r.root, "git", "worktree", "add", "-q", "--detach", filepath.Join(r.dir, "join"), "HEAD")
	checks := []Check{
		{Text: "hangs", Command: "echo waiting for the database; sleep 30"},
		{Text: "fixed", Command: "true", Ruling: "work", Diagnosis: "was broken"},
		{Text: "no test", Output: "no test could be written"},
	}
	if err := r.exam(context.Background(), checks, nil, nil); err != nil {
		t.Fatal(err)
	}
	if out := checks[0].Output; !strings.Contains(out, "waiting for the database") || !strings.Contains(out, "ran over") {
		t.Errorf("output of the hanging check = %q", out)
	}
	if !checks[1].Passed || checks[1].Diagnosis != "" {
		t.Errorf("a passing check still shows why it failed before: %+v", checks[1])
	}
	if checks[2].Output == "" {
		t.Error("the reason a check has no test is gone")
	}
}

// "Run the exam now" ends the build. The repair after that exam still works.
func TestRepairRunsAfterAnEarlyExam(t *testing.T) {
	quietSecrets(t)
	r := bareRunner(t, newRepo(t), Options{AgentCmd: "sleep 1; echo x > a.txt"})
	close(r.examNow)
	b := filepath.Join(r.dir, "repo.bundle")
	if err := bundle(context.Background(), r.root, "", b); err != nil {
		t.Fatal(err)
	}
	cr := &cardRun{n: 1, card: Card{ID: "c1", Title: "One", Owns: []string{"a.txt"}}}
	if !r.executeCard(context.Background(), cr, b, func(string) string { return "fix" }, "repair", true) || cr.early {
		t.Errorf("the repair was cut short: %+v", cr.view())
	}
}

// Every problem in one go: fixing them one per attempt is what makes people
// give up on a tool.
func TestPreflightNamesEveryProblem(t *testing.T) {
	repo := newRepo(t)
	sh(t, repo, "git", "remote", "remove", "origin")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ANTHROPIC_API_KEY", "TASKWING_OPENAI_BASE_URL"} {
		t.Setenv(k, "")
	}
	_, err := Run(context.Background(), Options{Task: "x", Dir: repo, Agent: "kimi", Provider: &box.Local{}, Home: t.TempDir(), Out: &bytes.Buffer{}})
	if err == nil {
		t.Fatal("the run started")
	}
	for _, want := range []string{"3 things to fix first", "uncommitted", "no origin remote", "kimi does not run in local"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
	// In a container the user's own login does not exist.
	r := newRunner(Options{Provider: &sandboxedLocal{}, Agent: "claude"})
	var got error
	r.preflightSandbox(context.Background(), func(_ string, err error) { got = err })
	if got == nil || !strings.Contains(got.Error(), "export ANTHROPIC_API_KEY=") {
		t.Errorf("a sandbox without an API key: %v", got)
	}
}

type sandboxedLocal struct{ box.Local }

func (*sandboxedLocal) Sandboxed() bool { return true }

// Only a test that ran and failed proves a bug: a tool this machine lacks, or
// a test that hangs, would put an exam in place that no fix can pass.
func TestHuntDropsTestsThatDidNotRun(t *testing.T) {
	quietSecrets(t)
	repo, home := newRepo(t), t.TempDir()
	hunter := script(t, `for n in 1 2 3 4; do echo true > taskwing_exam_b$n.sh; done
echo broken > README.md; git add -A; git commit -q -m "the hunter commits"
echo '{"bugs":[
 {"id":"b1","title":"no tool","where":"a","why":"x","owns":["a.txt"],"test":"taskwing_exam_b1.sh","command":"touch leftover; no_such_tool_xyz"},
 {"id":"b2","title":"hangs","where":"b","why":"x","owns":["b.txt"],"test":"taskwing_exam_b2.sh","command":"sleep 30"},
 {"id":"b3","title":"only in the hunters edit","where":"c","why":"x","owns":["c.txt"],"test":"taskwing_exam_b3.sh","command":"! grep -q broken README.md"},
 {"id":"b4","title":"only with a file the first test left","where":"d","why":"x","owns":["d.txt"],"test":"taskwing_exam_b4.sh","command":"test ! -f leftover"}]}'`)
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{Hunt: true, Dir: repo, Home: home, HuntCmd: hunter, CheckTimeout: time.Second,
		Provider: &box.Local{Root: filepath.Join(home, "boxes")}, Yes: true, NoPR: true, Out: &out})
	if err != nil || !res.Stopped {
		t.Fatalf("%v %+v\n%s", err, res, out.String())
	}
	for _, want := range []string{"could not be run", "ran over 1s", "passes on today's code", "No bug could be proven"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
}

// A scan that could not run must never read as "nothing found": a box that
// died, or an image without bash, would pass as clean.
type deadBox struct{ sandboxedLocal }

func (*deadBox) Exec(context.Context, *box.Box, string, io.Reader, io.Writer) (int, error) {
	return 137, nil
}

func TestScanReadsEveryFileOrFails(t *testing.T) {
	r := newRunner(Options{Provider: &deadBox{}})
	if _, err := r.pushCreds(context.Background(), &box.Box{}); err == nil {
		t.Error("a box whose scan failed counts as clean")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	_ = os.MkdirAll(filepath.Join(home, ".config/gh"), 0o700)
	for f, text := range map[string]string{ // none ends its last line
		".git-credentials":     "# mine",
		".config/gh/hosts.yml": "    oauth_token: abc",
		".netrc":               "machine github.com login me password hunter2",
	} {
		if err := os.WriteFile(filepath.Join(home, f), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(findSecrets(sh(t, home, "bash", "-c", secretScanScript)), ", "); !strings.Contains(got, "gh login") || !strings.Contains(got, "saved git login") {
		t.Errorf("the scan found only: %s", got)
	}
}

func TestFindSecretsKnowsTodaysKeys(t *testing.T) {
	for text, want := range map[string]string{
		"X=sk-" + "proj-abc123_def456-ghi789_jkl012_mno345pqr": "OpenAI API key",
		"X=sk-" + "or-v1-0123456789abcdef0123456789abcdef":     "OpenRouter API key",
		"X=AI" + "zaSyA0123456789_abcdefghijklmnopqrstu":       "Gemini API key",
		"https://me:ghs@github.com":                            "saved git login",
		"X=sk-ant-" + strings.Repeat("a1", 12):                 "Anthropic API key",
	} {
		if got := findSecrets(text); len(got) != 1 || got[0] != want {
			t.Errorf("%s: %v, want %s", text, got, want)
		}
	}
	if got := findSecrets("X=task-force-one-two-three-four-five-six-seven"); got != nil {
		t.Errorf("a plain word was taken for %v", got)
	}
}
