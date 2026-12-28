package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/proc"
)

// bug is one finding from the hunter, with the test that proves it.
type bug struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Where   string   `json:"where"`
	Why     string   `json:"why"`
	Owns    []string `json:"owns"`
	Test    string   `json:"test"`
	Command string   `json:"command"`
	proven  bool
	dropped string
}

type huntOutput struct {
	Bugs       []bug       `json:"bugs"`
	Regression commandList `json:"regression"`
	Dropped    []struct {
		Title string `json:"title"`
		Why   string `json:"why"`
	} `json:"dropped"`
}

func huntPrompt(focus string, max int) string {
	if strings.TrimSpace(focus) == "" {
		focus = "the whole repository"
	}
	return fmt.Sprintf(`You hunt for real bugs in this repository and prove each one with a failing test. Other agents will fix them later without seeing your tests.

Look at: %s

Do this:
1. Read the code and its tests. Look for real defects: wrong results, crashes, races, broken edge cases, code that does not do what its name, docs or callers expect, inconsistencies between parts. Not style, not missing features, not "could be risky".
2. For each bug (at most %d, the most important first), write ONE new test file whose path contains "taskwing_exam" (for example "billing/taskwing_exam_b1_test.go"). Never change an existing file. The test must compile and run on the current code, and FAIL there because of the bug, through an assertion, not a compile error. It must pass once the bug is fixed properly.
3. Run each test yourself and see it fail for the right reason. Delete any test that passes; that is not a bug.
4. For each bug, name the files a fix should touch as path patterns relative to the repository root ("billing/retry.go", "api/**"). Include one NEW test file for the fixer to add its own test, named after the bug, for example "billing/retry_b1_fix_test.go". No pattern may cover any of your taskwing_exam files (so prefer exact files to folders), and none may own the whole repository. Bugs may share files; overlapping bugs will be fixed together by one agent, while each bug still gets its own taskwing_exam test file and test command.
5. List the commands that run the existing test suites, one command per suite (for example ["go test ./...", "cd web && npm test"]), so one failing suite does not hide the next.
6. List every suspect you dropped (its test passed, or it was not a real bug) with one plain reason each.

When the files are written, answer with ONLY this JSON, no other text:
{"bugs": [{"id": "b1", "title": "<3 to 8 plain words>", "where": "<file:line>", "why": "<one plain sentence: what goes wrong and when>", "owns": ["<pattern>"], "test": "<the test file path>", "command": "<shell command from the repository root that runs only this test>"}],
 "regression": ["<command that runs one existing test suite>"],
 "dropped": [{"title": "<suspect>", "why": "<why it was dropped>"}]}
`, focus, max)
}

var huntWordingLenses = []string{
	"",
	"Extra focus (angle 2): boundary values, off-by-one errors, nil/empty/zero inputs, state transitions, and race conditions.",
	"Extra focus (angle 3): mismatches between callers and callees, swallowed or wrong error paths, and cleanup or resource leaks.",
	"Extra focus (angle 4): adversarial inputs, path/escaping bugs, retry/recovery flaws, and silent wrong results under partial failure.",
}

func huntPromptWording(focus string, max, wording int) string {
	base := huntPrompt(focus, max)
	if wording <= 1 {
		return base
	}
	lens := huntWordingLenses[(wording-1)%len(huntWordingLenses)]
	if lens == "" {
		lens = huntWordingLenses[1]
	}
	return base + "\n" + lens + "\n"
}

func fixPrompt(b bug) string {
	return fmt.Sprintf(`Fix this bug: %s

Where: %s
What goes wrong: %s

Find the root cause and fix it properly. Do not special-case one input. Add or update a test in the files you own that shows the fix, and keep all existing tests passing. A hidden test will check the fix later.`, b.Title, b.Where, b.Why)
}

// groupBugs makes one card of the bugs whose files overlap, also through a
// third bug: two agents must never own the same file.
func groupBugs(bugs []bug) []Card {
	var groups [][]bug
	for _, b := range bugs {
		into := -1
		for i := 0; i < len(groups); i++ {
			if !slices.ContainsFunc(groups[i], func(o bug) bool {
				_, _, ok := Card{Owns: b.Owns}.overlaps(Card{Owns: o.Owns})
				return ok
			}) {
				continue
			}
			if into < 0 {
				into = i
				continue
			}
			groups[into] = append(groups[into], groups[i]...)
			groups = slices.Delete(groups, i, i+1)
			i--
		}
		if into < 0 {
			groups = append(groups, []bug{b})
		} else {
			groups[into] = append(groups[into], b)
		}
	}
	var cards []Card
	for _, g := range groups {
		c := Card{ID: g[0].ID, Prompt: fixPrompt(g[0])}
		var titles, wheres, whys, prompts []string
		add := func(to *[]string, v string) {
			if v != "" && !slices.Contains(*to, v) {
				*to = append(*to, v)
			}
		}
		for i, b := range g {
			for _, o := range b.Owns {
				add(&c.Owns, o)
			}
			add(&titles, b.Title)
			add(&wheres, b.Where)
			add(&whys, b.Why)
			prompts = append(prompts, fmt.Sprintf("Bug %d of %d. %s", i+1, len(g), fixPrompt(b)))
		}
		if len(g) > 1 {
			c.Prompt = strings.Join(prompts, "\n\n")
		}
		c.Title, c.Where, c.Why = strings.Join(titles, "; "), strings.Join(wheres, "; "), strings.Join(whys, "; ")
		cards = append(cards, c)
	}
	return cards
}

// commandList is the hunter's "regression": a list, or one command as a string.
type commandList []string

func (l *commandList) UnmarshalJSON(data []byte) error {
	var one string
	if json.Unmarshal(data, &one) == nil {
		*l = commandList{one}
		return nil
	}
	return json.Unmarshal(data, (*[]string)(l))
}

