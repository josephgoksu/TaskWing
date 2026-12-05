package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

const runMetaFile = "run.meta.json"

type runMeta struct {
	RunID    string    `json:"run_id"`
	Task     string    `json:"task"`
	Hunt     bool      `json:"hunt,omitempty"`
	Repo     string    `json:"repo"`
	Base     string    `json:"base"`
	Branch   string    `json:"branch"`
	Provider string    `json:"provider"`
	Created  time.Time `json:"created"`
}

// RunStatus is the derived state of a run rebuilt from disk, git refs and live
// boxes (PRINCIPLES.md #4, FEATURES R10, C2).
type RunStatus struct {
	RunID       string       `json:"run_id"`
	Task        string       `json:"task"`
	Repo        string       `json:"repo"`
	Base        string       `json:"base"`
	Provider    string       `json:"provider"`
	Stage       string       `json:"stage"`
	Completed   bool         `json:"completed"`
	Passed      int          `json:"passed"`
	Total       int          `json:"total"`
	PRURL       string       `json:"pr_url,omitempty"`
	Cards       []CardStatus `json:"cards"`
	LiveBoxes   []box.Box    `json:"live_boxes,omitempty"`
	HasReceipt  bool         `json:"has_receipt"`
	DurationSec float64      `json:"duration_seconds,omitempty"`
}

// CardStatus is the reconstructed status of one card in a run.
type CardStatus struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	State      string `json:"state"` // done, dispatched, waiting, stuck
	Ref        string `json:"ref,omitempty"`
	Dispatched bool   `json:"dispatched,omitempty"`
	BoxID      string `json:"box_id,omitempty"`
}

func (r *runner) saveRunMeta() {
	r.saveJSON(runMetaFile, runMeta{
		RunID:    r.id,
		Task:     r.o.Task,
		Hunt:     r.o.Hunt,
		Repo:     r.root,
		Base:     r.base,
		Branch:   r.branch,
		Provider: r.o.Provider.Name(),
		Created:  r.start.UTC(),
	})
}

// readRunMeta loads metadata saved for a run (falling back to planned.json or
// planned.used.json if run.meta.json was not written yet).
func readRunMeta(home, id string) (*runMeta, error) {
	if !runIDPattern.MatchString(id) {
		return nil, fmt.Errorf("%q is not a run id (they look like tw-20261122-143005-a1b2)", id)
	}
	dir := filepath.Join(home, "runs", id)
	var m runMeta
	if err := readJSON(filepath.Join(dir, runMetaFile), &m); err == nil {
		return &m, nil
	}
	for _, f := range []string{usedFile, plannedFile} {
		var p planned
		if err := readJSON(filepath.Join(dir, f), &p); err == nil {
			return &runMeta{RunID: id, Task: p.Task, Hunt: p.Hunt, Repo: p.Repo, Base: p.Base, Created: p.Created}, nil
		}
	}
	return nil, fmt.Errorf("no saved state found for run %s in %s", id, dir)
}

