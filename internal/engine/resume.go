package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
	"github.com/josephgoksu/TaskWing/v2/internal/proc"
)

// A run keeps what approve, resume and status need in run.meta.json. The rest
// of its state is derived: plan.json, the exam, the event log, git refs and
// the provider's boxes (PRINCIPLES.md #4).
const (
	runMetaFile = "run.meta.json"
	lockFile    = "run.lock" // held by the process working on the run
	metaVersion = 2
)

type runMeta struct {
	Version    int               `json:"version"`
	Task       string            `json:"task"`
	Hunt       bool              `json:"hunt,omitempty"`
	Repo       string            `json:"repo"`
	Base       string            `json:"base"`
	Branch     string            `json:"branch"` // the pull request's target
	Provider   string            `json:"provider"`
	Created    time.Time         `json:"created"`
	Approved   bool              `json:"approved"`
	UserChecks []WireCheck       `json:"user_checks,omitempty"`
	Joined     string            `json:"joined,omitempty"` // the joined branch as TaskWing left it
	Flags      map[string]string `json:"flags,omitempty"`
}

var runIDPattern = regexp.MustCompile(`^tw-\d{8}-\d{6}-[0-9a-f]{4}$`)

// IsRunID reports whether s is the id of a run.
func IsRunID(s string) bool { return runIDPattern.MatchString(s) }

func readRunMeta(home, id string) (*runMeta, error) {
	if !IsRunID(id) {
		return nil, fmt.Errorf("%q is not a run id (they look like tw-20261122-143005-a1b2)", id)
	}
	dir := filepath.Join(home, "runs", id)
	var m runMeta
	if err := readJSON(filepath.Join(dir, runMetaFile), &m); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("no saved run %s in %s", id, filepath.Dir(dir))
		}
		return nil, err
	}
	if m.Version < metaVersion {
		m.Approved = true // alpha.9 and older saved this file on approval
	}
	return &m, nil
}

// RunFlags returns the settings run id was started with.
func RunFlags(home, id string) (map[string]string, error) {
	m, err := readRunMeta(home, id)
	if err != nil {
		return nil, err
	}
	if m.Flags == nil { // a run of alpha.9 or older
		m.Flags = map[string]string{"provider": m.Provider}
	}
	return m.Flags, nil
}

// LatestRun returns the newest run of the repository at repo ("": of any). It
// must be in one of these states (none: any): an older plan that still waits is never
// picked instead, or approve would build one the user has forgotten.
func LatestRun(home, repo string, states ...string) (string, error) {
	entries, _ := os.ReadDir(filepath.Join(home, "runs"))
	for _, e := range slices.Backward(entries) {
		m, err := readRunMeta(home, e.Name())
		if err != nil || (repo != "" && !samePath(m.Repo, repo)) {
			continue
		}
		if st := runState(filepath.Join(home, "runs", e.Name()), m); len(states) > 0 && !slices.Contains(states, st) {
			return "", fmt.Errorf("the latest run here, %s, is %s, not %s; for another one give its id", e.Name(), st, states[0])
		}
		return e.Name(), nil
	}
	return "", errors.New("no runs here yet: taskwing run \"<task>\"")
}

// The states of a run.
const (
	RunPlanned     = "waiting for your yes"
	RunRunning     = "running"
	RunInterrupted = "interrupted"
	RunStopped     = "stopped before a plan"
	RunDone        = "done"
)

func runState(dir string, m *runMeta) string {
	has := func(f string) bool { _, err := os.Stat(filepath.Join(dir, f)); return err == nil }
	switch {
	case Running(dir):
		return RunRunning
	case has("receipt.json"):
		return RunDone
	case m.Approved:
		return RunInterrupted
	case has("plan.json"):
		return RunPlanned
	}
	return RunStopped
}

// Running reports whether a process works on the run in dir right now. The
// system frees the lock however that process ends.
func Running(dir string) bool {
	return proc.Locked(filepath.Join(dir, lockFile))
}

