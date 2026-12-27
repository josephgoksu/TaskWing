// Package engine runs one TaskWing task: plan, exam, build, join, exam, pull request.
package engine

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
	"github.com/josephgoksu/TaskWing/v2/internal/proxy"
)

// BoxPrefix starts the name of every box TaskWing creates.
const BoxPrefix = "taskwing"

// RunBoxPrefix starts the name of every box a run creates ("taskwing · tw-<time> · ...").
// doctor only touches boxes with this prefix, never a base box named by hand.
const RunBoxPrefix = BoxPrefix + " · tw-"

// BranchPrefix starts every branch a run makes: taskwing/<run id> for the
// joined work, taskwing/<card id> inside a box.
const BranchPrefix = "taskwing/"

// AgentRefPrefix holds each agent's commits on this machine:
// refs/taskwing/<run id>/<card id>. doctor deletes them.
const AgentRefPrefix = "refs/taskwing/"

// NewRunID names a run: tw-<date>-<time>-<4 hex>. The random part keeps two
// runs started in the same second (two terminals, two engines) apart; they
// would otherwise share a run folder, a branch and box names.
func NewRunID() string {
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	return "tw-" + time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

// Options configure one run.
type Options struct {
	Task     string
	Dir      string // any folder inside the repository
	Provider box.Provider
	Home     string // state folder, usually ~/.taskwing

	// Shell commands for the sessions on this machine; the prompt is on stdin.
	LeadCmd   string // splits the task
	ExamCmd   string // writes the exam
	JoinCmd   string // reads the agents' joined work: conflicts, failed checks and the review; default ExamCmd
	HuntCmd   string // hunts for bugs
	LeadAgent string // agent CLI for host stages (default "claude")

	Agent    string // coding agent in each box, claude by default
	Model    string
	Effort   string
	AgentCmd string // shell command to run instead of Agent (prompt on stdin); a route wins over it
	Router   Router // per-card agents and models (FEATURES A5)

	MaxCards         int
	MaxRepairs       int               // repair rounds after failed exam checks, and the review's fix round (0 disables both)
	MaxConcurrent    map[string]int    // per-provider concurrency caps (e.g. {"claude": 2, "codex": 2})
	ResolveConflicts bool              // ask the lead to resolve merge conflicts at join (FEATURES R9)
	UseProxy         bool              // start the API key proxy even in local mode (FEATURES X4)
	PrepareCmd       string            // run in worker and exam boxes after upload (overrides .taskwing.yaml)
	Yes              bool              // skip the questions
	PlanOnly         bool              // stop after the plan and the exam; start it later with Approve
	Approve          string            // run id of a saved plan: build it without planning again
	Checks           []string          // checks of the user's own, added with Approve
	Resume           string            // run id of an interrupted run: build only what is missing
	NoPR             bool              // stop after the exam; keep the branch locally
	NoReview         bool              // skip the review of the joined change after the exam
	Keep             bool              // keep boxes after the run
	Hunt             bool              // find bugs, prove each with a failing test, then fix them
	HuntVariations   int               // ensemble hunt runs across models/wordings (default 1)
	Flags            map[string]string // the caller's settings, saved so approve and resume can repeat them
	AgentTimeout     time.Duration
	StallTimeout     time.Duration // max silence before stall watchdog triggers (default 10m; <0 disables)
	CheckTimeout     time.Duration
	Out              io.Writer
	In               io.Reader
	// Stream connects the run to a client (taskwing engine --json).
	// With a stream the run asks the client, not In, and never opens a pull
	// request when a check fails.
	Stream *Stream
	RunID  string // set by the stream; otherwise made from the time
}

func (o Options) withDefaults() Options {
	if o.Agent == "" {
		o.Agent = box.DefaultAgent
	}
	if o.JoinCmd == "" {
		o.JoinCmd = o.ExamCmd
	}
	if o.MaxCards <= 0 {
		o.MaxCards = 4
	}
	if o.AgentTimeout == 0 {
		o.AgentTimeout = 90 * time.Minute
	}
	if o.StallTimeout == 0 {
		o.StallTimeout = 10 * time.Minute
	}
	if o.CheckTimeout == 0 {
		o.CheckTimeout = 20 * time.Minute
	}
	return o
}

// canonicalAgent normalizes agent aliases (e.g. "agy" -> "antigravity").
func canonicalAgent(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	if s == "agy" {
		return "antigravity"
	}
	return s
}

// ParseMaxConcurrent parses a comma-separated list of per-provider caps such
// as "claude=2,codex=2,agy=2". Empty input returns nil.
func ParseMaxConcurrent(spec string) (map[string]int, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}
	caps := map[string]int{}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		k = canonicalAgent(k)
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if !ok || k == "" || err != nil || n <= 0 {
			return nil, fmt.Errorf("invalid --max-concurrent entry %q (expected provider=N with N > 0, e.g. claude=2,codex=2)", part)
		}
		caps[k] = n
	}
	return caps, nil
}

