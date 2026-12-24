package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
	"github.com/josephgoksu/TaskWing/v2/internal/proc"
)

func TestInspectRunDerivesStateFromGitRefs(t *testing.T) {
	repo := newRepo(t)
	home := t.TempDir()
	id := "tw-20261205-220000-abcd"
	runDir := filepath.Join(home, "runs", id)
	if err := os.MkdirAll(filepath.Join(runDir, "exam"), 0o700); err != nil {
		t.Fatal(err)
	}
	base := sh(t, repo, "git", "rev-parse", "HEAD")

	// Create a completed ref for c1 only; c2 remains unfinished.
	sh(t, repo, "git", "update-ref", AgentRefPrefix+id+"/c1", base)

	r := &runner{dir: runDir}
	r.saveJSON(runMetaFile, runMeta{Version: metaVersion, Task: "resume test", Repo: repo, Base: base, Provider: "local", Approved: true})
	r.saveJSON("plan.json", &Plan{
		Task: "resume test",
		Cards: []Card{
			{ID: "c1", Title: "Done piece", Owns: []string{"a.txt"}, Prompt: "do a"},
			{ID: "c2", Title: "Pending piece", Owns: []string{"b.txt"}, Prompt: "do b"},
		},
	})
	ev, err := openEvents(runDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = ev.logSync("card.dispatching", map[string]any{"card": "c1"})
	_ = ev.logSync("card.dispatching", map[string]any{"card": "c2"})
	ev.close()

	inspect := func() *RunStatus {
		t.Helper()
		st, err := InspectRun(context.Background(), home, id, nil)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	// Its process is gone, so nothing is working any more.
	st := inspect()
	if st.State != RunInterrupted || st.Next != "taskwing resume "+id || st.Cards[0].State != stDone || st.Cards[1].State != stWaiting {
		t.Fatalf("after a crash: %+v", st)
	}
	// While it runs, nobody else may touch it: a second resume would delete
	// the sandboxes under it.
	lock, err := proc.Lock(filepath.Join(runDir, lockFile))
	if err != nil {
		t.Fatal(err)
	}
	if st := inspect(); st.State != RunRunning || st.Cards[1].State != stWorking || st.Next != "" {
		t.Fatalf("while running: %+v", st)
	}
	if _, err := Run(context.Background(), Options{Resume: id, Dir: repo, Home: home, Provider: &box.Local{}, NoPR: true, Out: &bytes.Buffer{}}); err == nil || !strings.Contains(err.Error(), "still going") {
		t.Fatalf("a second process may work on a run that is still going: %v", err)
	}
	lock.Close()
	// Looking is not holding: a run may start while someone asks for its status.
	if proc.Locked(filepath.Join(runDir, lockFile)) {
		t.Fatal("the lock outlives its process")
	}
	// Finished, with a check failed: there is nothing to resume.
	r.saveJSON("receipt.json", Receipt{Passed: 1, Total: 2})
	if st := inspect(); st.State != RunDone || !strings.HasPrefix(st.Next, "git switch ") {
		t.Fatalf("when done: %+v", st)
	}
	// With a piece missing, resuming builds it. Meanwhile the receipt is the
	// one of the run before: the piece is being built, not stuck.
	r.saveJSON("receipt.json", Receipt{Passed: 1, Total: 2, Cards: []CardReceipt{{ID: "c1", State: stDone}, {ID: "c2", State: stStuck}}})
	if st := inspect(); st.Cards[1].State != stStuck || st.Next != "taskwing resume "+id {
		t.Fatalf("a piece missing: %+v", st)
	}
	if lock, err = proc.Lock(filepath.Join(runDir, lockFile)); err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if st := inspect(); st.Cards[1].State != stWorking || st.Total != 0 {
		t.Fatalf("while resuming: %+v", st)
	}
}

// A coding agent plans with PlanOnly, shows the plan to its user, and builds
// it with Approve on a yes: the plan and the exam are not made again.
func TestPlanOnlyThenApprove(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	home := t.TempDir()
	prov := &box.Local{Root: filepath.Join(home, "boxes")}
	agent := "bash " + testdata(t, "agent.sh")
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Task:     "add a greeting and a farewell",
		Dir:      repo,
		Provider: prov,
		Flags:    map[string]string{"provider": "local", "no-pr": "true"},
		Home:     home,
		LeadCmd:  "bash " + testdata(t, "lead.sh"),
		ExamCmd:  "bash " + testdata(t, "exam.sh"),
		PlanOnly: true,
		NoPR:     true,
		Out:      &out,
		In:       strings.NewReader(""),
	})
	if err != nil || !res.Stopped {
		t.Fatalf("plan-only: %v %+v\n%s", err, res, out.String())
	}
	if !strings.Contains(out.String(), "taskwing approve "+res.RunID+"\n") {
		t.Errorf("plan-only output does not say how to approve:\n%s", out.String())
	}
	// The settings the plan was made with are saved: a bare approve must not
	// build somewhere else, or open a pull request.
	if got, err := RunFlags(home, res.RunID); err != nil || got["provider"] != "local" || got["no-pr"] != "true" {
		t.Errorf("saved flags = %v, %v", got, err)
	}
	if id, err := LatestRun(home, repo, RunPlanned); id != res.RunID {
		t.Errorf("latest planned run = %q, %v", id, err)
	}
	if id, _ := LatestRun(home, t.TempDir(), RunPlanned); id != "" {
		t.Errorf("another repository sees run %s as its own", id)
	}
	if left, _ := os.ReadDir(filepath.Join(home, "boxes")); len(left) != 0 {
		t.Errorf("plan-only started %d boxes", len(left))
	}

	// No lead and no exam writer: approving must not plan again.
	out.Reset()
	res2, err := Run(context.Background(), Options{
		Approve:  res.RunID,
		Dir:      repo,
		Provider: prov,
		AgentCmd: agent,
		Home:     home,
		LeadCmd:  "false",
		ExamCmd:  "false",
		NoPR:     true,
		Out:      &out,
		In:       strings.NewReader(""),
	})
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	if res2.RunID != res.RunID {
		t.Errorf("approve made run %s, want %s", res2.RunID, res.RunID)
	}
	checkJoined(t, repo, res2)

	// An older plan that still waits is not what a bare approve means.
	old := &runner{dir: filepath.Join(home, "runs", "tw-20200101-000000-0000")}
	_ = os.MkdirAll(old.dir, 0o700)
	old.saveJSON(runMetaFile, runMeta{Version: metaVersion, Repo: repo})
	old.saveJSON("plan.json", &Plan{})
	if id, err := LatestRun(home, repo, RunPlanned); err == nil || !strings.Contains(err.Error(), res.RunID+", is done") {
		t.Errorf("a bare approve would build %q (%v)", id, err)
	}

	if id, err := LatestRun(home, ""); id != res.RunID {
		t.Errorf("status outside a repository shows %q, %v", id, err)
	}

	// A plan is built once.
	_, err = Run(context.Background(), Options{Approve: res.RunID, Dir: repo, Provider: prov, Home: home, NoPR: true, Out: &out, In: strings.NewReader("")})
	if err == nil || !strings.Contains(err.Error(), "already approved") {
		t.Errorf("second approve: %v", err)
	}
}

