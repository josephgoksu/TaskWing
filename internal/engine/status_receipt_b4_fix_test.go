package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// A piece kept from the run before is credited to the agent that built it, with
// its proof and time, and one that was cut off still says so.
func TestRestoredPiecesKeepTheirRecord(t *testing.T) {
	repo := newRepo(t)
	r := bareRunner(t, repo, Options{Provider: &box.Local{Root: t.TempDir()}, Agent: "codex"})
	base := sh(t, repo, "git", "rev-parse", "HEAD")
	plan := &Plan{Cards: []Card{{ID: "c1", Title: "One"}, {ID: "c2", Title: "Two"}}}
	log := ""
	for _, id := range []string{"c1", "c2"} {
		sh(t, repo, "git", "update-ref", AgentRefPrefix+r.id+"/"+id, base)
		log += `{"ts":"2026-12-24T20:00:00Z","event":"card.dispatching","card":"` + id + `","agent":"claude","model":"opus"}` + "\n"
		if id == "c2" {
			log += `{"ts":"2026-12-24T20:01:00Z","event":"box.state","card":"c2","state":"stopped-early","why":"ran over"}` + "\n"
		}
		log += `{"ts":"2026-12-24T20:02:00Z","event":"box.state","card":"` + id + `","state":"done","proof":"proof of ` + id + `"}` + "\n"
	}
	// A later attempt that failed does not replace what is there.
	log += `{"ts":"2026-12-24T20:03:00Z","event":"card.dispatching","card":"c1","agent":"gemini","repair":true}` + "\n"
	if err := os.WriteFile(filepath.Join(r.dir, "events.jsonl"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	restored := r.restoreCards(context.Background(), plan)
	cards, err := r.build(context.Background(), plan, restored)
	if err != nil || len(cards) != 2 {
		t.Fatalf("%d cards, %v", len(cards), err)
	}
	for i, early := range []bool{false, true} {
		c := cards[i]
		if c.route.Agent != "claude" || c.route.Model != "opus" || c.proof != "proof of "+c.card.ID || c.ended.Sub(c.started) != 2*time.Minute || c.early != early || c.repaired {
			t.Errorf("piece %d: %+v, proof %q, took %s, early %v, repaired %v", i+1, c.route, c.proof, c.ended.Sub(c.started), c.early, c.repaired)
		}
	}
}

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