// Check is one exam check: a plain sentence and the command behind it.
type Check struct {
	ID        string `json:"id,omitempty"` // k1, k2... or the client's id for a check the user added
	Text      string `json:"text"`
	Command   string `json:"command"`
	Existing  bool   `json:"existing,omitempty"` // runs existing tests (failures compared against base)
	Passed    bool   `json:"passed"`
	Output    string `json:"output,omitempty"`
	User      bool   `json:"user,omitempty"`      // added by the user in the client
	Ruling    string `json:"ruling,omitempty"`    // "work" or "check" after a failure diagnosis
	Diagnosis string `json:"diagnosis,omitempty"` // plain-words failure explanation (no hidden test code)
}

// Result is what a run produced.
type Result struct {
	RunID        string
	RunDir       string
	Branch       string
	PRURL        string
	Passed       int
	Total        int
	Secrets      []string
	ScanWarnings []string // boxes whose end-of-run secret scan could not run
	AgentLogin   bool     // a sandbox held an agent's login, as expected
	Scanned      bool     // the boxes were scanned for secrets (false in local mode)
	Stopped      bool     // ended before anything was built
	Approved     bool     // the build started, so an unfinished run can be resumed
	Repairs      int      // repair rounds executed after initial exam failures (not the review's fix round)
	Review       *Review  // the review after the exam; nil with NoReview

	Screenshots   []Screenshot // of the page as it is on Branch
	NoScreenshots string       // why some or all are missing
	shotsURL      string       // where the pushed ones are, with a / at the end; empty when they could not be uploaded
}

type cardRun struct {
	mu       sync.Mutex
	card     Card
	n        int
	state    string
	thought  string
	proof    string
	err      string
	started  time.Time
	ended    time.Time
	ref      string
	files    []string
	outside  []string
	joined   bool
	leftOut  string // why the join left the piece out, empty when joined
	early    bool   // stopped when the user asked for the exam
	repaired bool   // updated during a repair round
	browser  bool   // its agent had a working browser
	route    Route
	usage    box.Usage // from agent stream-json ledger
}

func (c *cardRun) set(f func(c *cardRun)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f(c)
}

func (c *cardRun) view() cardView {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := cardView{
		n:       c.n,
		title:   c.card.Title,
		state:   c.state,
		thought: c.thought,
		route:   c.route.String(),
		started: c.started,
	}
	if c.state == stDone {
		v.thought = c.proof
		if v.thought == "" {
			v.thought = "finished"
		}
		v.took = c.ended.Sub(c.started)
	}
	if c.state == stStuck {
		v.thought = c.err
	}
	return v
}

type runner struct {
	o      Options
	s      *Stream // nil for taskwing run and hunt
	ui     *ui
	ev     *events
	root   string
	base   string
	author [2]string // the user's git name and email
	id     string
	dir    string
	start  time.Time
	meta   runMeta
	lock   *os.File // held while this process works on the run

	examNow     chan struct{} // closed when the user asks for the exam before every agent is done
	examNowOnce sync.Once

	boxesMu    sync.Mutex
	boxes      []*box.Box
	secrets    []string
	scanFailed []string
	agentLogin bool // a box held the agent's own login (expected)

	// gitMu serialises host-repository git writes (agent bundle fetches and
	// worktree add/remove) so concurrent goroutines never collide on .git lock
	// files such as commit-graph-chain.lock or packed-refs.lock.
	gitMu sync.Mutex

	notes         noteBook // between the agents of a seam
	browserAsked  bool     // the provider was asked to prepare for a browser
	noBrowser     string   // why no box of this run can have a browser
	noBrowserOnce sync.Once

	keyProxy          *proxy.Proxy
	sems              map[string]chan struct{} // per-provider concurrency caps
	stages            map[string]float64
	resolvedConflicts int
	prepareCmd        string // Options.PrepareCmd, or the repository's .taskwing.yaml
}