// regressionChecks makes one check per test suite, so that a suite that fails
// does not hide the next one.
func regressionChecks(cmds []string) []Check {
	cmds = slices.DeleteFunc(slices.Clone(cmds), func(c string) bool { return strings.TrimSpace(c) == "" })
	var checks []Check
	for i, c := range cmds {
		text := "All existing tests still pass"
		if len(cmds) > 1 {
			text += fmt.Sprintf(" (%d of %d: %s)", i+1, len(cmds), truncate(c, 60))
		}
		checks = append(checks, Check{Text: text, Command: c, Existing: true})
	}
	return checks
}

// Ensemble hunt types (ported from random_forest merge/count/decide).

type huntTree struct {
	Route     Route  `json:"route"`
	Wording   int    `json:"wording"`
	Execution int    `json:"execution"`
	Name      string `json:"name"`
}

type huntAnswer struct {
	Tree       huntTree
	Bugs       []bug
	Regression []string
	Files      map[string][]byte
	Modes      map[string]os.FileMode
	Failure    string
}

func (a huntAnswer) ok() bool { return a.Failure == "" }

type huntFinding struct {
	ID        string      `json:"id"`
	Tree      huntTree    `json:"tree"`
	Bug       bug         `json:"bug"`
	TestBytes []byte      `json:"-"`
	TestMode  os.FileMode `json:"-"`
}

type huntGroup struct {
	Title   string   `json:"title"`
	Members []string `json:"members"`
}

type huntGrouping struct {
	Groups []huntGroup `json:"groups"`
}

type rareVote struct {
	Item        string `json:"item"`
	Keep        bool   `json:"keep"`
	Why         string `json:"why"` // valuable, wrong, out_of_scope, duplicate, weak
	DuplicateOf string `json:"duplicate_of,omitempty"`
	Reason      string `json:"reason"`
}

type checkerVote struct {
	Model       string `json:"model"`
	Keep        bool   `json:"keep"`
	Why         string `json:"why"`
	DuplicateOf string `json:"duplicate_of,omitempty"`
	Reason      string `json:"reason"`
	Ignored     string `json:"ignored,omitempty"`
}

type mergedBug struct {
	ID         string         `json:"id"`
	Title      string         `json:"title"`
	Where      string         `json:"where,omitempty"`
	Why        string         `json:"why"`
	Members    []string       `json:"members"`
	Trees      int            `json:"trees"`
	Share      float64        `json:"share"`
	ByModel    map[string]int `json:"by_model"`
	ByWording  map[int]int    `json:"by_wording"`
	Rare       bool           `json:"rare"`
	Decision   string         `json:"decision"`
	Votes      []checkerVote  `json:"votes,omitempty"`
	candidates []huntFinding
}

func huntModelLabel(rt Route) string {
	s := strings.TrimSpace(rt.String())
	if s == "" {
		return "default"
	}
	return strings.ReplaceAll(s, "/", "-")
}

// huntTrees builds the matrix of independent hunter runs (routes x wordings).
// When variations <= 1 and at most one route is configured, returns a single tree.
func huntTrees(o Options) []huntTree {
	variations := max(o.HuntVariations, 1)
	routes := o.Router.Slots
	if len(routes) == 0 {
		routes = []Route{{Agent: o.Agent, Model: o.Model, Effort: o.Effort}}
	}
	trees := make([]huntTree, 0, len(routes)*variations)
	for w := 1; w <= variations; w++ {
		execByLabel := map[string]int{}
		for _, rt := range routes {
			label := huntModelLabel(rt)
			execByLabel[label]++
			ex := execByLabel[label]
			trees = append(trees, huntTree{
				Route:     rt,
				Wording:   w,
				Execution: ex,
				Name:      fmt.Sprintf("tree/%s/w%d/e%d", label, w, ex),
			})
		}
	}
	return trees
}

func huntCmdForTree(baseCmd string, tree huntTree) string {
	cmd := strings.TrimSpace(baseCmd)
	if strings.HasPrefix(cmd, "claude ") {
		switch tree.Route.Agent {
		case "", "claude":
			if tree.Route.Model != "" {
				cmd = setFlagValue(cmd, "--model", tree.Route.Model)
			}
			if tree.Route.Effort != "" && !strings.Contains(cmd, "--effort") {
				cmd += " --effort " + shellQuote(tree.Route.Effort)
			}
		case "codex":
			cmd = "codex exec --skip-git-repo-check -"
			if tree.Route.Model != "" {
				cmd = "codex exec --skip-git-repo-check --model " + shellQuote(tree.Route.Model) + " -"
			}
		case "opencode":
			cmd = "opencode run --format default"
			if tree.Route.Model != "" {
				cmd += " --model " + shellQuote(tree.Route.Model)
			}
		case "antigravity":
			cmd = "agy --no-server --dangerously-skip-permissions --disable-slash-commands -p"
			if tree.Route.Model != "" {
				cmd += " --model " + shellQuote(tree.Route.Model)
			}
		case "gemini":
			cmd = "gemini -p"
			if tree.Route.Model != "" {
				cmd += " --model " + shellQuote(tree.Route.Model)
			}
		}
	}
	return fmt.Sprintf("export TW_HUNT_MODEL=%s TW_HUNT_WORDING=%d TW_HUNT_TREE=%s; %s",
		shellQuote(huntModelLabel(tree.Route)), tree.Wording, shellQuote(tree.Name), cmd)
}

