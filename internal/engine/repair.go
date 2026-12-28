package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/agent"
)

// Diagnosis is the exam writer's plain-words explanation of one failed check
// plus a ruling on whether the work or the check was wrong (FEATURES E6, E7).
type Diagnosis struct {
	CheckID     string `json:"check_id,omitempty"` // preferred: exact check id (k1, k2, u1...)
	Check       int    `json:"check,omitempty"`    // fallback: 1-based global check number
	Card        string `json:"card"`
	Ruling      string `json:"ruling"` // "work" or "check"
	Explanation string `json:"explanation"`
}

var examPathScrubRe = regexp.MustCompile(`(?i)\S*taskwing_exam\S*`)

// scrubExamLeak ensures no hidden exam file path or test marker ever reaches
// a worker during a repair round (PRINCIPLES.md #12).
func scrubExamLeak(s string) string {
	s = examPathScrubRe.ReplaceAllString(s, "[hidden-exam]")
	return strings.TrimSpace(s)
}

func diagnosePrompt(plan *Plan, checks []Check) string {
	var b strings.Builder
	b.WriteString("Some hidden exam checks failed after joining the workers' pieces.\n")
	b.WriteString("For each failed check below, explain in plain words WHAT behavior failed and WHICH card owns the broken code, and rule whether the \"work\" or the \"check\" is wrong.\n\n")
	b.WriteString("STRICT RULE: Never quote hidden test code, test function names, or any file path containing \"taskwing_exam\". Workers will read your explanation; they must never see the hidden tests.\n\n")
	b.WriteString("Cards:\n")
	for _, c := range plan.Cards {
		fmt.Fprintf(&b, "- %s (%s): owns %s\n", c.ID, c.Title, strings.Join(c.Owns, ", "))
	}
	b.WriteString("\nFailed checks:\n")
	for i, c := range checks {
		if c.Passed || c.Command == "" { // without a test there is nothing to explain
			continue
		}
		fmt.Fprintf(&b, "- [%s] (check #%d) %s\nOutput:\n%s\n\n", c.ID, i+1, c.Text, truncate(c.Output, 600))
	}
	b.WriteString(`Answer with ONLY this JSON, no other text:
{"diagnoses": [{"check_id": "<exact check id from brackets above, e.g. k2>", "card": "<card id>", "ruling": "work|check", "explanation": "<1 to 3 plain sentences describing the missing or wrong behavior, with zero test code or hidden filenames>"}]}
`)
	return b.String()
}

func repairWorkerPrompt(p *Plan, c Card, n int, repoDir string, explanations []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are agent %02d in a TaskWing repair round. The repository is checked out at %s, with the commits made for this piece so far (none if the first try failed).\n\n", n, repoDir)
	fmt.Fprintf(&b, "Your piece: %s\n\n%s\n\n", c.Title, strings.TrimSpace(c.Prompt))
	if strings.TrimSpace(p.Interface) != "" {
		b.WriteString("Pinned public interface (must match exactly):\n" + strings.TrimSpace(p.Interface) + "\n\n")
	}
	b.WriteString("These problems were found in the joined work, by failed acceptance checks or by a review, in plain words (fix the root cause in your owned files):\n")
	for i, e := range explanations {
		fmt.Fprintf(&b, "%d. %s\n", i+1, e)
	}
	fmt.Fprintf(&b, `
Rules:
- Change only files matching: %s.
- Never create or edit any file containing %q.
- Add or update unit tests in your owned files covering each finding, run tests until they pass.
- Commit your fix on the current branch with a short plain message. Do not push.
- End your answer with one line starting with "PROOF:" describing what you fixed and verified.
`, strings.Join(c.Owns, ", "), examMarker)
	return b.String()
}