// timed adds the time since start to a stage of the receipt.
func (r *runner) timed(stage string, start time.Time) {
	r.stages[stage] += time.Since(start).Round(100 * time.Millisecond).Seconds()
}

func (r *runner) defaultRoute() Route { return Route{r.o.Agent, r.o.Model, r.o.Effort} }

func (r *runner) routeFor(idx int, c Card) Route { return r.o.Router.For(idx, c, r.defaultRoute()) }

func (r *runner) gitWrite(ctx context.Context, args ...string) (string, error) {
	r.gitMu.Lock()
	defer r.gitMu.Unlock()
	return git(ctx, r.root, args...)
}

// checkout puts commit ref in a throwaway worktree at wt. Whatever a killed
// git left there goes first: it stays locked, and would block every resume.
func (r *runner) checkout(ctx context.Context, wt, ref string, opts ...string) (drop func(), err error) {
	drop = func() {
		_, _ = r.gitWrite(context.Background(), "worktree", "remove", "-f", "-f", wt)
		_ = os.RemoveAll(wt)
	}
	drop()
	if _, err := r.gitWrite(ctx, append(append([]string{"worktree", "add", "-f", "-f", "-q", "--detach"}, opts...), wt, ref)...); err != nil {
		drop()
		return nil, err
	}
	return drop, nil
}

func newRunner(o Options) *runner {
	o = o.withDefaults()
	r := &runner{o: o, s: o.Stream, ui: newUI(o.Out, o.In), start: time.Now(), examNow: make(chan struct{}), stages: map[string]float64{}}
	if len(o.MaxConcurrent) > 0 {
		r.sems = make(map[string]chan struct{}, len(o.MaxConcurrent))
		for k, n := range o.MaxConcurrent {
			if n > 0 {
				r.sems[canonicalAgent(k)] = make(chan struct{}, n)
			}
		}
	}
	if r.s != nil {
		r.examNow = r.s.examNow
	}
	return r
}

// Run executes one task end to end.
func Run(ctx context.Context, o Options) (*Result, error) {
	r := newRunner(o)
	defer func() { r.lock.Close() }() // last, when everything about the run is written
	if saved := o.Approve + o.Resume; saved != "" {
		if IsRunID(saved) {
			if err := r.claim(saved); err != nil {
				return nil, err
			}
		}
		m, err := readRunMeta(o.Home, saved)
		switch {
		case err != nil:
			return nil, err
		case o.Approve != "" && m.Approved:
			return nil, fmt.Errorf("run %s was already approved; taskwing status %s shows how it went", saved, saved)
		case o.Resume != "" && !m.Approved:
			return nil, fmt.Errorf("nobody approved the plan of run %s yet: taskwing approve %s", saved, saved)
		case o.Resume != "" && m.Provider != "" && m.Provider != o.Provider.Name():
			return nil, fmt.Errorf("run %s left its sandboxes in %s: add --provider %s", saved, m.Provider, m.Provider)
		}
		var done Receipt
		if readJSON(filepath.Join(o.Home, "runs", saved, "receipt.json"), &done) == nil && done.PRURL != "" {
			return nil, fmt.Errorf("run %s is finished: %s", saved, done.PRURL)
		}
		r.meta = *m
		r.o.Task, r.o.Hunt, r.o.RunID = m.Task, m.Hunt, saved
	}
	res, err := r.run(ctx)
	if r.keyProxy != nil {
		_ = r.keyProxy.Close()
	}
	// Whatever failed on the way, a run that ended because ctx did is a stop.
	if err != nil && ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
		err = fmt.Errorf("%w (%v)", ctx.Err(), err)
	}
	r.cleanup()
	if res != nil {
		r.noteScan(res) // boxes deleted on the way to an error were scanned too
	}
	r.ev.log("run.done", map[string]any{"error": errString(err)})
	r.ev.close()
	return res, err
}