func setFlagValue(cmd, flagName, val string) string {
	parts := strings.Fields(cmd)
	for i := 0; i < len(parts); i++ {
		if parts[i] == flagName && i+1 < len(parts) {
			parts[i+1] = shellQuote(val)
			return strings.Join(parts, " ")
		}
		if strings.HasPrefix(parts[i], flagName+"=") {
			parts[i] = flagName + "=" + shellQuote(val)
			return strings.Join(parts, " ")
		}
	}
	return cmd + " " + flagName + " " + shellQuote(val)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// findingsOf names every non-dropped bug from answered trees as f1, f2, ... in order.
func findingsOf(answers []huntAnswer) []huntFinding {
	var findings []huntFinding
	for _, a := range answers {
		if !a.ok() {
			continue
		}
		for _, b := range a.Bugs {
			if b.dropped != "" {
				continue
			}
			b.Test = strings.TrimPrefix(strings.TrimSpace(b.Test), "./")
			findings = append(findings, huntFinding{
				ID:        fmt.Sprintf("f%d", len(findings)+1),
				Tree:      a.Tree,
				Bug:       b,
				TestBytes: a.Files[b.Test],
				TestMode:  a.Modes[b.Test],
			})
		}
	}
	return findings
}

func groupName(g huntGroup, index int) string {
	if g.Title != "" {
		return fmt.Sprintf("%q", g.Title)
	}
	return fmt.Sprintf("%d", index)
}

// groupingProblems reports every reason a grouping cannot be counted:
// missing IDs, invented IDs, repeated IDs, and empty groups.
func groupingProblems(g huntGrouping, findings []huntFinding) []string {
	known := make(map[string]bool, len(findings))
	for _, f := range findings {
		known[f.ID] = true
	}
	counts := map[string]int{}
	for _, grp := range g.Groups {
		for _, m := range grp.Members {
			counts[m]++
		}
	}
	var problems []string
	for _, f := range findings {
		if counts[f.ID] == 0 {
			problems = append(problems, fmt.Sprintf("%s is missing from every group", f.ID))
		}
	}
	seenInvented := map[string]bool{}
	for _, grp := range g.Groups {
		for _, m := range grp.Members {
			if !known[m] && !seenInvented[m] {
				seenInvented[m] = true
				problems = append(problems, fmt.Sprintf("%s is invented: no finding has that id", m))
			}
		}
	}
	for _, f := range findings {
		if counts[f.ID] > 1 {
			problems = append(problems, fmt.Sprintf("%s appears %d times; it must be in exactly one group", f.ID, counts[f.ID]))
		}
	}
	for i, grp := range g.Groups {
		if len(grp.Members) == 0 {
			problems = append(problems, fmt.Sprintf("group %s is empty", groupName(grp, i+1)))
		}
	}
	return problems
}

// repairGrouping deterministically makes a grouping countable: drops invented IDs,
// keeps repeated IDs in their first group, drops empty groups, and gives each
// missing ID its own singleton group titled by its finding.
func repairGrouping(g huntGrouping, findings []huntFinding) (huntGrouping, []string) {
	byID := make(map[string]huntFinding, len(findings))
	for _, f := range findings {
		byID[f.ID] = f
	}
	seen := make(map[string]bool, len(findings))
	var (
		groups  []huntGroup
		repairs []string
	)
	for i, grp := range g.Groups {
		idx := i + 1
		if len(grp.Members) == 0 {
			repairs = append(repairs, fmt.Sprintf("Dropped empty group %s.", groupName(grp, idx)))
			continue
		}
		var kept []string
		for _, m := range grp.Members {
			switch {
			case byID[m].ID == "":
				repairs = append(repairs, fmt.Sprintf("Dropped invented finding %s from group %s.", m, groupName(grp, idx)))
			case seen[m]:
				repairs = append(repairs, fmt.Sprintf("Removed repeated finding %s from group %s; it stays in its first group.", m, groupName(grp, idx)))
			default:
				seen[m] = true
				kept = append(kept, m)
			}
		}
		if len(kept) > 0 {
			groups = append(groups, huntGroup{Title: grp.Title, Members: kept})
		} else {
			repairs = append(repairs, fmt.Sprintf("Dropped group %s, left empty after repairs.", groupName(grp, idx)))
		}
	}
	for _, f := range findings {
		if seen[f.ID] {
			continue
		}
		groups = append(groups, huntGroup{Title: f.Bug.Title, Members: []string{f.ID}})
		repairs = append(repairs, fmt.Sprintf("Gave missing finding %s its own group %q.", f.ID, f.Bug.Title))
	}
	return huntGrouping{Groups: groups}, repairs
}

func onlyOneReturned[K comparable](counts map[K]int) bool {
	returning := 0
	for _, c := range counts {
		if c > 0 {
			returning++
		}
	}
	return returning == 1 && len(counts) > 1
}

// isRare reports whether a merged finding is rare: at most rareShare of answered
// trees returned it, or only one of 2+ models did, or only one of 2+ wordings did.
func isRare(trees, answered int, byModel map[string]int, byWording map[int]int, rareShare float64) bool {
	if answered <= 1 {
		return false
	}
	if float64(trees)/float64(answered) <= rareShare {
		return true
	}
	return onlyOneReturned(byModel) || onlyOneReturned(byWording)
}

// mergeFindings turns a repaired grouping into counted mergedBugs ordered by
// distinct trees descending, ties broken by earliest finding order.
func mergeFindings(g huntGrouping, findings []huntFinding, answers []huntAnswer, rareShare float64) []mergedBug {
	byID := make(map[string]huntFinding, len(findings))
	firstFound := make(map[string]int, len(findings))
	for i, f := range findings {
		if _, exists := byID[f.ID]; !exists {
			byID[f.ID] = f
			firstFound[f.ID] = i
		}
	}
	var (
		okAnswers   []huntAnswer
		modelLabels []string
		wordings    []int
	)
	for _, a := range answers {
		if !a.ok() {
			continue
		}
		okAnswers = append(okAnswers, a)
		lbl := huntModelLabel(a.Tree.Route)
		if !slices.Contains(modelLabels, lbl) {
			modelLabels = append(modelLabels, lbl)
		}
		if !slices.Contains(wordings, a.Tree.Wording) {
			wordings = append(wordings, a.Tree.Wording)
		}
	}

	type row struct {
		first int
		item  mergedBug
	}
	var rows []row
	for _, grp := range g.Groups {
		var members []huntFinding
		seen := map[string]bool{}
		for _, id := range grp.Members {
			if f, ok := byID[id]; ok && !seen[id] {
				seen[id] = true
				members = append(members, f)
			}
		}
		if len(members) == 0 {
			continue
		}
		treeSet := map[string]bool{}
		byModel := make(map[string]int, len(modelLabels))
		for _, lbl := range modelLabels {
			mTrees := map[string]bool{}
			for _, f := range members {
				if huntModelLabel(f.Tree.Route) == lbl {
					mTrees[f.Tree.Name] = true
				}
			}
			byModel[lbl] = len(mTrees)
		}
		byWording := make(map[int]int, len(wordings))
		for _, w := range wordings {
			wTrees := map[string]bool{}
			for _, f := range members {
				if f.Tree.Wording == w {
					wTrees[f.Tree.Name] = true
				}
			}
			byWording[w] = len(wTrees)
		}
		longest := members[0]
		minPos := firstFound[members[0].ID]
		memberIDs := make([]string, 0, len(members))
		for _, f := range members {
			treeSet[f.Tree.Name] = true
			memberIDs = append(memberIDs, f.ID)
			if len(f.Bug.Why) > len(longest.Bug.Why) {
				longest = f
			}
			if p := firstFound[f.ID]; p < minPos {
				minPos = p
			}
		}
		// Order candidates so findings with test files and richer detail are tried first.
		cands := slices.Clone(members)
		slices.SortStableFunc(cands, func(a, b huntFinding) int {
			hasA, hasB := len(a.TestBytes) > 0, len(b.TestBytes) > 0
			if hasA != hasB {
				if hasA {
					return -1
				}
				return 1
			}
			return len(b.Bug.Why) - len(a.Bug.Why)
		})
		trees := len(treeSet)
		share := 0.0
		if len(okAnswers) > 0 {
			share = float64(trees) / float64(len(okAnswers))
		}
		title := strings.TrimSpace(grp.Title)
		if title == "" {
			title = longest.Bug.Title
		}
		rows = append(rows, row{
			first: minPos,
			item: mergedBug{
				Title:      title,
				Where:      longest.Bug.Where,
				Why:        longest.Bug.Why,
				Members:    memberIDs,
				Trees:      trees,
				Share:      share,
				ByModel:    byModel,
				ByWording:  byWording,
				Rare:       isRare(trees, len(okAnswers), byModel, byWording, rareShare),
				Decision:   "common",
				candidates: cands,
			},
		})
	}
	slices.SortStableFunc(rows, func(a, b row) int {
		if a.item.Trees != b.item.Trees {
			return b.item.Trees - a.item.Trees
		}
		return a.first - b.first
	})
	out := make([]mergedBug, len(rows))
	for i, r := range rows {
		r.item.ID = fmt.Sprintf("I%02d", i+1)
		out[i] = r.item
	}
	return out
}

// duplicateIsValid enforces the non-circular duplicate invariant: an item may
// only duplicate a common item or an earlier rare item (position[duplicate_of] < position[item]),
// so two copies can never mutually cancel.
func duplicateIsValid(itemID, duplicateOf string, commonIDs, rareIDs map[string]bool, position map[string]int) bool {
	if commonIDs[duplicateOf] {
		return true
	}
	return rareIDs[duplicateOf] && position[duplicateOf] < position[itemID]
}

func voteIgnoredReason(v rareVote, commonIDs, rareIDs map[string]bool, position map[string]int) string {
	if v.Keep && v.Why != "valuable" {
		return "keep is only with valuable"
	}
	if !v.Keep && v.Why == "valuable" {
		return "drop cannot use valuable"
	}
	if !v.Keep && v.Why == "duplicate" && !duplicateIsValid(v.Item, v.DuplicateOf, commonIDs, rareIDs, position) {
		return "duplicate_of names no common or earlier rare item"
	}
	return ""
}

// decideRare applies checker votes to rare merged items using the non-circular
// duplicate invariant. Common items are unchanged; majority of asked checkers decides.
func decideRare(items []mergedBug, votes map[string][]rareVote, asked int) []mergedBug {
	rareIDs := map[string]bool{}
	commonIDs := map[string]bool{}
	position := make(map[string]int, len(items))
	for i, it := range items {
		position[it.ID] = i
		if it.Rare {
			rareIDs[it.ID] = true
		} else {
			commonIDs[it.ID] = true
		}
	}
	byItem := map[string][]checkerVote{}
	checkers := slices.Sorted(maps.Keys(votes))
	for _, label := range checkers {
		seen := map[string]bool{}
		for _, v := range votes[label] {
			if !rareIDs[v.Item] || seen[v.Item] {
				continue
			}
			seen[v.Item] = true
			byItem[v.Item] = append(byItem[v.Item], checkerVote{
				Model:       label,
				Keep:        v.Keep,
				Why:         v.Why,
				DuplicateOf: v.DuplicateOf,
				Reason:      v.Reason,
				Ignored:     voteIgnoredReason(v, commonIDs, rareIDs, position),
			})
		}
	}
	out := make([]mergedBug, len(items))
	for i, it := range items {
		if !it.Rare {
			out[i] = it
			continue
		}
		iv := byItem[it.ID]
		keeps, drops := 0, 0
		for _, cv := range iv {
			if cv.Ignored != "" {
				continue
			}
			if cv.Keep {
				keeps++
			} else {
				drops++
			}
		}
		dec := "disputed"
		switch {
		case keeps*2 > asked:
			dec = "kept"
		case drops*2 > asked:
			dec = "dropped"
		}
		it.Votes = iv
		it.Decision = dec
		out[i] = it
	}
	return out
}

func mergePrompt(findings []huntFinding, problems []string) string {
	var b strings.Builder
	b.WriteString("Group bug findings that describe the SAME underlying defect by finding ID only.\n")
	b.WriteString("Every finding ID must appear in exactly one group. Do not invent IDs or leave any ID out.\n\n")
	for _, f := range findings {
		fmt.Fprintf(&b, "- %s (%s): %s | %s | %s\n", f.ID, f.Tree.Name, f.Bug.Title, f.Bug.Where, f.Bug.Why)
	}
	if len(problems) > 0 {
		b.WriteString("\nFix these problems from your previous grouping:\n")
		for _, p := range problems {
			fmt.Fprintf(&b, "- %s\n", p)
		}
	}
	b.WriteString("\nAnswer with ONLY this JSON, no other text:\n")
	b.WriteString(`{"groups": [{"title": "<short neutral bug title>", "members": ["f1", "f2"]}]}` + "\n")
	return b.String()
}

// hunt runs the bug hunter in a throwaway worktree, keeps only the bugs whose
// test really fails on today's code, and turns them into cards and an exam.
func (r *runner) hunt(ctx context.Context) (*Plan, []Check, []byte, error) {
	t0 := time.Now()
	view := &cardRun{n: 1, card: Card{Title: "Bug hunter"}, state: stWorking, thought: "reading the code", started: t0}
	var (
		bugs       []bug
		regression []string
		patch      []byte
		herr       error
	)
	r.watch("Hunt", t0, []*cardRun{view}, func() {
		bugs, regression, patch, herr = r.runHunter(ctx, view)
		view.set(func(c *cardRun) {
			c.ended = time.Now()
			if herr != nil {
				c.state, c.err = stStuck, truncate(herr.Error(), 70)
				return
			}
			n := 0
			for _, b := range bugs {
				if b.proven {
					n++
				}
			}
			c.state, c.proof = stDone, fmt.Sprintf("%d %s proven", n, plural(n, "bug", "bugs"))
		})
	})
	if herr != nil {
		return nil, nil, nil, fmt.Errorf("hunt: %w", herr)
	}

	task := "Fix bugs found by a hunt"
	if f := strings.TrimSpace(r.o.Task); f != "" {
		task = "Fix bugs found in " + f
	}
	plan := &Plan{Task: task}
	var (
		proven []bug
		checks []Check
	)
	for _, b := range bugs {
		if !b.proven {
			r.ui.say("  %s dropped: %s (%s)", r.ui.dim("·"), b.Title, b.dropped)
			continue
		}
		proven = append(proven, b)
		checks = append(checks, Check{Text: "Fixed: " + b.Title, Command: b.Command})
	}
	plan.Cards = groupBugs(proven)
	if len(plan.Cards) > 0 {
		checks = append(checks, regressionChecks(regression)...)
	}
	for i := range checks {
		checks[i].ID = fmt.Sprintf("k%d", i+1)
	}
	if len(plan.Cards) > 0 {
		// Each bug passed Validate alone in runHunter; this catches anything the
		// cards break together, with the same rules as a lead's plan.
		if err := plan.Validate(r.o.MaxCards); err != nil {
			return nil, nil, nil, fmt.Errorf("hunt: the fix plan is unsafe: %w", err)
		}
		r.saveJSON(filepath.Join("exam", "checks.json"), checks)
		r.saveJSON("plan.json", plan)
	}
	r.ev.log("hunt.ready", map[string]any{"found": len(bugs), "proven": len(proven), "cards": len(plan.Cards)})
	return plan, checks, patch, nil
}

func (r *runner) runHunter(ctx context.Context, view *cardRun) ([]bug, []string, []byte, error) {
	trees := huntTrees(r.o)
	if len(trees) > 1 {
		return r.runEnsembleHunter(ctx, view, trees)
	}
	return r.runSingleHunter(ctx, view)
}

func parseHuntOutput(out string, maxBugs int) (huntOutput, error) {
	js, err := extractJSON(out, "bugs")
	if err != nil {
		return huntOutput{}, fmt.Errorf("the bug hunter gave no findings: %w", err)
	}
	var h huntOutput
	if err := json.Unmarshal([]byte(js), &h); err != nil {
		return huntOutput{}, fmt.Errorf("the findings are not valid JSON: %w", err)
	}
	if maxBugs > 0 && len(h.Bugs) > maxBugs {
		h.Bugs = h.Bugs[:maxBugs]
	}
	for _, d := range h.Dropped {
		if strings.TrimSpace(d.Title) != "" {
			h.Bugs = append(h.Bugs, bug{Title: d.Title, dropped: "the hunter dropped it: " + d.Why, ID: "-"})
		}
	}
	return h, nil
}

func collectExamFiles(ctx context.Context, wt, base string) (map[string][]byte, map[string]os.FileMode, map[string]bool, error) {
	// Only new files with "taskwing_exam" in the path count.
	_, _ = git(ctx, wt, "add", "-A")
	// -z: without it git quotes non-ASCII paths ("\303\251"), and a quoted
	// name never matches the test path the hunter gave.
	status, err := gitRaw(ctx, wt, "diff", "--cached", "--name-status", "--no-renames", "-z", base)
	if err != nil {
		return nil, nil, nil, err
	}
	added := map[string]bool{}
	fields := splitNUL(status)
	for i := 0; i+1 < len(fields); i += 2 {
		if st, f := fields[i], fields[i+1]; st == "A" && strings.Contains(strings.ToLower(f), examMarker) {
			added[f] = true
		}
	}
	files := map[string][]byte{}
	modes := map[string]os.FileMode{}
	for f := range added {
		p, err := insideTree(wt, f)
		if err != nil {
			continue
		}
		if b, err := os.ReadFile(p); err == nil {
			files[f] = b
			if fi, err := os.Stat(p); err == nil {
				modes[f] = fi.Mode().Perm()
			}
		}
	}
	return files, modes, added, nil
}

// putTests resets wt to base and restores only the named test files, so nothing
// else a hunter or earlier test changed can affect whether a test fails.
func putTests(ctx context.Context, wt, base string, files map[string][]byte, modes map[string]os.FileMode, tests ...string) error {
	if _, err := git(ctx, wt, "reset", "-q", "--hard", base); err != nil {
		return err
	}
	if _, err := git(ctx, wt, "clean", "-fdq"); err != nil {
		return err
	}
	for _, f := range tests {
		p, err := insideTree(wt, f)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(p), dirPerm)
		}
		if err == nil {
			err = writeTestFile(p, files[f], modes[f])
		}
		if err != nil {
			return fmt.Errorf("could not put back the test %s: %w", f, err)
		}
	}
	return nil
}

