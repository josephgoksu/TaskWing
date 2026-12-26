package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/agent"
	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

func (r *runner) build(ctx context.Context, plan *Plan, restored map[string]*cardRun) ([]*cardRun, error) {
	// Not repo.bundle: alpha.14 and older saved a git bundle under that name.
	repoBundle := filepath.Join(r.dir, "repo.pack")
	if _, err := os.Stat(repoBundle); err != nil {
		if err := r.bundleBase(ctx, repoBundle); err != nil {
			return nil, err
		}
	}
	cards := make([]*cardRun, len(plan.Cards))
	var toRun []*cardRun
	for i, c := range plan.Cards {
		if prev, ok := restored[c.ID]; ok && prev != nil {
			prev.n = i + 1
			if prev.route.Agent == "" {
				prev.route = r.routeFor(i, c)
			}
			cards[i] = prev
			continue
		}
		cr := &cardRun{
			card:    c,
			n:       i + 1,
			route:   r.routeFor(i, c),
			state:   stWaiting,
			thought: "starting a sandbox",
			started: time.Now(),
		}
		cards[i] = cr
		toRun = append(toRun, cr)
	}
	if len(restored) > 0 {
		r.ui.say("  Restored %d completed %s from prior run; building %d remaining.", len(restored), plural(len(restored), "piece", "pieces"), len(toRun))
	}
	if len(toRun) == 0 {
		return cards, nil
	}

	if err := r.prepareBrowser(ctx, toRun); err != nil {
		return nil, err
	}
	r.openNotes(plan, restored)

	var wg sync.WaitGroup
	for _, cr := range toRun {
		wg.Add(1)
		go func(cr *cardRun) {
			defer wg.Done()
			prompt := func(repo string) string { return workerPrompt(plan, cr.card, cr.n, repo) }
			r.executeCard(ctx, cr, repoBundle, prompt, fmt.Sprintf("agent-%02d", cr.n), false)
		}(cr)
	}

	// In the terminal, "e" + Enter asks for the exam now, like exam.now
	// does for a client.
	building := make(chan struct{})
	// Only a person at a terminal: piped answers meant for a later question
	// must not be read here.
	if r.s == nil && r.ui.inTTY {
		if r.ui.tty {
			r.ui.hint = "type e + Enter to run the exam now with what the agents have so far"
		}
		go func() {
			for {
				select {
				case line, ok := <-r.ui.lines():
					if !ok {
						return
					}
					if strings.EqualFold(line, "e") {
						r.examNowOnce.Do(func() { close(r.examNow) })
						r.ui.say("  Running the exam now: each agent stops and its work so far is kept.")
						return
					}
				case <-building:
					return
				}
			}
		}()
	}
	// The live board, until every agent has finished. On Ctrl-C each card
	// stops its own agent and the boxes are cleaned up after.
	r.watch("Build", time.Now(), cards, wg.Wait)
	close(building)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	var ok int
	for _, cr := range cards {
		if cr.state == stDone {
			ok++
		}
	}
	if ok == 0 {
		return cards, errors.New("no agent finished its piece; logs are in " + filepath.Join(r.dir, "logs"))
	}
	return cards, nil
}