func (r *runner) noteScan(res *Result) {
	r.boxesMu.Lock()
	defer r.boxesMu.Unlock()
	res.Secrets = append([]string(nil), r.secrets...)
	res.ScanWarnings = append([]string(nil), r.scanFailed...)
	res.AgentLogin = r.agentLogin
}

func errString(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "it was stopped by hand"
	}
	return err.Error()
}

// startProxy starts the API key proxy for boxes that can reach this machine
// (PRINCIPLES.md #3, X4).
func (r *runner) startProxy() error {
	h, ok := r.o.Provider.(box.HostReacher)
	if !ok || (!r.o.Provider.Sandboxed() && !r.o.UseProxy) {
		return nil
	}
	keys, upstreams := proxy.KeysFromEnv()
	if len(keys) == 0 {
		return nil
	}
	listen, host := h.HostAddr()
	kp, err := proxy.Start(proxy.Config{ListenAddr: listen, AdvertiseHost: host, Keys: keys, Upstreams: upstreams})
	if err != nil {
		return err
	}
	r.keyProxy = kp
	r.ev.log("proxy.started", map[string]any{"url": kp.BaseURL(), "routes": len(keys)})
	return nil
}

func (r *runner) run(ctx context.Context) (*Result, error) {
	o := r.o
	if strings.TrimSpace(o.Task) == "" && !o.Hunt {
		return nil, errors.New("no task given")
	}
	if err := Problems(ctx, r.preflight(ctx)); err != nil {
		return nil, err
	}
	if p, ok := o.Provider.(box.Preparer); ok {
		if err := p.Prepare(ctx, o.Out); err != nil {
			return nil, err
		}
	}
	if r.id == "" {
		id := cmp.Or(o.RunID, NewRunID())
		if err := os.MkdirAll(filepath.Join(o.Home, "runs", id, "logs"), dirPerm); err != nil {
			return nil, err
		}
		if err := r.claim(id); err != nil {
			return nil, err
		}
	}
	var err error
	res := &Result{RunID: r.id, RunDir: r.dir, Branch: BranchPrefix + r.id, Scanned: o.Provider.Sandboxed()}
	if r.ev, err = openEvents(r.dir); err != nil {
		return res, err
	}
	if err := r.startProxy(); err != nil {
		return res, err
	}
	r.meta.Provider, r.meta.Flags = o.Provider.Name(), o.Flags
	if r.meta.Created.IsZero() {
		r.meta.Version, r.meta.Task, r.meta.Hunt, r.meta.Repo, r.meta.Base, r.meta.Created = metaVersion, o.Task, o.Hunt, r.root, r.base, r.start.UTC()
		r.ev.log("run.created", map[string]any{"task": o.Task, "repo": r.root, "base": r.base, "provider": o.Provider.Name(), "agent": o.Agent})
	}
	r.saveJSON(runMetaFile, r.meta)
	r.ui.banner(r.id, o.Provider.Name()+" · "+filepath.Base(r.root)+" @ "+r.base[:8])
	if !o.Provider.Sandboxed() {
		r.ui.say("%s", r.ui.amber("Local mode: agents run on this machine with your own login. This is for testing, not a sandbox."))
	}

	// 1. Plan and exam (or hunt), then the user's yes. The exam session never
	// sees the plan, and the lead never sees the exam.
	if o.Hunt {
		r.ui.step(1, "Hunt")
	} else {
		r.ui.step(1, "Plan")
	}
	var (
		plan       *Plan
		checks     []Check
		patch      []byte
		userChecks []WireCheck
		restored   map[string]*cardRun
	)
	if o.Approve != "" || o.Resume != "" {
		if plan, checks, patch, err = r.loadSaved(); err != nil {
			return res, err
		}
		userChecks = r.meta.UserChecks
		r.showPlan(plan, checks, userChecks)
		if o.Resume != "" {
			restored = r.restoreCards(ctx, plan)
			r.ev.log("run.resumed", map[string]any{"restored": len(restored), "total": len(plan.Cards)})
			// The receipt of the run before: with it, this run would look
			// finished if it is interrupted too.
			_ = os.Remove(filepath.Join(r.dir, "receipt.json"))
		}
		for _, text := range o.Checks {
			r.addCheck(&userChecks, text)
		}
	} else {
		if plan, checks, patch, userChecks, err = r.planUntilApproved(ctx); err != nil {
			return res, err
		}
		if plan == nil {
			res.Stopped = true
			return res, nil
		}
	}
	res.Approved = true
	r.meta.Approved, r.meta.UserChecks = true, userChecks
	r.saveJSON(runMetaFile, r.meta)
	_ = r.ev.logSync("exam.approved", map[string]any{"checks": len(checks), "user_checks": len(userChecks)})

	// The session writing the user's checks stops when the run does, however
	// it ends, and is waited for, so it never outlives the run.
	uctx, stopUserExam := context.WithCancel(ctx)
	userExam := r.startUserExam(uctx, plan.Interface, userChecks)
	defer func() {
		stopUserExam()
		if userExam != nil {
			<-userExam
		}
	}()
	// Set only once the exam will run: a stop above is not a failed exam (exit 3).
	res.Total = len(checks)

	// 2. Build: one box and one agent per card (skipping restored cards on resume).
	r.stage(2, "build")
	t := time.Now()
	cards, err := r.build(ctx, plan, restored)
	r.timed("build", t)
	if err != nil {
		return res, err
	}

	// The user's own checks were written into tests while the agents built.
	var userPatch []byte
	if userExam != nil {
		if len(userExam) == 0 {
			r.ui.say("  Waiting for the tests of your own checks...")
		}
		select {
		case u := <-userExam:
			userExam = nil
			checks, userPatch = append(checks, u.checks...), u.patch
			res.Total = len(checks)
		case <-ctx.Done():
			return res, ctx.Err()
		}
	}

	// 3. Join the work on one branch and run the exam in a clean box.
	r.stage(3, "exam")
	// Free the branch so the user can check it out (or delete it), even when
	// the join fails; it stays in the repository.
	defer func() {
		_, _ = r.gitWrite(context.Background(), "worktree", "remove", "--force", filepath.Join(r.dir, "join"))
	}()
	joinAndExam := func() error {
		t := time.Now()
		if err := r.join(ctx, plan, cards, res.Branch); err != nil {
			return err
		}
		r.timed("join", t)
		for _, cr := range cards {
			if cr.joined {
				r.s.card(cr)
			} else if cr.state == stDone {
				r.s.leftOut(cr)
			}
		}
		t = time.Now()
		err := r.exam(ctx, checks, patch, userPatch)
		r.timed("exam", t)
		res.Passed = countPassed(checks)
		return err
	}
	if err := joinAndExam(); err != nil {
		return res, err
	}
	initialPassed := res.Passed

	// Repair (FEATURES E6, E7): a session explains the failures in plain
	// words, and the pieces it blames get another try.
	for round := 1; res.Passed < res.Total && round <= o.MaxRepairs; round++ {
		t = time.Now()
		repaired, err := r.repairFailedCards(ctx, plan, cards, checks, round)
		r.timed("repair", t)
		if err != nil {
			return res, err
		}
		if repaired == 0 {
			break
		}
		res.Repairs++
		if err := joinAndExam(); err != nil {
			return res, err
		}
	}

	if err := r.takeShots(ctx, plan, cards, res); err != nil {
		return res, err
	}

	// Review (after the exam and its repairs, before anything says the run is
	// done): a session reads the joined change, and the pieces it blames get
	// one fix round. It never fails the run; a stop does.
	if !o.NoReview {
		rev, err := r.review(ctx, plan, cards, checks, res, joinAndExam)
		res.Review = rev
		if err != nil {
			return res, err
		}
	}

	r.s.examResult(checks)
	// Every box is scanned and deleted by now (agent boxes in build, the exam
	// box when exam returned): the summary and the pull request report this.
	r.noteScan(res)
	r.saveJSON("exam-results.json", checks)
	var usage map[string]proxy.CardUsage
	if r.keyProxy != nil {
		usage = r.keyProxy.Usage()
	}
	rec := r.buildReceipt(plan, cards, res, initialPassed, usage)
	r.saveJSON("receipt.json", rec)

	// 4. Pull request, pushed from this machine.
	r.ui.step(4, "Pull request")
	if o.NoPR {
		r.ui.say("  Skipped (--no-pr). The joined work is on branch %s.", res.Branch)
		r.summary(res, rec)
		return res, nil
	}
	if failed := res.Total - res.Passed; failed > 0 && !o.Yes {
		// approve and resume are run by coding agents, whose shell cannot
		// answer: asking would wait on an input that never ends.
		open := false
		if r.s == nil && (r.ui.inTTY || o.Approve+o.Resume == "") {
			if open, err = r.ui.ask(ctx, fmt.Sprintf("  %d of %d checks failed. Open the draft pull request anyway?", failed, res.Total)); err != nil {
				return res, err
			}
		}
		if !open {
			r.ui.say("  Not opened: %d of %d checks failed. The joined work is on branch %s.", failed, res.Total, res.Branch)
			r.summary(res, rec)
			return res, nil
		}
	}
	r.s.stage("pr")
	t = time.Now()
	res.PRURL, err = r.openPR(ctx, plan, cards, checks, res, rec)
	r.timed("pr", t)
	if err != nil {
		return res, err
	}
	rec.PRURL = res.PRURL
	r.saveJSON("receipt.json", rec)
	r.ev.log("pr.opened", map[string]any{"url": res.PRURL})
	r.s.prOpened(res.PRURL)
	r.summary(res, rec)
	return res, nil
}