func (r *runner) proveBug(ctx context.Context, wt string, view *cardRun, b *bug, files map[string][]byte, modes map[string]os.FileMode, added map[string]bool) error {
	b.Test = strings.TrimPrefix(strings.TrimSpace(b.Test), "./")
	view.set(func(c *cardRun) { c.thought = "checking " + b.ID + " fails today: " + b.Title })
	switch {
	case strings.TrimSpace(b.Command) == "" || len(b.Owns) == 0:
		b.dropped = "no test command or no files to fix"
		return nil
	case files[b.Test] == nil:
		b.dropped = "its test file is missing or not a new taskwing_exam file"
		return nil
	}
	// The same rules as a lead's plan, so a fixer cannot own the whole
	// repository, a path outside it, or the exam's own files.
	card := Card{ID: b.ID, Title: b.Title, Owns: b.Owns, Prompt: fixPrompt(*b)}
	one := &Plan{Cards: []Card{card}}
	if err := one.Validate(0); err != nil {
		b.dropped = "its files are unsafe to hand out: " + err.Error()
		return nil
	}
	card = one.Cards[0]
	b.Owns = card.Owns
	if t := ownsAny(card, added); t != "" {
		b.dropped = "its files cover the hidden test " + t
		return nil
	}
	if err := putTests(ctx, wt, r.base, files, modes, b.Test); err != nil {
		b.dropped = err.Error()
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, r.o.CheckTimeout)
	cmd := exec.CommandContext(cctx, "nice", "-n", "10", "bash", "-c", b.Command)
	cmd.Dir = wt
	var cmdOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &cmdOut, &cmdOut
	err := proc.Run(cctx, cmd)
	timedOut := cctx.Err() != nil
	cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if werr := os.WriteFile(filepath.Join(r.dir, "logs", "bug-"+b.ID+".log"), cmdOut.Bytes(), filePerm); werr != nil {
		r.ui.say("  %s could not save the log of %s: %v", r.ui.amber("!"), b.ID, werr)
	}
	// Only a test that ran and failed proves a bug.
	var exit *exec.ExitError
	switch {
	case err == nil:
		b.dropped = "its test passes on today's code"
	case timedOut:
		b.dropped = "its test ran over " + dur(r.o.CheckTimeout) + " and was stopped"
	case !errors.As(err, &exit) || exit.ExitCode() == 126 || exit.ExitCode() == 127:
		b.dropped = "its test command could not be run on this machine"
	case notCompiled(cmdOut.String()):
		b.dropped = "its test does not even build on today's code"
	}
	if b.dropped != "" {
		return nil
	}
	b.proven = true
	r.ev.log("bug.proven", map[string]any{"id": b.ID, "title": b.Title, "where": b.Where})
	return nil
}