func TestApproveRefusesMovedRepo(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	home := t.TempDir()
	prov := &box.Local{Root: filepath.Join(home, "boxes")}
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Task: "add a greeting and a farewell", Dir: repo, Provider: prov, Home: home,
		LeadCmd: "bash " + testdata(t, "lead.sh"), ExamCmd: "bash " + testdata(t, "exam.sh"),
		PlanOnly: true, NoPR: true, Out: &out, In: strings.NewReader(""),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Approved from the wrong repository by mistake: the plan stays as it was.
	meta := filepath.Join(home, "runs", res.RunID, runMetaFile)
	before, _ := os.ReadFile(meta)
	_, err = Run(context.Background(), Options{Approve: res.RunID, Dir: newRepo(t), Provider: prov, Home: home, NoPR: true, Flags: map[string]string{"x": "y"}, Out: &out, In: strings.NewReader("")})
	if after, _ := os.ReadFile(meta); err == nil || !strings.Contains(err.Error(), "belongs to") || !bytes.Equal(before, after) {
		t.Errorf("approve in another repository: %v\n%s", err, after)
	}
	if err := os.WriteFile(filepath.Join(repo, "more.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sh(t, repo, "git", "add", "-A")
	sh(t, repo, "git", "commit", "-q", "-m", "more")
	_, err = Run(context.Background(), Options{Approve: res.RunID, Dir: repo, Provider: prov, Home: home, NoPR: true, Out: &out, In: strings.NewReader("")})
	if err == nil || !strings.Contains(err.Error(), "moved since the plan") {
		t.Errorf("approve after a new commit: %v", err)
	}
	if id, err := LatestRun(home, repo, RunPlanned); id != res.RunID {
		t.Errorf("a refused approve used up the plan: %v", err)
	}
}

func TestApproveRejectsBadRunID(t *testing.T) {
	for _, id := range []string{"../etc", "tw-1", "tw-20261122-143005-a1b2/../x"} {
		if _, err := readRunMeta(t.TempDir(), id); err == nil || !strings.Contains(err.Error(), "not a run id") {
			t.Errorf("%q: %v", id, err)
		}
	}
}