// stage tells the user, a client and the run's log that a stage began.
func (r *runner) stage(n int, name string) {
	r.ui.step(n, stageLabels[n-1])
	r.s.stage(name)
	r.ev.log("run.stage", map[string]any{"state": name})
}

func countPassed(checks []Check) int {
	n := 0
	for _, c := range checks {
		if c.Passed {
			n++
		}
	}
	return n
}

// planUntilApproved plans, shows the plan and asks, until the user says yes.
// A nil plan means the run ends here with nothing started; the plan stays
// saved, so taskwing approve can still start it.
func (r *runner) planUntilApproved(ctx context.Context) (*Plan, []Check, []byte, []WireCheck, error) {
	var userChecks []WireCheck
	for {
		t := time.Now()
		work, intro := r.planAndExam, "The lead agent is splitting the task. A separate session is writing the exam."
		if r.o.Hunt {
			work, intro = r.hunt, "A session is reading the code and writing a failing test for each bug it suspects."
		}
		r.ui.say("  %s", intro)
		plan, checks, patch, err := work(ctx)
		r.timed("plan", t)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		if len(plan.Cards) == 0 {
			r.ui.say("\n  No bug could be proven with a failing test. Nothing to fix.")
			return nil, nil, nil, nil, nil
		}
		r.showPlan(plan, checks, userChecks)
		answer := ""
		switch {
		case r.s != nil:
			// The client shows the plan; the user approves it there (with
			// checks of their own) or asks the lead for a new one.
			c, err := r.s.askApproval(ctx, plan, checks)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			if answer = "r"; c.Type == "plan.approve" {
				answer, userChecks = "y", c.Checks
			}
		case r.o.PlanOnly:
		case r.o.Yes:
			answer = "y"
		default:
			if answer, err = r.askPlan(ctx, plan, &userChecks); err != nil {
				return nil, nil, nil, nil, err
			}
		}
		switch answer {
		case "y":
			return plan, checks, patch, userChecks, nil
		case "r":
			r.ev.log("plan.redo", nil)
			r.forgetExam()
			r.s.stage("planning")
			r.ui.say("\n  Asking for a new plan.")
		default:
			r.meta.UserChecks = userChecks
			r.saveJSON(runMetaFile, r.meta)
			r.ui.say("\n  Nothing has started. The plan is saved.")
			r.ui.say("  Start it:       taskwing approve %s", r.id)
			r.ui.say(`  With a check:   taskwing approve %s --check "<what must be true>"`, r.id)
			return nil, nil, nil, nil, nil
		}
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func sandboxWord(p box.Provider) string {
	if p.Sandboxed() {
		return p.Name() + " sandboxes"
	}
	return "local folders"
}

// askPlan asks for the user's yes on a plan. Besides y and n, the user can
// type r for a new plan, or any sentence to add a check of their own; it is
// listed and the question comes again. It returns "y", "n" or "r".
func (r *runner) askPlan(ctx context.Context, plan *Plan, mine *[]WireCheck) (string, error) {
	n := len(plan.Cards)
	q := fmt.Sprintf("\nStart %d %s in %s? This is the exam they must pass.", n, plural(n, "agent", "agents"), sandboxWord(r.o.Provider))
	if r.o.Hunt {
		q = fmt.Sprintf("\nFix %d %s, one agent each in %s?", n, plural(n, "bug", "bugs"), sandboxWord(r.o.Provider))
	}
	q += "\n" + r.ui.dim("  y start · n not now · r new plan · or type a check of your own to add it") + "\n> "
	r.ui.dropTyped()
	for {
		line, err := r.ui.prompt(ctx, q)
		if err != nil {
			return "", err
		}
		switch strings.ToLower(line) {
		case "y", "yes":
			return "y", nil
		case "r", "redo":
			return "r", nil
		case "", "n", "no", "q":
			return "n", nil
		}
		r.addCheck(mine, line)
	}
}

// addCheck adds a check of the user's own to the exam.
func (r *runner) addCheck(mine *[]WireCheck, text string) {
	if text = strings.TrimSpace(text); text == "" {
		return
	}
	c := WireCheck{ID: fmt.Sprintf("u%d", len(*mine)+1), Text: text, AddedBy: "user"}
	*mine = append(*mine, c)
	r.ev.log("exam.user.added", map[string]any{"id": c.ID})
	r.ui.say("  %s %s %s", r.ui.green("+"), text, r.ui.dim("(its tests are written while the agents build; they never see them)"))
}

// saveJSON writes v into the run folder. The run goes on if it fails (these
// files are records, not inputs), but the user hears about it.
func (r *runner) saveJSON(name string, v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(r.dir, name), append(b, '\n'), filePerm)
	}
	if err != nil {
		r.ui.say("  %s could not save %s: %v", r.ui.amber("!"), name, err)
	}
}