// claim takes run id for this process. Two of them would build the same
// pieces, and resume would delete the boxes of a run that is still going.
func (r *runner) claim(id string) (err error) {
	r.id, r.dir = id, filepath.Join(r.o.Home, "runs", id)
	if r.lock, err = proc.Lock(filepath.Join(r.dir, lockFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("run %s is still going; taskwing status %s shows it", id, id)
	}
	return nil
}

// RunStatus is the state of a run, rebuilt from disk, git refs and live boxes
// (FEATURES R10, C2).
type RunStatus struct {
	RunID, Task, Provider string
	State                 string // one of the Run... states
	Stage                 string // build or exam, once approved
	Error                 string // why it stopped
	Passed, Total         int    // exam checks, once done
	PRURL                 string
	Seconds               float64
	Next                  string // the command that goes on from here
	Cards                 []CardStatus
	LiveBoxes             int
}

// CardStatus is the state of one card in a run.
type CardStatus struct {
	ID, Title string
	State     string // waiting, working, done or stuck
}

// eventRecord is a minimal parsed line from events.jsonl used for state recovery.
type eventRecord struct {
	Event  string    `json:"event"`
	TS     time.Time `json:"ts"`
	Card   string    `json:"card"`
	Error  string    `json:"error"`
	State  string    `json:"state"`
	Proof  string    `json:"proof"`
	Agent  string    `json:"agent"`
	Model  string    `json:"model"`
	Repair bool      `json:"repair"`
	N      int       `json:"n"` // a note.* event: its number, sender, receiver, kind and text
	From   string    `json:"from"`
	To     string    `json:"to"`
	Kind   string    `json:"kind"`
	Text   string    `json:"text"`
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

// InspectRun derives the status of run id (PRINCIPLES.md #4).
func InspectRun(ctx context.Context, home, id string, prov box.Provider) (*RunStatus, error) {
	m, err := readRunMeta(home, id)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(home, "runs", id)
	st := &RunStatus{RunID: id, Task: m.Task, Provider: m.Provider, State: runState(dir, m)}
	stuck, working := map[string]bool{}, map[string]bool{}
	for _, e := range readEventRecords(dir) {
		switch e.Event {
		case "run.stage":
			st.Stage, st.Error = e.State, ""
		case "card.dispatching":
			working[e.Card], stuck[e.Card] = true, false
		case "box.state":
			if e.State == stStuck {
				stuck[e.Card] = true
			}
		case "run.done":
			st.Error = e.Error
		}
	}
	// A finished run's receipt records each piece's final state; it outlives
	// the git refs, which taskwing doctor --clean deletes. During a resume it
	// is the receipt of the run before.
	var rec Receipt
	recorded := map[string]string{}
	if st.State == RunDone && readJSON(filepath.Join(dir, "receipt.json"), &rec) == nil {
		st.Passed, st.Total, st.PRURL, st.Seconds = rec.Passed, rec.Total, rec.PRURL, rec.DurationSec
		for _, c := range rec.Cards {
			recorded[c.ID] = c.State
		}
	}
	if prov != nil {
		live, _ := prov.List(ctx, BoxPrefix+" · "+id)
		st.LiveBoxes = len(live)
	}
	var plan Plan
	_ = readJSON(filepath.Join(dir, "plan.json"), &plan)
	missing := false
	for _, c := range plan.Cards {
		cs := CardStatus{ID: c.ID, Title: c.Title, State: stWaiting}
		switch {
		case recorded[c.ID] == stDone, hasRef(ctx, m.Repo, AgentRefPrefix+id+"/"+c.ID):
			cs.State = stDone
		case recorded[c.ID] == stStuck, stuck[c.ID]:
			cs.State = stStuck
			missing = true
		case working[c.ID] && st.State == RunRunning:
			cs.State = stWorking
		}
		st.Cards = append(st.Cards, cs)
	}
	switch {
	case st.State == RunPlanned:
		st.Next = "taskwing approve " + id
	case st.State == RunInterrupted, st.State == RunDone && st.PRURL == "" && missing, st.State == RunDone && st.PRURL == "" && st.Passed == st.Total && m.Flags["no-pr"] != "true":
		st.Next = "taskwing resume " + id
	case st.State == RunDone && st.PRURL == "":
		st.Next = "git switch " + BranchPrefix + id
	}
	return st, nil
}

func hasRef(ctx context.Context, repo, ref string) bool {
	_, err := git(ctx, repo, "rev-parse", "--verify", "--quiet", ref)
	return err == nil
}

// loadSaved reads a saved plan and its exam back.
func (r *runner) loadSaved() (*Plan, []Check, []byte, error) {
	var plan Plan
	if err := readJSON(filepath.Join(r.dir, "plan.json"), &plan); err != nil {
		return nil, nil, nil, err
	}
	if err := plan.Validate(0); err != nil {
		return nil, nil, nil, fmt.Errorf("run %s: the saved plan is unsafe: %w", r.id, err)
	}
	checks, patch, err := r.readExam("exam")
	if err != nil {
		return nil, nil, nil, fmt.Errorf("run %s: %w", r.id, err)
	}
	return &plan, checks, patch, nil
}

// readExam reads back what an exam session wrote (name as in examSession).
func (r *runner) readExam(name string) (checks []Check, patch []byte, err error) {
	if err = readJSON(filepath.Join(r.dir, name, "checks.json"), &checks); err != nil {
		return nil, nil, err
	}
	if len(checks) == 0 {
		return nil, nil, errors.New("the saved exam has no checks")
	}
	if patch, err = os.ReadFile(filepath.Join(r.dir, name, "exam.patch")); err != nil {
		return nil, nil, fmt.Errorf("the saved exam is missing: %w", err)
	}
	return checks, patch, nil
}

// restoreCards finds the pieces an interrupted run already finished, so they
// are not built again (FEATURES R10). Boxes it left behind are deleted first:
// a second box for one piece is work paid twice (PRINCIPLES.md #6).
func (r *runner) restoreCards(ctx context.Context, plan *Plan) map[string]*cardRun {
	if live, err := r.o.Provider.List(ctx, BoxPrefix+" · "+r.id); err == nil && len(live) > 0 && !r.o.Keep {
		r.ui.say("  Cleaning up %d leftover %s from the interrupted run...", len(live), plural(len(live), "sandbox", "sandboxes"))
		for i := range live {
			r.track(&live[i])
			r.destroy(&live[i])
		}
	}
	// What the earlier run wrote down about each piece, for the pull request.
	began, was := map[string]*cardRun{}, map[string]*cardRun{}
	var kept map[string]*cardRun // before a review's fix round, which may be undone
	recs := readEventRecords(r.dir)
	r.notes.all, r.notes.last = pastNotes(recs)
	for _, e := range recs {
		switch e.Event {
		case "review.started":
			kept = maps.Clone(was)
		case "review.undone":
			was = kept
		}
		cr := began[e.Card]
		if e.Event == "card.dispatching" {
			began[e.Card] = &cardRun{route: Route{Agent: e.Agent, Model: e.Model}, started: e.TS, repaired: e.Repair, browser: e.Repair && cr != nil && cr.browser}
			continue
		}
		if e.Event == "browser.ready" && cr != nil {
			cr.browser = true
		}
		if e.Event != "box.state" || cr == nil {
			continue
		}
		switch e.State {
		case "stopped-early":
			cr.early = true
		case stDone:
			cr.proof, cr.ended, was[e.Card] = e.Proof, e.TS, cr
		}
	}
	done := map[string]*cardRun{}
	for i, c := range plan.Cards {
		ref := AgentRefPrefix + r.id + "/" + c.ID
		if !hasRef(ctx, r.root, ref) {
			continue
		}
		cr := was[c.ID]
		if cr == nil {
			cr = &cardRun{started: time.Now(), ended: time.Now()}
		}
		cr.card, cr.n, cr.state = c, i+1, stDone
		if r.landed(ctx, cr, ref) == nil {
			done[c.ID] = cr
		}
	}
	return done
}

func samePath(a, b string) bool {
	if a == b {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("could not read the saved %s: %w", filepath.Base(path), err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("the saved %s is damaged: %w", filepath.Base(path), err)
	}
	return nil
}