func conflictResolvePrompt(plan *Plan, cr *cardRun, unmerged string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are resolving a git merge conflict in a TaskWing join worktree while merging piece %02d (%s, owns: %s).\n\n", cr.n, cr.card.Title, strings.Join(cr.card.Owns, ", "))
	if strings.TrimSpace(plan.Interface) != "" {
		b.WriteString("Pinned public interface:\n" + strings.TrimSpace(plan.Interface) + "\n\n")
	}
	if len(plan.Seams) > 0 {
		b.WriteString("Seams:\n")
		for _, s := range plan.Seams {
			fmt.Fprintf(&b, "- %s (owner: %s): %s\n", strings.Join(s.Between, " <-> "), s.Owner, s.Contract)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "Conflicting files:\n%s\n\n", unmerged)
	b.WriteString(`Instructions:
1. Open each conflicting file above, resolve every <<<<<<< / ======= / >>>>>>> conflict marker cleanly preserving both pieces' functionality and the pinned interface.
2. Do not edit any other file. Never touch any file containing "taskwing_exam".
3. Do not run git: TaskWing adds the files and commits the merge.
4. Reply with one short line confirming the conflict is resolved.
`)
	return b.String()
}

const diagnoseJSONSchema = `{"type":"object","required":["diagnoses"],"properties":{"diagnoses":{"type":"array","items":{"type":"object","required":["check_id","card","ruling","explanation"],"properties":{"check_id":{"type":"string"},"card":{"type":"string"},"ruling":{"type":"string","enum":["work","check"]},"explanation":{"type":"string"}}}}}}`

// singleShotHost runs a pure-JSON judgment call using agent.SingleShotCommand
// (--tools "" --strict-mcp-config --json-schema) when JoinCmd is a standard
// agent CLI, falling back to hostAgent(r.o.JoinCmd) for custom/test scripts.
func (r *runner) singleShotHost(ctx context.Context, dir, prompt, jsonSchema, logPath string) (string, error) {
	trimmed := strings.TrimSpace(r.o.JoinCmd)
	isStd := os.Getenv("TASKWING_JOIN_CMD") == "" && (strings.HasPrefix(trimmed, "claude ") ||
		strings.HasPrefix(trimmed, "codex ") ||
		strings.HasPrefix(trimmed, "agy ") ||
		strings.HasPrefix(trimmed, "opencode "))
	if !isStd {
		return hostAgent(ctx, r.o.JoinCmd, dir, prompt, logPath)
	}
	ag := cmp.Or(r.o.LeadAgent, "claude")
	model := ""
	if _, after, ok := strings.Cut(trimmed, "--model "); ok {
		model = strings.Trim(strings.Fields(after)[0], "'\"")
	}
	cmd := agent.SingleShotCommand(agent.SingleShotSpec{
		Agent:      ag,
		Model:      model,
		Prompt:     prompt,
		JSONSchema: jsonSchema,
	})
	if cmd == "" {
		return hostAgent(ctx, r.o.JoinCmd, dir, prompt, logPath)
	}
	out, err := hostAgent(ctx, cmd, dir, "", logPath)
	if err != nil {
		return out, err
	}
	res, perr := agent.ParseSingleShot(ag, out)
	if perr != nil {
		return out, perr
	}
	if len(res.StructuredOutput) > 0 {
		return string(res.StructuredOutput), nil
	}
	return res.Text, nil
}

// diagnoseFailures asks the exam session for plain-words failure explanations
// and a work-vs-check ruling without leaking hidden tests to workers.
func (r *runner) diagnoseFailures(ctx context.Context, plan *Plan, checks []Check, round int) ([]Diagnosis, error) {
	// In the join worktree: the code that failed is there, not in the user's
	// checkout, and whatever the session changes in it is thrown away.
	wt := filepath.Join(r.dir, "join")
	out, err := r.singleShotHost(ctx, wt, diagnosePrompt(plan, checks), diagnoseJSONSchema, filepath.Join(r.dir, "logs", fmt.Sprintf("diagnose-%d.log", round)))
	r.throwAway(wt)
	if err != nil {
		return nil, err
	}
	js, err := extractJSON(out, "diagnoses")
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Diagnoses []Diagnosis `json:"diagnoses"`
	}
	if err := json.Unmarshal([]byte(js), &parsed); err != nil {
		return nil, err
	}
	for i := range parsed.Diagnoses {
		parsed.Diagnoses[i].Explanation = scrubExamLeak(parsed.Diagnoses[i].Explanation)
		ruling := strings.ToLower(strings.TrimSpace(parsed.Diagnoses[i].Ruling))
		if ruling != "check" {
			ruling = "work"
		}
		parsed.Diagnoses[i].Ruling = ruling
	}
	return parsed.Diagnoses, nil
}