// forgetExam deletes the last plan and exam before the lead plans again: the
// lead's tools can read files on this machine, and it must never see the
// tests, nor the new exam session the old plan.
func (r *runner) forgetExam() {
	_ = os.Remove(filepath.Join(r.dir, "plan.json"))
	_ = os.RemoveAll(filepath.Join(r.dir, "exam"))
	_ = os.Remove(filepath.Join(r.dir, "logs", "exam-writer.log"))
}

func (r *runner) summary(res *Result, rec *Receipt) {
	r.ui.say("")
	score := fmt.Sprintf("%d of %d checks passed", res.Passed, res.Total)
	if res.Passed == res.Total {
		score = r.ui.green(score)
	} else {
		score = r.ui.red(score)
	}
	extra := ""
	if res.Repairs > 0 {
		extra = fmt.Sprintf(" (%d %s)", res.Repairs, plural(res.Repairs, "repair", "repairs"))
	}
	r.ui.say("%s  %s%s · %s", r.ui.bold("Done"), score, extra, dur(time.Since(r.start)))
	if r.ui.tty {
		var sp []string
		for _, k := range []string{"plan", "build", "join", "exam", "repair", "page", "review", "pr"} {
			if sec, ok := rec.StageSec[k]; ok && sec >= 0.5 {
				sp = append(sp, fmt.Sprintf("%s %s", k, dur(time.Duration(sec*float64(time.Second)))))
			}
		}
		if len(sp) > 0 {
			r.ui.say("  %s", r.ui.dim("Stages: "+strings.Join(sp, " · ")))
		}
	}
	if res.Review != nil {
		r.ui.say("  %s", reviewLine(res.Review))
	}
	if res.PRURL != "" {
		r.ui.say("  Pull request: %s", res.PRURL)
	}
	if rec.InputTokens > 0 || rec.OutputTokens > 0 {
		r.ui.say("  Tokens: %d in / %d out, about $%.2f", rec.InputTokens, rec.OutputTokens, rec.EstimatedUSD)
	}
	mark := " "
	if len(res.Secrets)+len(res.ScanWarnings) > 0 {
		mark = r.ui.red("!")
	}
	r.ui.say("%s %s", mark, scanLine(res))
	r.ui.say("  Everything about this run: %s", r.dir)
}