func (r *runner) writeExamPatch(ctx context.Context, wt string, files map[string][]byte, modes map[string]os.FileMode, keep []string) ([]byte, error) {
	if len(keep) == 0 {
		return nil, nil
	}
	if err := putTests(ctx, wt, r.base, files, modes, keep...); err != nil {
		return nil, err
	}
	// Whatever the repository's own setting: a test run as ./script needs its
	// execute bit in the exam's sandbox too.
	if _, err := git(ctx, wt, append([]string{"-c", "core.fileMode=true", "add", "--"}, keep...)...); err != nil {
		return nil, err
	}
	patch, err := gitRaw(ctx, wt, "diff", "--cached", "--binary", r.base)
	if err != nil {
		return nil, err
	}
	examDir := filepath.Join(r.dir, "exam")
	if err := os.MkdirAll(examDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(examDir, "exam.patch"), []byte(patch), 0o600); err != nil {
		return nil, fmt.Errorf("could not save the exam patch: %w", err)
	}
	return []byte(patch), nil
}

func assignBugID(b *bug, index int, seen map[string]bool) {
	// The id names a git ref and a log file: it must be safe and unique.
	// Case-folded: "B1" and "b1" are one ref file on macOS.
	if !validCardID(b.ID) || seen[strings.ToLower(b.ID)] {
		b.ID = fmt.Sprintf("b%d", index+1)
		for n := index + 2; seen[b.ID]; n++ {
			b.ID = fmt.Sprintf("b%d", n)
		}
	}
	seen[strings.ToLower(b.ID)] = true
}