// repairFailedCards runs one bounded repair round for cards blamed by the exam
// diagnosis (ruling == "work"), starting each card from its existing commits.
func (r *runner) repairFailedCards(ctx context.Context, plan *Plan, cards []*cardRun, checks []Check, round int) (repaired int, err error) {
	diags, derr := r.diagnoseFailures(ctx, plan, checks, round)
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if derr != nil {
		r.ui.say("  %s Could not diagnose failures for repair: %v", r.ui.amber("!"), truncate(derr.Error(), 100))
		return 0, nil
	}
	byCard := map[string][]string{}
	cardByID := map[string]*cardRun{}
	for _, cr := range cards {
		cardByID[cr.card.ID] = cr
	}
	for _, d := range diags {
		idx := matchFailedCheck(checks, d)
		if idx >= 0 {
			checks[idx].Ruling = d.Ruling
			checks[idx].Diagnosis = d.Explanation
		}
		if d.Ruling == "check" {
			label := d.CheckID
			if label == "" && idx >= 0 {
				label = fmt.Sprintf("#%d", idx+1)
			}
			r.ui.say("  %s Check %s ruled as check issue (user decides; not auto-changed): %s", r.ui.amber("!"), label, truncate(d.Explanation, 100))
			continue
		}
		if d.Explanation == "" {
			continue
		}
		cid := d.Card
		if cardByID[cid] == nil && len(cards) == 1 {
			cid = cards[0].card.ID
		}
		if cardByID[cid] != nil {
			byCard[cid] = append(byCard[cid], d.Explanation)
		}
	}
	if len(byCard) == 0 {
		return 0, nil
	}

	r.ui.say("\n  %s round %d: retrying %d %s from plain-words exam findings", r.ui.bold("Repair"), round, len(byCard), plural(len(byCard), "piece", "pieces"))
	r.ev.log("repair.started", map[string]any{"round": round, "cards": len(byCard)})

	repaired = len(r.runRepairs(ctx, plan, cards, byCard, round, fmt.Sprintf("Repair %d", round)))
	r.ev.log("repair.done", map[string]any{"round": round, "repaired": repaired})
	return repaired, ctx.Err()
}

func (r *runner) runCardRepair(ctx context.Context, plan *Plan, cr *cardRun, findings []string, round int) bool {
	// Bundle the card's existing commits (or base if the card was stuck) so the
	// worker builds directly on top of what it already wrote.
	startRef, firstProof, firstRoute, firstBrowser := r.base, cr.proof, cr.route, cr.browser
	if cr.ref != "" {
		startRef = cr.ref
	}
	cardBundle := filepath.Join(r.dir, fmt.Sprintf("repair-%d-%s.bundle", round, cr.card.ID))
	if err := r.bundleRef(ctx, startRef, cardBundle); err != nil {
		r.ui.say("  %s Repair of piece %02d failed: %v", r.ui.amber("!"), cr.n, err)
		return false
	}
	cr.set(func(c *cardRun) {
		c.state = stWorking
		c.thought = "repairing from findings"
		c.started = time.Now()
	})
	notes := r.repairNotes(plan, cr.card.ID)
	prompt := func(repo string) string { return repairWorkerPrompt(plan, cr.card, cr.n, repo, findings) + notes }
	ok := r.executeCard(ctx, cr, cardBundle, prompt, fmt.Sprintf("agent-%02d-repair-%d", cr.n, round), true)
	cr.set(func(c *cardRun) {
		c.repaired = c.repaired || ok
		if !ok && c.ref != "" {
			// The first version is still there; without this the next join
			// would leave the piece out.
			c.state, c.proof, c.route, c.browser = stDone, firstProof, firstRoute, firstBrowser
		}
	})
	if !ok {
		r.ui.say("  %s Repair of piece %02d failed: %s", r.ui.amber("!"), cr.n, cr.err)
	}
	return ok
}

