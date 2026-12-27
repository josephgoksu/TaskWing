package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

	ws := waves(cards)
	runWave := func(waveCards []*cardRun, baseRef, bundlePath string) {
		var wg sync.WaitGroup
		for _, cr := range waveCards {
			if _, ok := restored[cr.card.ID]; ok {
				continue
			}
			wg.Add(1)
			go func(cr *cardRun) {
				defer wg.Done()
				prompt := func(repo string) string { return workerPrompt(plan, cr.card, cr.n, repo) }
				r.executeCardFrom(ctx, cr, baseRef, bundlePath, prompt, fmt.Sprintf("agent-%02d", cr.n), false)
			}(cr)
		}
		wg.Wait()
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

	var waveErr error
	// The live board, until every agent has finished. On Ctrl-C each card
	// stops its own agent and the boxes are cleaned up after.
	r.watch("Build", time.Now(), cards, func() {
		if len(ws) <= 1 {
			runWave(cards, r.base, repoBundle)
			return
		}
		baseRef, bundlePath := r.base, repoBundle
		doneByID := map[string]*cardRun{}
		var completed []*cardRun
		for wi, wave := range ws {
			if ctx.Err() != nil {
				return
			}
			var runnable []*cardRun
			for _, cr := range wave {
				if _, ok := restored[cr.card.ID]; ok {
					if cr.state == stDone {
						doneByID[cr.card.ID] = cr
						completed = append(completed, cr)
					}
					continue
				}
				missingDep := ""
				for _, dep := range cr.card.After {
					if doneByID[dep] == nil {
						missingDep = dep
						break
					}
				}
				if missingDep != "" {
					msg := fmt.Sprintf("dependency %s did not finish", missingDep)
					cr.set(func(c *cardRun) { c.state, c.err, c.ended = stStuck, msg, time.Now() })
					r.ev.log("box.state", map[string]any{"card": cr.card.ID, "state": stStuck, "why": msg})
					continue
				}
				runnable = append(runnable, cr)
			}
			if len(runnable) > 0 {
				runWave(runnable, baseRef, bundlePath)
				for _, cr := range runnable {
					if cr.state == stDone {
						doneByID[cr.card.ID] = cr
						completed = append(completed, cr)
					}
				}
			}
			if wi+1 < len(ws) && len(completed) > 0 && ctx.Err() == nil {
				nextRef, nextBundle, err := r.joinWave(ctx, plan, completed, wi)
				if err != nil {
					waveErr = err
					return
				}
				baseRef, bundlePath = nextRef, nextBundle
			}
		}
	})
	close(building)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if waveErr != nil {
		return cards, waveErr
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

// waves splits cards into topological dependency waves: each wave holds every
// card whose After dependencies are all in earlier waves. Cards without After
// all land in Wave 0.
func waves(cards []*cardRun) [][]*cardRun {
	hasDeps := slices.ContainsFunc(cards, func(cr *cardRun) bool { return len(cr.card.After) > 0 })
	if !hasDeps {
		return [][]*cardRun{cards}
	}
	built := make(map[string]bool, len(cards))
	waiting := append([]*cardRun(nil), cards...)
	var out [][]*cardRun
	for len(waiting) > 0 {
		var wave, rest []*cardRun
		for _, cr := range waiting {
			ready := true
			for _, dep := range cr.card.After {
				if !built[dep] {
					ready = false
					break
				}
			}
			if ready {
				wave = append(wave, cr)
			} else {
				rest = append(rest, cr)
			}
		}
		if len(wave) == 0 {
			wave, rest = waiting[:1], waiting[1:]
		}
		out = append(out, wave)
		for _, cr := range wave {
			built[cr.card.ID] = true
		}
		waiting = rest
	}
	return out
}

// joinWave merges completed cards from waves 0..waveIdx onto an intermediate
// ref and bundles it so the next wave builds on top of their commits.
func (r *runner) joinWave(ctx context.Context, plan *Plan, completed []*cardRun, waveIdx int) (ref, bundlePath string, err error) {
	wt := filepath.Join(r.dir, fmt.Sprintf("wave-%d-wt", waveIdx))
	drop, err := r.checkout(ctx, wt, r.base)
	if err != nil {
		return "", "", fmt.Errorf("wave %d checkout: %w", waveIdx, err)
	}
	defer drop()
	for _, cr := range completed {
		if cr.state != stDone || cr.ref == "" {
			continue
		}
		why, err := r.mergeCard(ctx, wt, cr, plan)
		if err != nil {
			return "", "", fmt.Errorf("wave %d merge %s: %w", waveIdx, cr.card.ID, err)
		}
		if why != "" {
			r.ev.log("wave.conflict", map[string]any{"wave": waveIdx, "card": cr.card.ID, "why": why})
		}
	}
	head, err := git(ctx, wt, "rev-parse", "HEAD")
	if err != nil {
		return "", "", fmt.Errorf("wave %d rev-parse: %w", waveIdx, err)
	}
	ref = fmt.Sprintf("%s%s/wave-%d", AgentRefPrefix, r.id, waveIdx)
	if _, err := r.gitWrite(ctx, "update-ref", ref, head); err != nil {
		return "", "", fmt.Errorf("wave %d update-ref: %w", waveIdx, err)
	}
	bundlePath = filepath.Join(r.dir, fmt.Sprintf("wave-%d.pack", waveIdx))
	if err := r.bundleRef(ctx, ref, bundlePath); err != nil {
		return "", "", fmt.Errorf("wave %d bundle: %w", waveIdx, err)
	}
	r.ev.log("wave.joined", map[string]any{"wave": waveIdx, "ref": ref, "head": head, "cards": len(completed)})
	return head, bundlePath, nil
}

// acquireSlot waits for a per-provider concurrency slot if configured.
func (r *runner) acquireSlot(ctx context.Context, examNow <-chan struct{}, agentName string) (func(), bool) {
	sem := r.sems[canonicalAgent(agentName)]
	if sem == nil {
		return func() {}, true
	}
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, true
	case <-ctx.Done():
		return nil, false
	case <-examNow:
		return nil, false
	}
}

// executeCard runs one card (initial build or repair round) in a fresh sandbox
// and pulls its commits back to the host. logName names its files in logs/.
func (r *runner) executeCard(ctx context.Context, cr *cardRun, bundlePath string, prompt func(repoDir string) string, logName string, isRepair bool) bool {
	return r.executeCardFrom(ctx, cr, r.base, bundlePath, prompt, logName, isRepair)
}

func (r *runner) executeCardFrom(ctx context.Context, cr *cardRun, baseRef, bundlePath string, prompt func(repoDir string) string, logName string, isRepair bool) bool {
	baseRef = cmp.Or(baseRef, r.base)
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

	if r.sems[canonicalAgent(rt.Agent)] != nil {
		doing("waiting for a " + rt.Agent + " slot")
	}
	releaseSlot, ok := r.acquireSlot(ctx, examNow, rt.Agent)
	if !ok {
		if ctx.Err() != nil {
			return fail("stopped")
		}
		return fail("the exam started before this agent did")
	}
	defer releaseSlot()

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

	sessionID := ""
	if spec.CustomCmd == "" {
		if sid, serr := agent.EnsureSession(ctx, r.o.Provider, b, rt.Agent); serr == nil {
			sessionID = sid
		} else if !agent.IsRetryable(serr) {
			return fail("the agent failed: %s", truncate(serr.Error(), 160))
		}
	}

	const maxAgentRetries = 3
	deadline := time.After(r.o.AgentTimeout)
	cut := "" // why the agent was stopped before it was done; its work so far is kept
	var totalUsage box.Usage
	addUsage := func(u box.Usage) {
		if !u.UsageKnown {
			return
		}
		totalUsage.UsageKnown = true
		totalUsage.Input += u.Input
		totalUsage.Output += u.Output
		totalUsage.CacheRead += u.CacheRead
		totalUsage.CacheWrite += u.CacheWrite
		totalUsage.CostUSD += u.CostUSD
		totalUsage.Turns += u.Turns
		totalUsage.ToolCalls += u.ToolCalls
		totalUsage.ToolFailures += u.ToolFailures
	}

	for attempt := 1; attempt <= maxAgentRetries; attempt++ {
		if attempt > 1 {
			spec.LogPath = filepath.Join(r.dir, "logs", fmt.Sprintf("%s-try%d.log", logName, attempt))
		}
		spec.Prompt = agent.ContinuePrompt(text, attempt)
		spec.SessionID = sessionID
		spec.Resume = attempt > 1 && sessionID != ""

		ag, err := agent.Start(ctx, r.o.Provider, b, spec)
		if err != nil {
			return fail("the agent did not start: %v", err)
		}
		if attempt == 1 {
			cr.set(func(c *cardRun) { c.state, c.thought, c.started = stWorking, "reading its piece", time.Now() })
		}

		attemptStarted := time.Now()
		poll := time.Second
		if r.o.StallTimeout > 0 && r.o.StallTimeout/2 < poll {
			poll = max(r.o.StallTimeout/2, 20*time.Millisecond)
		}
		var (
			finished bool
			lastSt   box.AgentStatus
			typedErr error
		)
		for cut == "" {
			st := ag.Status()
			lastSt = st
			if !st.Running {
				addUsage(st.Usage)
				if !st.Failed {
					cr.set(func(c *cardRun) { c.proof, c.usage = proofLine(st.Final), totalUsage })
					finished = true
				} else {
					typedErr = st.TypedErr
				}
				break
			}
			if r.o.StallTimeout > 0 {
				lastAct := st.LastLineAt
				if lastAct.IsZero() {
					lastAct = attemptStarted
				}
				if time.Since(lastAct) >= r.o.StallTimeout {
					ag.Stop()
					addUsage(ag.Status().Usage)
					typedErr = &agent.Stalled{After: r.o.StallTimeout, Msg: "no output for " + dur(r.o.StallTimeout)}
					break
				}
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
			case <-time.After(poll):
			}
		}
		if cut != "" {
			ag.Stop()
			addUsage(ag.Status().Usage)
			cr.set(func(c *cardRun) { c.early, c.proof, c.usage = true, cut, totalUsage })
			r.ev.log("box.state", map[string]any{"card": cr.card.ID, "state": "stopped-early", "why": cut})
			break
		}
		if finished {
			break
		}
		// Non-retryable typed errors (AuthExpired, CoderNotFound, UnsupportedTools) fail fast.
		if typedErr != nil && !agent.IsRetryable(typedErr) {
			return fail("the agent failed: %s", truncate(typedErr.Error(), 160))
		}
		// Retryable typed errors with budget remaining: RateLimited, Stalled, or ContextPressure.
		var rl *agent.RateLimited
		isRateLimited := errors.As(typedErr, &rl)
		isStalledOrPressure := errors.As(typedErr, new(*agent.Stalled)) || errors.As(typedErr, new(*agent.ContextPressure))
		if (isRateLimited || isStalledOrPressure) && attempt < maxAgentRetries {
			if isRateLimited {
				wait := time.Until(rl.ResetsAt)
				if rl.ResetsAt.IsZero() || wait <= 0 {
					wait = 30 * time.Second
				}
				doing(fmt.Sprintf("rate limited, waiting %s", dur(wait)))
				r.ev.log("agent.rate_limited", map[string]any{"card": cr.card.ID, "wait_sec": wait.Seconds(), "attempt": attempt})
				select {
				case <-ctx.Done():
					return fail("stopped")
				case <-examNow:
					cut = "stopped early for the exam"
				case <-deadline:
					cut = "ran over " + dur(r.o.AgentTimeout) + " and was stopped"
				case <-time.After(wait):
				}
				if cut != "" {
					cr.set(func(c *cardRun) { c.early, c.proof, c.usage = true, cut, totalUsage })
					r.ev.log("box.state", map[string]any{"card": cr.card.ID, "state": "stopped-early", "why": cut})
					break
				}
				continue
			}
			// Stalled or ContextPressure: compact if >= 150k tokens or ContextPressure, then resume same session.
			if lastSt.ContextTokens >= agent.DefaultAutoCompact || errors.As(typedErr, new(*agent.ContextPressure)) {
				if compact := agent.CompactCommand(rt.Agent, sessionID, rt.Model); compact != "" {
					doing("compacting session before retry")
					_, _ = r.o.Provider.Exec(ctx, b, `cd "$TW_REPO" && `+compact, nil, nil)
				}
			}
			doing(fmt.Sprintf("retrying in same session (try %d)", attempt+1))
			r.ev.log("agent.retry", map[string]any{"card": cr.card.ID, "attempt": attempt + 1, "reason": typedErr.Error()})
			continue
		}
		errText := lastSt.Err
		if errText == "" && typedErr != nil {
			errText = typedErr.Error()
		}
		return fail("the agent failed: %s", truncate(errText, 160))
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
`, shq(cr.card.Title), baseRef)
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
	if err := r.landedFrom(ctx, cr, baseRef, ref); err != nil {
		return fail("could not list its changes: %v", err)
	}
	cr.set(func(c *cardRun) { c.state, c.ended = stDone, time.Now() })
	r.ev.log("box.state", map[string]any{"card": cr.card.ID, "box": b.ID, "state": stDone, "files": len(cr.files), "outside": cr.outside, "proof": cr.proof})
	return true
}

// landed notes the commits at ref as the card's work, and what they change.
func (r *runner) landed(ctx context.Context, cr *cardRun, ref string) error {
	return r.landedFrom(ctx, cr, r.base, ref)
}

func (r *runner) landedFrom(ctx context.Context, cr *cardRun, baseRef, ref string) error {
	// --no-renames: a rename would list only the new path and hide that the
	// agent deleted a file another card owns. -z: paths with spaces, quotes
	// or non-ASCII letters come back as they are, not quoted.
	out, err := gitRaw(ctx, r.root, "diff", "--name-only", "--no-renames", "-z", cmp.Or(baseRef, r.base), ref)
	if err != nil {
		return err
	}
	files := splitNUL(out)
	cr.set(func(c *cardRun) { c.ref, c.files, c.outside = ref, files, c.card.Outside(files) })
	return nil
}