func (r *runner) runSingleHunter(ctx context.Context, view *cardRun) ([]bug, []string, []byte, error) {
	wt := filepath.Join(r.dir, "hunt-worktree")
	drop, err := r.checkout(ctx, wt, r.base)
	if err != nil {
		return nil, nil, nil, err
	}
	defer drop()
	out, err := hostAgent(ctx, r.o.HuntCmd, wt, huntPrompt(r.o.Task, r.o.MaxCards)+r.freshCopyNote(), filepath.Join(r.dir, "logs", "hunter.log"))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("the bug hunter failed: %w", err)
	}
	h, err := parseHuntOutput(out, r.o.MaxCards)
	if err != nil {
		return nil, nil, nil, err
	}
	files, modes, added, err := collectExamFiles(ctx, wt, r.base)
	if err != nil {
		return nil, nil, nil, err
	}
	var keep []string
	seen := map[string]bool{}
	for i := range h.Bugs {
		b := &h.Bugs[i]
		if b.dropped != "" {
			continue
		}
		assignBugID(b, i, seen)
		if err := r.proveBug(ctx, wt, view, b, files, modes, added); err != nil {
			return nil, nil, nil, err
		}
		if b.proven {
			keep = append(keep, b.Test)
		}
	}
	patch, err := r.writeExamPatch(ctx, wt, files, modes, keep)
	if err != nil {
		return nil, nil, nil, err
	}
	return h.Bugs, h.Regression, patch, nil
}