// bundleBase writes the run's base commit (r.base) into a bundle for the
// agents. It never reads the live HEAD of r.root, which can move during a run.
func (r *runner) bundleBase(ctx context.Context, outPath string) error {
	if r.base == "" {
		return fmt.Errorf("no base commit recorded for this run")
	}
	return r.bundleRef(ctx, r.base, outPath)
}

// bundleRef creates a shallow pack archive from r.base to ref so upload() can
// unpack it in a box with r.base as the shallow boundary and ref checked out.
func (r *runner) bundleRef(ctx context.Context, ref, outPath string) error {
	wt := filepath.Join(r.dir, "bundle-wt-"+filepath.Base(outPath))
	drop, err := r.checkout(ctx, wt, ref, "--no-checkout") // only its HEAD is needed
	if err != nil {
		return err
	}
	defer drop()
	return bundle(ctx, wt, r.base, outPath)
}

// matchFailedCheck finds the index of the failed check named by d, matching
// CheckID first and falling back to 1-based global Check index only when that
// check actually failed. Passing checks are never stamped with failure rulings.
func matchFailedCheck(checks []Check, d Diagnosis) int {
	wantID := strings.ToLower(strings.TrimSpace(d.CheckID))
	if wantID != "" {
		for i, c := range checks {
			if c.Passed {
				continue
			}
			id := strings.ToLower(strings.TrimSpace(c.ID))
			if id == "" {
				id = fmt.Sprintf("k%d", i+1)
			}
			if id == wantID {
				return i
			}
		}
	}
	if d.Check >= 1 && d.Check <= len(checks) && !checks[d.Check-1].Passed {
		return d.Check - 1
	}
	return -1
}

// resolveConflict asks a session on this machine to resolve the merge conflict
// in the join worktree wt, then commits the merge (FEATURES R9).
func (r *runner) resolveConflict(ctx context.Context, wt string, cr *cardRun, files []string, plan *Plan) bool {
	if !r.o.ResolveConflicts {
		return false
	}
	for _, f := range files {
		if strings.Contains(strings.ToLower(f), examMarker) {
			return false
		}
	}
	list := strings.Join(files, "\n")
	r.ui.say("  %s Piece %02d conflicted (%s); a separate session resolves it...", r.ui.amber("!"), cr.n, truncate(strings.Join(files, ", "), 60))
	logPath := filepath.Join(r.dir, "logs", fmt.Sprintf("conflict-%02d.log", cr.n))
	if _, err := hostAgent(ctx, r.o.JoinCmd, wt, conflictResolvePrompt(plan, cr, list), logPath); err != nil {
		r.ui.say("  %s It could not: %s", r.ui.amber("!"), truncate(err.Error(), 160))
		return false
	}
	if _, err := git(ctx, wt, append([]string{"add", "-A", "--"}, files...)...); err != nil {
		return false
	}
	// git add takes a file with its <<<<<<< markers; the joined code would not build.
	if out, _ := git(ctx, wt, "diff", "--cached", "--check"); strings.Contains(out, "leftover conflict marker") {
		return false
	}
	if _, err := git(ctx, wt, "commit", "-m", fmt.Sprintf("Join %02d: %s (conflict resolved)", cr.n, cr.card.Title)); err != nil {
		return false
	}
	// Anything else the session touched must not leak into the next merge.
	_, _ = git(ctx, wt, "reset", "-q", "--hard", "HEAD")
	_, _ = git(ctx, wt, "clean", "-fdq")
	r.resolvedConflicts++
	r.ev.log("join.conflict_resolved", map[string]any{"card": cr.card.ID, "files": files})
	r.ui.say("  %s Piece %02d conflict resolved", r.ui.green("✓"), cr.n)
	return true
}