// LatestRunID returns the most recent run id under home/runs.
func LatestRunID(home string) (string, error) {
	entries, err := os.ReadDir(filepath.Join(home, "runs"))
	if err != nil {
		return "", fmt.Errorf("no runs found in %s", filepath.Join(home, "runs"))
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && runIDPattern.MatchString(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	if len(ids) == 0 {
		return "", fmt.Errorf("no runs found in %s", filepath.Join(home, "runs"))
	}
	sort.Strings(ids)
	return ids[len(ids)-1], nil
}

// eventRecord is a minimal parsed line from events.jsonl used for state recovery.
type eventRecord struct {
	Event string `json:"event"`
	Card  string `json:"card"`
	Box   string `json:"box"`
	State string `json:"state"`
	URL   string `json:"url"`
}

func readEventRecords(dir string) []eventRecord {
	f, err := os.Open(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []eventRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var rec eventRecord
		if json.Unmarshal(sc.Bytes(), &rec) == nil && rec.Event != "" {
			out = append(out, rec)
		}
	}
	return out
}

// InspectRun derives the current status of run id from events.jsonl, plan.json,
// receipt.json, host git refs and provider.List (PRINCIPLES.md #4).
func InspectRun(ctx context.Context, home, id, repoRoot string, prov box.Provider) (*RunStatus, error) {
	if id == "" {
		var err error
		if id, err = LatestRunID(home); err != nil {
			return nil, err
		}
	}
	dir := filepath.Join(home, "runs", id)
	meta, err := readRunMeta(home, id)
	if err != nil {
		return nil, err
	}
	if repoRoot == "" {
		repoRoot = meta.Repo
	}
	st := &RunStatus{
		RunID:    id,
		Task:     meta.Task,
		Repo:     meta.Repo,
		Base:     meta.Base,
		Provider: meta.Provider,
		Stage:    "planned",
	}

	var plan Plan
	_ = readJSON(filepath.Join(dir, "plan.json"), &plan)
	if plan.Task != "" && st.Task == "" {
		st.Task = plan.Task
	}

	var rec Receipt
	if readJSON(filepath.Join(dir, "receipt.json"), &rec) == nil {
		st.HasReceipt = true
		st.Passed = rec.Passed
		st.Total = rec.Total
		st.PRURL = rec.PRURL
		st.DurationSec = rec.DurationSec
		st.Completed = true
		st.Stage = "done"
	}

	evs := readEventRecords(dir)
	dispatched := map[string]bool{}
	boxByCard := map[string]string{}
	stuck := map[string]bool{}
	for _, e := range evs {
		switch e.Event {
		case "exam.approved":
			if !st.Completed {
				st.Stage = "build"
			}
		case "card.dispatching":
			dispatched[e.Card] = true
		case "card.box_created":
			boxByCard[e.Card] = e.Box
		case "box.state":
			if e.State == stStuck && e.Card != "" {
				stuck[e.Card] = true
			}
		case "pr.opened":
			st.PRURL = e.URL
		case "run.done":
			st.Completed = true
			st.Stage = "done"
		}
	}

	if prov != nil {
		if live, err := prov.List(ctx, BoxPrefix+" · "+id); err == nil {
			st.LiveBoxes = live
		}
	}

	for _, c := range plan.Cards {
		cs := CardStatus{
			ID:         c.ID,
			Title:      c.Title,
			State:      stWaiting,
			Dispatched: dispatched[c.ID],
			BoxID:      boxByCard[c.ID],
		}
		ref := AgentRefPrefix + id + "/" + c.ID
		if repoRoot != "" {
			if _, err := git(ctx, repoRoot, "rev-parse", "--verify", "--quiet", ref); err == nil {
				cs.State = stDone
				cs.Ref = ref
			}
		}
		if cs.State != stDone {
			if stuck[c.ID] {
				cs.State = stStuck
			} else if cs.Dispatched {
				cs.State = "dispatched"
			}
		}
		st.Cards = append(st.Cards, cs)
	}
	return st, nil
}

// loadResumed loads plan, exam and prior card refs for `taskwing resume <id>`.
// Cards whose refs/taskwing/<id>/<cardID> already exist on the host are
// restored as done without re-running them (FEATURES R10).
func (r *runner) loadResumed(ctx context.Context) (*Plan, []Check, []byte, map[string]*cardRun, error) {
	meta, err := readRunMeta(r.o.Home, r.id)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if meta.Repo != "" && !samePath(meta.Repo, r.root) {
		return nil, nil, nil, nil, fmt.Errorf("run %s was started in %s; run taskwing resume there", r.id, meta.Repo)
	}
	if meta.Base != "" && meta.Base != r.base {
		return nil, nil, nil, nil, fmt.Errorf("the repository moved since run %s started (at %.8s, now at %.8s)", r.id, meta.Base, r.base)
	}
	var plan Plan
	if err := readJSON(filepath.Join(r.dir, "plan.json"), &plan); err != nil {
		return nil, nil, nil, nil, err
	}
	if err := plan.Validate(0); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("run %s: the saved plan is unsafe: %w", r.id, err)
	}
	var checks []Check
	if err := readJSON(filepath.Join(r.dir, "exam", "checks.json"), &checks); err != nil {
		return nil, nil, nil, nil, err
	}
	if len(checks) == 0 {
		return nil, nil, nil, nil, fmt.Errorf("run %s: the saved exam has no checks", r.id)
	}
	patch, err := os.ReadFile(filepath.Join(r.dir, "exam", "exam.patch"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil, nil, err
	}

	// Clean up any leftover boxes from the interrupted attempt so resume never
	// creates duplicate boxes (PRINCIPLES.md #4, #6).
	if live, err := r.o.Provider.List(ctx, BoxPrefix+" · "+r.id); err == nil && len(live) > 0 {
		r.ui.say("  Cleaning up %d leftover %s from the interrupted run...", len(live), plural(len(live), "sandbox", "sandboxes"))
		for i := range live {
			_ = r.o.Provider.Destroy(ctx, &live[i])
		}
	}

	// Rebuild already-completed cards directly from host git refs.
	doneCards := map[string]*cardRun{}
	for i, c := range plan.Cards {
		ref := AgentRefPrefix + r.id + "/" + c.ID
		if _, err := git(ctx, r.root, "rev-parse", "--verify", "--quiet", ref); err != nil {
			continue
		}
		filesRaw, _ := gitRaw(ctx, r.root, "diff", "--name-only", "--no-renames", "-z", r.base, ref)
		list := splitNUL(filesRaw)
		doneCards[c.ID] = &cardRun{
			card:    c,
			n:       i + 1,
			state:   stDone,
			proof:   "restored from prior run",
			ref:     ref,
			files:   list,
			outside: c.Outside(list),
			started: time.Now(),
			ended:   time.Now(),
		}
	}
	return &plan, checks, patch, doneCards, nil
}

func samePath(a, b string) bool {
	if a == b {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}