func (r *runner) runEnsembleHunter(ctx context.Context, view *cardRun, trees []huntTree) ([]bug, []string, []byte, error) {
	view.set(func(c *cardRun) { c.thought = fmt.Sprintf("running %d hunters in parallel", len(trees)) })
	answers := make([]huntAnswer, len(trees))
	sem := make(chan struct{}, min(len(trees), 4))
	var (
		wg       sync.WaitGroup
		doneMu   sync.Mutex
		finished int
	)
	for i, tree := range trees {
		wg.Add(1)
		go func(idx int, tr huntTree) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			answers[idx] = r.runHuntTree(ctx, idx+1, tr)
			doneMu.Lock()
			finished++
			n := finished
			doneMu.Unlock()
			view.set(func(c *cardRun) { c.thought = fmt.Sprintf("%d of %d hunters finished", n, len(trees)) })
		}(i, tree)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, nil, nil, ctx.Err()
	}

	var (
		answered   int
		regression []string
		dropped    []bug
		lastFail   string
	)
	for _, a := range answers {
		if !a.ok() {
			lastFail = a.Failure
			continue
		}
		answered++
		for _, cmd := range a.Regression {
			if c := strings.TrimSpace(cmd); c != "" && !slices.Contains(regression, c) {
				regression = append(regression, c)
			}
		}
		for _, b := range a.Bugs {
			if b.dropped != "" {
				dropped = append(dropped, b)
			}
		}
	}
	if answered == 0 {
		return nil, nil, nil, fmt.Errorf("all %d hunters failed: %s", len(trees), lastFail)
	}

	findings := findingsOf(answers)
	if len(findings) == 0 {
		return dropped, regression, nil, nil
	}

	wt := filepath.Join(r.dir, "hunt-worktree")
	drop, err := r.checkout(ctx, wt, r.base)
	if err != nil {
		return nil, nil, nil, err
	}
	defer drop()

	view.set(func(c *cardRun) {
		c.thought = fmt.Sprintf("merging %d findings from %d hunters", len(findings), answered)
	})
	grouping, repairs := r.mergeEnsembleFindings(ctx, wt, findings)
	merged := mergeFindings(grouping, findings, answers, 0.3)

	r.saveJSON("hunt-ensemble.json", map[string]any{
		"trees":    len(trees),
		"answered": answered,
		"findings": len(findings),
		"repairs":  repairs,
		"items":    merged,
	})
	r.ev.log("hunt.ensemble", map[string]any{
		"trees":    len(trees),
		"answered": answered,
		"findings": len(findings),
		"merged":   len(merged),
		"repairs":  len(repairs),
	})

	// Feed unique merged bugs (including rare single-model finds) into TaskWing's
	// deterministic failing-test proof.
	keptFiles := map[string][]byte{}
	keptModes := map[string]os.FileMode{}
	var (
		allBugs []bug
		keep    []string
		provenN int
		seenIDs = map[string]bool{}
	)
	for i, item := range merged {
		if provenN >= r.o.MaxCards {
			break
		}
		var (
			best     bug
			bestData []byte
			bestMode os.FileMode
			lastDrop bug
		)
		for _, cand := range item.candidates {
			b := cand.Bug
			b.Title = item.Title
			assignBugID(&b, i, seenIDs)
			testPath := strings.TrimPrefix(strings.TrimSpace(b.Test), "./")
			// Avoid path collisions across independent trees when two distinct bugs
			// wrote different test contents to the same filename.
			if prev, exists := keptFiles[testPath]; exists && !bytes.Equal(prev, cand.TestBytes) && strings.Contains(b.Command, testPath) {
				alt := strings.Replace(testPath, examMarker, examMarker+"_"+b.ID, 1)
				b.Command = strings.ReplaceAll(b.Command, testPath, alt)
				testPath = alt
				b.Test = alt
			}
			fmap := map[string][]byte{}
			mmap := map[string]os.FileMode{}
			amap := map[string]bool{}
			if len(cand.TestBytes) > 0 {
				fmap[testPath] = cand.TestBytes
				mmap[testPath] = cand.TestMode
				amap[testPath] = true
			}
			if err := r.proveBug(ctx, wt, view, &b, fmap, mmap, amap); err != nil {
				return nil, nil, nil, err
			}
			if b.proven {
				best, bestData, bestMode = b, cand.TestBytes, cand.TestMode
				break
			}
			lastDrop = b
		}
		if best.proven {
			provenN++
			keptFiles[best.Test] = bestData
			keptModes[best.Test] = bestMode
			if !slices.Contains(keep, best.Test) {
				keep = append(keep, best.Test)
			}
			allBugs = append(allBugs, best)
		} else {
			allBugs = append(allBugs, lastDrop)
		}
	}
	allBugs = append(allBugs, dropped...)
	patch, err := r.writeExamPatch(ctx, wt, keptFiles, keptModes, keep)
	if err != nil {
		return nil, nil, nil, err
	}
	return allBugs, regression, patch, nil
}

