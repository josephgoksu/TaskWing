package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// After taskwing doctor --clean deletes a finished run's git refs, status
// still shows its pieces as the receipt recorded them.
func TestInspectRunUsesReceiptWhenRefsAreGone(t *testing.T) {
	repo := newRepo(t)
	home := t.TempDir()
	id := "tw-20261205-230000-b4b4"
	runDir := filepath.Join(home, "runs", id)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	base := sh(t, repo, "git", "rev-parse", "HEAD")
	r := &runner{dir: runDir}
	r.saveJSON(runMetaFile, runMeta{Version: metaVersion, Task: "t", Repo: repo, Base: base, Provider: "local", Approved: true})
	r.saveJSON("plan.json", &Plan{Task: "t", Cards: []Card{
		{ID: "c1", Title: "Built", Owns: []string{"a"}, Prompt: "a"},
		{ID: "c2", Title: "Joined", Owns: []string{"b"}, Prompt: "b"},
		{ID: "c3", Title: "Stuck", Owns: []string{"c"}, Prompt: "c"},
		{ID: "c4", Title: "Never ran", Owns: []string{"d"}, Prompt: "d"},
	}})
	r.saveJSON("receipt.json", Receipt{RunID: id, Passed: 2, Total: 2, Cards: []CardReceipt{
		{ID: "c1", State: stDone},
		{ID: "c2", State: stDone, Joined: true},
		{ID: "c3", State: stStuck},
	}})
	// No refs exist: doctor --clean removed them.
	st, err := InspectRun(context.Background(), home, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{stDone, stDone, stStuck, stWaiting}
	if st.State != RunDone || len(st.Cards) != len(want) {
		t.Fatalf("status: %+v", st)
	}
	for i, w := range want {
		if st.Cards[i].State != w {
			t.Errorf("card %s: state %q, want %q", st.Cards[i].ID, st.Cards[i].State, w)
		}
	}
}
