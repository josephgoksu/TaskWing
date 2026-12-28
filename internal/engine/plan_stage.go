package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/agent"
)

func (r *runner) planAndExam(ctx context.Context) (*Plan, []Check, []byte, error) {
	var (
		plan    *Plan
		planErr error
		checks  []Check
		patch   []byte
		examErr error
	)
	t0 := time.Now()
	views := []*cardRun{
		{n: 1, card: Card{Title: "Lead: split the task"}, state: stWorking, thought: "reading the repository", started: t0},
		{n: 2, card: Card{Title: "Exam writer"}, state: stWaiting, thought: "waiting for the lead's public names", started: t0},
	}
	finish := func(cr *cardRun, err error, proof string) {
		cr.set(func(c *cardRun) {
			c.ended = time.Now()
			if err != nil {
				c.state, c.err = stStuck, truncate(err.Error(), 70)
			} else {
				c.state, c.proof = stDone, proof
			}
		})
	}
	// The lead goes first and pins the public names (routes, fields, env vars).
	// The exam is written from the task and those names only, never the pieces,
	// so it tests behaviour instead of guessing names the builders chose.
	r.watch("Plan", t0, views, func() {
		plan, planErr = r.lead(ctx)
		if planErr == nil {
			finish(views[0], nil, fmt.Sprintf("%d %s", len(plan.Cards), plural(len(plan.Cards), "piece", "pieces")))
		} else {
			finish(views[0], planErr, "")
			examErr = errors.New("no plan, so no exam")
			finish(views[1], examErr, "")
			return
		}
		views[1].set(func(c *cardRun) { c.state, c.thought, c.started = stWorking, "writing the hidden tests", time.Now() })
		// Pre-build repo.pack in parallel while the exam writer runs so build
		// starts immediately after approval with zero extra bundle wait. The
		// bundle is cut from the run's base commit, never the live HEAD: the
		// user may commit or switch branches while the lead plans.
		bundleDone := make(chan struct{})
		go func() {
			defer close(bundleDone)
			_ = r.bundleBase(ctx, filepath.Join(r.dir, "repo.pack"))
		}()
		checks, patch, examErr = r.examSession(ctx, examPrompt(r.o.Task, plan.Interface), "exam", examMarker)
		<-bundleDone
		if examErr == nil {
			finish(views[1], nil, fmt.Sprintf("%d %s", len(checks), plural(len(checks), "check", "checks")))
		} else {
			finish(views[1], examErr, "")
		}
	})
	if planErr != nil {
		return nil, nil, nil, fmt.Errorf("plan: %w", planErr)
	}
	if examErr != nil {
		return nil, nil, nil, fmt.Errorf("exam: %w", examErr)
	}
	// Saved only now: the exam session must not find the pieces' prompts.
	r.saveJSON("plan.json", plan)
	return plan, checks, patch, nil
}

func (r *runner) lead(ctx context.Context) (*Plan, error) {
	// The commit the agents get, not the live checkout: the user may commit or
	// switch branches before asking for a new plan.
	wt := filepath.Join(r.dir, "lead-worktree")
	drop, err := r.checkout(ctx, wt, r.base)
	if err != nil {
		return nil, err
	}
	defer drop()
	feedback := ""
	useClaudeSession := strings.HasPrefix(strings.TrimSpace(r.o.LeadCmd), "claude ") &&
		!strings.Contains(r.o.LeadCmd, "--session-id") &&
		!strings.Contains(r.o.LeadCmd, "--resume")
	sid := ""
	if useClaudeSession {
		sid = agent.NewSessionID()
	}
	for attempt := 1; attempt <= 2; attempt++ {
		cmd := r.o.LeadCmd
		prompt := leadPrompt(r.o.Task, r.o.MaxCards, feedback)
		if useClaudeSession {
			if attempt == 1 {
				cmd += " --session-id " + shq(sid)
			} else if agent.ClaudeSessionExists(sid) {
				cmd += " --resume " + shq(sid)
				prompt = fmt.Sprintf("Your previous plan was refused: %s\nFix the plan and answer with ONLY the corrected JSON object, no other text.", feedback)
			}
		}
		out, err := hostAgent(ctx, cmd, wt, prompt, filepath.Join(r.dir, "logs", fmt.Sprintf("lead-%d.log", attempt)))
		if err != nil {
			return nil, fmt.Errorf("the lead agent failed: %w", err)
		}
		plan, err := parsePlan(out)
		if err == nil {
			err = plan.Validate(r.o.MaxCards)
		}
		if err == nil {
			if plan.Task == "" {
				plan.Task = r.o.Task
			}
			r.ev.log("plan.ready", map[string]any{"cards": len(plan.Cards)})
			return plan, nil
		}
		r.ev.log("plan.refused", map[string]any{"reason": err.Error()})
		r.ui.say("  %s Plan refused, sent back to the lead: %s", r.ui.amber("!"), truncate(err.Error(), 120))
		feedback = err.Error()
	}
	return nil, fmt.Errorf("the lead's plan was refused twice: %s", feedback)
}

func (r *runner) showPlan(p *Plan, checks []Check, mine []WireCheck) {
	defer func() {
		for _, c := range mine {
			r.ui.say("  %s %s", r.ui.green("+"), c.Text)
		}
	}()
	if r.o.Hunt {
		r.showBugs(p)
		return
	}
	r.ui.say("\n  %s", r.ui.bold("The plan"))
	for i, c := range p.Cards {
		tier := ""
		if c.Complexity != "" {
			tier = " [" + c.Complexity + "]"
		}
		if c.Browser {
			tier += " [browser]"
		}
		routeTag := ""
		if r.o.Router.Configured() {
			routeTag = " → " + r.routeFor(i, c).String()
		}
		r.ui.say("  %02d %s%s%s  %s", i+1, c.Title, r.ui.dim(tier), r.ui.dim(routeTag), r.ui.dim(strings.Join(c.Owns, ", ")))
	}
	num := map[string]int{}
	for i, c := range p.Cards {
		num[c.ID] = i + 1
	}
	for _, s := range p.Seams {
		r.ui.say("     %s %s (owner %02d)", r.ui.dim("seam:"), s.Contract, num[s.Owner])
	}
	if pg := p.page(); pg != nil {
		r.ui.say("     %s %s · %s", r.ui.dim("page:"), truncate(pg.Start, 200), truncate(strings.Join(pg.URLs, " "), 400))
		if !r.o.NoPR {
			r.ui.say("     %s", r.ui.dim("      TaskWing starts it after the exam and puts screenshots of it into the pull request"))
		}
	}
	r.ui.say("\n  %s", r.ui.bold("The exam")+r.ui.dim("  (written by a separate session; the agents never see it)"))
	for i, c := range checks {
		r.ui.say("  %d. %s", i+1, c.Text)
	}
	est := EstimatePlanCost(p, r.o.Router, r.defaultRoute())
	r.ui.say("\n  %s  %s", r.ui.bold("Estimate"), r.ui.dim(est.Format(len(p.Cards))))
}
