package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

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
	heads := sh(t, repo, "git", "bundle", "list-heads", out)
	if !strings.HasPrefix(heads, r.base+" ") {
		t.Errorf("bundle heads = %q, want the base %s", heads, r.base)
	}
}

func TestCommitDuringPlanningStaysOutOfTheRun(t *testing.T) {
	quietSecrets(t)
	repo, home := newRepo(t), t.TempDir()
	base := sh(t, repo, "git", "rev-parse", "HEAD")
	// The lead (running in the user's checkout) commits on a new branch
	// before handing back its plan.
	lead := script(t, `git checkout -q -b moved && echo leak > leak.txt && git add -A && git commit -q -m leak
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
