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
	repoBundle := filepath.Join(r.dir, "repo.bundle")
	if _, err := os.Stat(repoBundle); err != nil {
		if err := bundle(ctx, r.root, repoBundle); err != nil {
			return nil, err
		}
	}
	cards := make([]*cardRun, len(plan.Cards))
	var toRun []*cardRun
	for i, c := range plan.Cards {
		if prev, ok := restored[c.ID]; ok && prev != nil {
			prev.n = i + 1
			prev.route = r.routeFor(i, c)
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

	var wg sync.WaitGroup
	for _, cr := range toRun {
		wg.Add(1)
		go func(cr *cardRun) {
			defer wg.Done()
			r.runCard(ctx, plan, cr, repoBundle)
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
	r.watch("Build", time.Now(), cards, &wg)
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

// watch draws the live squares until wg is done.
func (r *runner) watch(stage string, started time.Time, cards []*cardRun, wg *sync.WaitGroup) {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	r.watchUntil(stage, started, cards, done)
}

// watchUntil draws the live squares until done is closed.
func (r *runner) watchUntil(stage string, started time.Time, cards []*cardRun, done chan struct{}) {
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

// runCard creates the card's box, runs its agent, and pulls its commits back.
func (r *runner) runCard(ctx context.Context, plan *Plan, cr *cardRun, repoBundle string) {
	logPath := filepath.Join(r.dir, "logs", fmt.Sprintf("agent-%02d.log", cr.n))
	r.executeCard(ctx, plan, cr, repoBundle, "", logPath, false)
}

// executeCard runs one card (initial build or repair round) in a fresh sandbox
// and pulls its commits back to the host.
func (r *runner) executeCard(ctx context.Context, plan *Plan, cr *cardRun, bundlePath, promptOverride, logPath string, isRepair bool) bool {
	fail := func(msg string) {
		cr.set(func(c *cardRun) { c.state, c.err, c.ended = stStuck, msg, time.Now() })
		r.ev.log("box.state", map[string]any{"card": cr.card.ID, "state": stStuck, "why": msg})
	}
	// Once the user asked for the exam, an agent that has not started never will.
	examStarted := func() bool {
		if isRepair {
			return false
		}
		select {
		case <-r.earlyExam():
			fail("the exam started before this agent did")
			return true
		default:
			return false
		}
	}
	if examStarted() {
		return false
	}

	rt := r.routeFor(cr.n-1, cr.card)
	cr.set(func(c *cardRun) { c.route = rt })

	// Record dispatch durably BEFORE creating the sandbox (PRINCIPLES.md #6, P1).
	r.ev.logSync("card.dispatching", map[string]any{
		"card":   cr.card.ID,
		"agent":  rt.Agent,
		"model":  rt.Model,
		"repair": isRepair,
	})

	name := fmt.Sprintf("%s · %s · %02d %s", BoxPrefix, r.id, cr.n, cr.card.Title)
	if isRepair {
		name += " (repair)"
	}
	b, err := r.o.Provider.Create(ctx, name)
	if err != nil {
		fail("no sandbox: " + err.Error())
		return false
	}
	r.track(b)
	defer r.destroy(b)
	r.ev.logSync("card.box_created", map[string]any{"card": cr.card.ID, "box": b.ID})

	cr.set(func(c *cardRun) { c.thought = "checking the sandbox for push credentials" })
	found, err := r.pushCreds(ctx, b)
	if err != nil {
		fail("could not check the sandbox for push credentials: " + err.Error())
		return false
	}
	if len(found) > 0 {
		fail("the base box has " + strings.Join(found, ", ") + ": make one without (docs/guide.md)")
		return false
	}
	cr.set(func(c *cardRun) { c.thought = "copying the repository" })
	r.ev.log("box.state", map[string]any{"card": cr.card.ID, "box": b.ID, "state": "created"})
	if err := r.upload(ctx, b, bundlePath, BranchPrefix+cr.card.ID); err != nil {
		fail(err.Error())
		return false
	}
	if r.prepareCmd != "" {
		cr.set(func(c *cardRun) { c.thought = "preparing the repository" })
		if err := r.prepareBox(ctx, b); err != nil {
			fail(err.Error())
			return false
		}
	}
	if examStarted() {
		return false
	}
	shown := strings.Replace(b.RepoDir, "$HOME", "~", 1)
	prompt := promptOverride
	if prompt == "" {
		prompt = workerPrompt(plan, cr.card, cr.n, shown)
	} else {
		prompt = strings.ReplaceAll(prompt, "$TW_REPO", shown)
	}

	var proxyEnv map[string]string
	if r.keyProxy != nil && r.keyProxy.HasKeys() && box.CapsOf(r.o.Provider).HostNetwork {
		proxyEnv = r.keyProxy.EnvForCard(cr.card.ID)
	}
	spec := agent.LaunchSpec{
		Agent:   rt.Agent,
		Model:   rt.Model,
		Effort:  rt.Effort,
		Prompt:  prompt,
		LogPath: logPath,
		Env:     proxyEnv,
	}
	if l, ok := r.o.Provider.(*box.Local); ok && l.AgentCmd != "" && !r.o.Router.Configured() {
		// Preserve explicit TASKWING_LOCAL_AGENT / test agent.sh commands.
		spec.CustomCmd = l.AgentCmd
		spec.Env = nil
	}

	ag, err := agent.Start(ctx, r.o.Provider, b, spec)
	if err != nil {
		fail("the agent did not start: " + err.Error())
		return false
	}
	cr.set(func(c *cardRun) {
		c.state, c.thought, c.started = stWorking, "reading its piece", time.Now()
	})
	r.ev.log("box.state", map[string]any{"card": cr.card.ID, "box": b.ID, "state": stWorking, "agent": rt.Agent, "model": rt.Model})

	deadline := time.Now().Add(r.o.AgentTimeout)
	early := false
	for running := true; running; {
		st := ag.Status()
		if !st.Running {
			if st.Failed {
				fail("the agent failed: " + truncate(st.Err, 80))
				return false
			}
			cr.set(func(c *cardRun) { c.proof = proofLine(st.Final) })
			break
		}
		if st.Thought != "" && !box.IsBannerNoise(st.Thought) {
			// An agent's last words may already be its "PROOF: ..." line; the
			// board shows the proof, not the marker.
			thought := st.Thought
			if p := proofLine(thought); p != "" {
				thought = p
			}
			cr.set(func(c *cardRun) { c.thought = thought })
		}
		if time.Now().After(deadline) {
			ag.Stop()
			fail(fmt.Sprintf("ran over %s and was stopped", dur(r.o.AgentTimeout)))
			return false
		}
		select {
		case <-ctx.Done():
			ag.Stop()
			fail("stopped")
			return false
		case <-r.earlyExam():
			if isRepair {
				continue
			}
			// The user wants the exam now: keep what this agent has so far.
			ag.Stop()
			cr.set(func(c *cardRun) { c.early, c.proof = true, "stopped early for the exam" })
			r.ev.log("box.state", map[string]any{"card": cr.card.ID, "state": "stopped-early"})
			running, early = false, true
		case <-time.After(time.Second):
		}
	}

	// Pull the agent's commits back to this machine. Uncommitted work is committed for it.
	cr.set(func(c *cardRun) { c.thought = "sending its commits back" })
	collect := fmt.Sprintf(`cd "$TW_REPO" || exit 3
if [ -n "$(git status --porcelain)" ]; then git add -A && git commit -q -m %s </dev/null || exit 4; fi
[ "$(git rev-list --count %s..HEAD)" -gt 0 ] || exit 5
git bundle create "$TW_REPO.out" %s..HEAD >/dev/null 2>&1 </dev/null || exit 6
base64 < "$TW_REPO.out"
`, shq(cr.card.Title), r.base, r.base)
	outName := fmt.Sprintf("agent-%02d.bundle", cr.n)
	if isRepair {
		outName = fmt.Sprintf("agent-%02d-repair.bundle", cr.n)
	}
	out := filepath.Join(r.dir, "logs", outName)
	var enc bytes.Buffer
	rc, err := r.o.Provider.Exec(ctx, b, collect, nil, &enc)
	if err == nil && rc == 0 {
		raw, derr := base64.StdEncoding.DecodeString(strings.Map(func(c rune) rune {
			if c == '\n' || c == '\r' || c == ' ' {
				return -1
			}
			return c
		}, enc.String()))
		if derr == nil {
			derr = os.WriteFile(out, raw, filePerm)
		}
		if derr != nil {
			fail("could not read its commits: " + derr.Error())
			return false
		}
	}
	switch {
	case err != nil:
		fail("could not read its commits: " + err.Error())
		return false
	case rc == 5 && early:
		fail("stopped for the exam before it changed anything")
		return false
	case rc == 5:
		fail("finished without changing anything")
		return false
	case rc != 0:
		fail(fmt.Sprintf("could not bundle its commits (exit %d)", rc))
		return false
	}
	ref := AgentRefPrefix + r.id + "/" + cr.card.ID
	// Use force-update (+HEAD:ref) so repair rounds cleanly replace the prior ref.
	if _, err := r.gitWrite(ctx, "-c", "fetch.writeCommitGraph=false", "-c", "gc.auto=0", "fetch", "-q", out, "+HEAD:"+ref); err != nil {
		fail("could not fetch its commits: " + err.Error())
		return false
	}
	r.ev.logSync("card.fetched", map[string]any{"card": cr.card.ID, "ref": ref})
	// --no-renames: a rename would list only the new path and hide that the
	// agent deleted a file another card owns. -z: paths with spaces, quotes
	// or non-ASCII letters come back as they are, not quoted.
	files, err := gitRaw(ctx, r.root, "diff", "--name-only", "--no-renames", "-z", r.base, ref)
	if err != nil {
		fail("could not list its changes: " + err.Error())
		return false
	}
	list := splitNUL(files)
	outside := cr.card.Outside(list)
	cr.set(func(c *cardRun) {
		c.ref, c.files, c.outside, c.state, c.ended = ref, list, outside, stDone, time.Now()
	})
	r.ev.log("box.state", map[string]any{"card": cr.card.ID, "box": b.ID, "state": stDone, "files": len(list), "outside": outside, "proof": cr.proof})
	return true
}

// earlyExam is closed when the user asks for the exam before every agent is
// done: exam.now from a client, or "e" in the terminal.
func (r *runner) earlyExam() <-chan struct{} {
	if r.s != nil {
		return r.s.earlyExam()
	}
	return r.examNow
}