func (r *runner) runHuntTree(ctx context.Context, num int, tree huntTree) huntAnswer {
	ans := huntAnswer{Tree: tree}
	wt := filepath.Join(r.dir, fmt.Sprintf("hunt-tree-%d", num))
	drop, err := r.checkout(ctx, wt, r.base)
	if err != nil {
		ans.Failure = err.Error()
		return ans
	}
	defer drop()
	prompt := huntPromptWording(r.o.Task, r.o.MaxCards, tree.Wording) + r.freshCopyNote()
	logPath := filepath.Join(r.dir, "logs", fmt.Sprintf("hunter-%d.log", num))
	out, err := hostAgent(ctx, huntCmdForTree(r.o.HuntCmd, tree), wt, prompt, logPath)
	if err != nil {
		ans.Failure = err.Error()
		return ans
	}
	h, err := parseHuntOutput(out, r.o.MaxCards)
	if err != nil {
		ans.Failure = err.Error()
		return ans
	}
	files, modes, _, err := collectExamFiles(ctx, wt, r.base)
	if err != nil {
		ans.Failure = err.Error()
		return ans
	}
	ans.Bugs, ans.Regression, ans.Files, ans.Modes = h.Bugs, h.Regression, files, modes
	return ans
}

func (r *runner) mergeEnsembleFindings(ctx context.Context, wt string, findings []huntFinding) (huntGrouping, []string) {
	if len(findings) <= 1 {
		return repairGrouping(huntGrouping{}, findings)
	}
	mergeCmd := r.o.JoinCmd
	if mergeCmd == "" {
		mergeCmd = r.o.HuntCmd
	}
	if strings.TrimSpace(mergeCmd) == "" {
		return repairGrouping(huntGrouping{}, findings)
	}
	var (
		grouping huntGrouping
		problems []string
	)
	for attempt := 1; attempt <= 2; attempt++ {
		logPath := filepath.Join(r.dir, "logs", fmt.Sprintf("hunt-merge-%d.log", attempt))
		out, err := hostAgent(ctx, mergeCmd, wt, mergePrompt(findings, problems), logPath)
		if err != nil {
			break
		}
		js, err := extractJSON(out, "groups")
		if err != nil {
			break
		}
		var g huntGrouping
		if err := json.Unmarshal([]byte(js), &g); err != nil {
			break
		}
		grouping = g
		problems = groupingProblems(g, findings)
		if len(problems) == 0 {
			return grouping, nil
		}
	}
	return repairGrouping(grouping, findings)
}

// ownsAny names a hidden test file that one of c's patterns covers. A fixer
// owning it may write the same path, and the hidden test then fails to apply
// in the exam box.
func ownsAny(c Card, tests map[string]bool) string {
	for t := range tests {
		for _, p := range c.Owns {
			if MatchOwn(strings.ToLower(p), strings.ToLower(t)) {
				return t
			}
		}
	}
	return ""
}

// writeTestFile writes a hunter's test back with the mode it had, so a script
// the hunter made executable (and runs as ./script) still runs. Only the
// execute bits are carried over; the file stays private to the user.
func writeTestFile(p string, b []byte, mode os.FileMode) error {
	perm := os.FileMode(filePerm) | mode.Perm()&0o700
	if mode&0o111 != 0 {
		perm |= 0o100
	}
	if err := os.WriteFile(p, b, perm); err != nil {
		return err
	}
	// WriteFile's mode is cut by the umask and ignored for an existing file.
	return os.Chmod(p, perm)
}

// insideTree joins rel onto root and refuses anything that could land outside
// it: an absolute path, a .. segment, or a symlink on the way (the hunter can
// plant "pkg -> /home/you" and turn our write of "pkg/x_test.go" into a write
// anywhere on this machine).
func insideTree(root, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") {
		return "", fmt.Errorf("%q is not a path inside the repository", rel)
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for _, part := range parts {
		if part == ".." || part == "" || part == "." {
			return "", fmt.Errorf("%q is not a clean path inside the repository", rel)
		}
	}
	p := root
	for _, part := range parts {
		p = filepath.Join(p, part)
		fi, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			break // nothing further down exists yet, so nothing can redirect
		}
		if err != nil {
			return "", err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return "", fmt.Errorf("%q goes through a symlink", rel)
		}
	}
	return filepath.Join(root, filepath.FromSlash(rel)), nil
}

func (r *runner) showBugs(p *Plan) {
	r.ui.say("\n  %s", r.ui.bold("Bugs proven by a failing test")+r.ui.dim("  (the fixers never see the tests)"))
	for i, c := range p.Cards {
		r.ui.say("  %02d %s %s  %s", i+1, r.ui.red("✗"), c.Title, r.ui.dim(c.Where))
		r.ui.say("     %s", c.Why)
	}
}

// notCompiled spots a test that failed because it does not build, not
// because of the bug. It is a rough check across common toolchains.
func notCompiled(out string) bool {
	for _, m := range []string{"[build failed]", "[setup failed]", "build constraints exclude", "error TS", "SyntaxError", "ModuleNotFoundError", "ImportError", "error[E", "Cannot find module", "cannot find package"} {
		if strings.Contains(out, m) {
			return true
		}
	}
	return false
}