// watch draws the live squares while work runs.
func (r *runner) watch(stage string, started time.Time, cards []*cardRun, work func()) {
	done := make(chan struct{})
	go func() { defer close(done); work() }()
	interval := time.Second
	if r.ui.tty {
		interval = 250 * time.Millisecond
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	last := map[int]string{}
	for loop := true; loop; {
		select {
		case <-done:
			loop = false
		case <-tick.C:
		}
		views := make([]cardView, len(cards))
		for i, cr := range cards {
			r.s.card(cr)
			views[i] = cr.view()
			if !r.ui.tty && last[i] != views[i].state {
				last[i] = views[i].state
				r.ui.say("  %02d %s %s  %s", views[i].n, views[i].state, views[i].title, views[i].thought)
			}
		}
		r.ui.board(stage, started, views)
	}
	r.ui.release()
}

// executeCard runs one card (initial build or repair round) in a fresh sandbox
// and pulls its commits back to the host. logName names its files in logs/.
func (r *runner) executeCard(ctx context.Context, cr *cardRun, bundlePath string, prompt func(repoDir string) string, logName string, isRepair bool) bool {
	fail := func(format string, a ...any) bool {
		msg := fmt.Sprintf(format, a...)
		cr.set(func(c *cardRun) { c.state, c.err, c.ended = stStuck, msg, time.Now() })
		r.ev.log("box.state", map[string]any{"card": cr.card.ID, "state": stStuck, "why": msg})
		return false
	}
	doing := func(what string) { cr.set(func(c *cardRun) { c.thought = what }) }
	// "Run the exam now" ends the build, never a repair (which comes after the
	// exam): a nil channel does not fire.
	var examNow <-chan struct{}
	var nc *noteCard // nil: no notes in a repair, or without a seam
	if !isRepair {
		examNow = r.examNow
		nc = r.notes.cards[cr.card.ID]
	}
	defer r.finishNotes(nc) // every way out: a note must not wait for an agent that is gone
	examStarted := func() bool {
		select {
		case <-examNow:
			return true
		default:
			return false
		}
	}
	if examStarted() {
		return fail("the exam started before this agent did")
	}

	rt := r.routeFor(cr.n-1, cr.card)
	cr.set(func(c *cardRun) { c.route = rt })

	// Record dispatch durably BEFORE creating the sandbox (PRINCIPLES.md #6, P1).
	if err := r.ev.logSync("card.dispatching", map[string]any{"card": cr.card.ID, "agent": rt.Agent, "model": rt.Model, "repair": isRepair}); err != nil {
		return fail("could not write the run's log: %v", err)
	}
	name := fmt.Sprintf("%s · %s · %02d %s", BoxPrefix, r.id, cr.n, cr.card.Title)
	b, err := r.o.Provider.Create(ctx, name)
	if err != nil {
		return fail("no sandbox: %v", err)
	}
	r.track(b)
	defer r.destroy(b)
	_ = r.ev.logSync("card.box_created", map[string]any{"card": cr.card.ID, "box": b.ID})

	doing("checking the sandbox for push credentials")
	found, err := r.pushCreds(ctx, b)
	if err != nil {
		return fail("could not check the sandbox for push credentials: %v", err)
	}
	if len(found) > 0 {
		return fail("the base box has %s: make one without (docs/guide.md)", strings.Join(found, ", "))
	}
	doing("copying the repository")
	if err := r.upload(ctx, b, bundlePath, BranchPrefix+cr.card.ID); err != nil {
		return fail("%v", err)
	}
	doing("preparing the repository")
	if err := r.prepareBox(ctx, b); err != nil {
		return fail("%v", err)
	}
	repoDir := strings.Replace(b.RepoDir, "$HOME", "~", 1)
	text := prompt(repoDir)
	endNotes := func() {}
	if nc != nil {
		if err := r.setupNotes(ctx, b, nc); err == nil {
			endNotes = r.carryNotes(ctx, b, nc)
			defer endNotes()
		} else {
			r.noteError(nc, "setup", err)
			text = strings.Replace(text, notesPrompt(nc.peers, repoDir), "", 1)
		}
	}
	if cr.card.Browser {
		doing("starting a browser")
		text += r.setupBrowser(ctx, b, cr, repoDir)
		if !r.o.Provider.Sandboxed() {
			defer r.closeBrowser(b, cr.n)
		}
	}
	if examStarted() {
		return fail("the exam started before this agent did")
	}
	spec := agent.LaunchSpec{
		Agent:   rt.Agent,
		Model:   rt.Model,
		Effort:  rt.Effort,
		Prompt:  text,
		LogPath: filepath.Join(r.dir, "logs", logName+".log"),
	}
	if r.keyProxy != nil {
		spec.Env = r.keyProxy.EnvForCard(cr.card.ID)
	}
	if !r.o.Router.Configured() {
		spec.CustomCmd = r.o.AgentCmd
	}
	ag, err := agent.Start(ctx, r.o.Provider, b, spec)
	if err != nil {
		return fail("the agent did not start: %v", err)
	}
	cr.set(func(c *cardRun) { c.state, c.thought, c.started = stWorking, "reading its piece", time.Now() })

	deadline := time.After(r.o.AgentTimeout)
	cut := "" // why the agent was stopped before it was done; its work so far is kept
	for cut == "" {
		st := ag.Status()
		if !st.Running {
			if st.Failed {
				return fail("the agent failed: %s", truncate(st.Err, 160))
			}
			cr.set(func(c *cardRun) { c.proof = proofLine(st.Final) })
			break
		}
		if st.Thought != "" && !box.IsBannerNoise(st.Thought) {
			// An agent's last words may already be its "PROOF: ..." line; the
			// board shows the proof, not the marker.
			if p := proofLine(st.Thought); p != "" {
				st.Thought = p
			}
			doing(st.Thought)
		}
		select {
		case <-ctx.Done():
			ag.Stop()
			return fail("stopped")
		case <-examNow:
			cut = "stopped early for the exam"
		case <-deadline:
			cut = "ran over " + dur(r.o.AgentTimeout) + " and was stopped"
		case <-time.After(time.Second):
		}
	}
	if cut != "" {
		ag.Stop()
		cr.set(func(c *cardRun) { c.early, c.proof = true, cut })
		r.ev.log("box.state", map[string]any{"card": cr.card.ID, "state": "stopped-early", "why": cut})
	}

	endNotes()

	// Pull the agent's commits back to this machine. Work it left uncommitted is
	// committed for it, past any hook: a linter must not throw the work away.
	doing("sending its commits back")
	collect := fmt.Sprintf(`cd "$TW_REPO" || exit 3
git add -A || exit 4
git diff --cached --quiet || git commit --no-verify -q -m %s </dev/null || exit 4
[ "$(git rev-parse HEAD)" != "$(cat "$TW_REPO.start")" ] || exit 5
git bundle create "$TW_REPO.out" %s..HEAD >/dev/null 2>&1 </dev/null || exit 6
base64 < "$TW_REPO.out"
`, shq(cr.card.Title), r.base)
	var enc bytes.Buffer
	rc, err := r.o.Provider.Exec(ctx, b, collect, nil, &enc)
	switch {
	case err != nil:
		return fail("could not read its commits: %v", err)
	case rc == 5 && cut != "":
		return fail("%s before it changed anything", cut)
	case rc == 5:
		return fail("finished without changing anything")
	case rc != 0:
		return fail("could not bundle its commits (exit %d)", rc)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(enc.String()), ""))
	out := filepath.Join(r.dir, "logs", logName+".bundle")
	if err == nil {
		err = os.WriteFile(out, raw, filePerm)
	}
	if err != nil {
		return fail("could not read its commits: %v", err)
	}
	ref := AgentRefPrefix + r.id + "/" + cr.card.ID
	// Use force-update (+HEAD:ref) so repair rounds cleanly replace the prior ref.
	if _, err := r.gitWrite(ctx, "-c", "fetch.writeCommitGraph=false", "-c", "gc.auto=0", "fetch", "-q", out, "+HEAD:"+ref); err != nil {
		return fail("could not fetch its commits: %v", err)
	}
	_ = r.ev.logSync("card.fetched", map[string]any{"card": cr.card.ID, "ref": ref})
	if err := r.landed(ctx, cr, ref); err != nil {
		return fail("could not list its changes: %v", err)
	}
	cr.set(func(c *cardRun) { c.state, c.ended = stDone, time.Now() })
	r.ev.log("box.state", map[string]any{"card": cr.card.ID, "box": b.ID, "state": stDone, "files": len(cr.files), "outside": cr.outside, "proof": cr.proof})
	return true
}

// landed notes the commits at ref as the card's work, and what they change.
func (r *runner) landed(ctx context.Context, cr *cardRun, ref string) error {
	// --no-renames: a rename would list only the new path and hide that the
	// agent deleted a file another card owns. -z: paths with spaces, quotes
	// or non-ASCII letters come back as they are, not quoted.
	out, err := gitRaw(ctx, r.root, "diff", "--name-only", "--no-renames", "-z", r.base, ref)
	if err != nil {
		return err
	}
	files := splitNUL(out)
	cr.set(func(c *cardRun) { c.ref, c.files, c.outside = ref, files, c.card.Outside(files) })
	return nil
}
