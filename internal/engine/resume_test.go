package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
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

	r := &runner{id: id, dir: runDir, root: repo, base: base, o: Options{Task: "resume test", Provider: &box.Local{Root: filepath.Join(home, "boxes")}}}
	r.saveRunMeta()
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
	ev.logSync("card.dispatching", map[string]any{"card": "c1"})
	ev.logSync("card.dispatching", map[string]any{"card": "c2"})
	ev.close()

	st, err := InspectRun(context.Background(), home, id, repo, r.o.Provider)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Cards) != 2 {
		t.Fatalf("got %d cards, want 2", len(st.Cards))
	}
	if st.Cards[0].State != stDone || st.Cards[0].Ref != AgentRefPrefix+id+"/c1" {
		t.Fatalf("card 1 should be restored as done: %+v", st.Cards[0])
	}
	if st.Cards[1].State != "dispatched" || !st.Cards[1].Dispatched {
		t.Fatalf("card 2 should be marked dispatched (in-flight when crashed): %+v", st.Cards[1])
	}
}
