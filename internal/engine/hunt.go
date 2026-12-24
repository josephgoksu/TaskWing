package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
4. For each bug, name the files a fix should touch as path patterns relative to the repository root ("billing/retry.go", "api/**"). Include one NEW test file for the fixer to add its own test, named after the bug, for example "billing/retry_b1_fix_test.go". No pattern may cover any of your taskwing_exam files (so prefer exact files to folders), and none may own the whole repository. Two bugs must not share files; if they do, keep the more important one.
5. Give one command that runs all the existing tests.
6. List every suspect you dropped (its test passed, or it was not a real bug) with one plain reason each.

When the files are written, answer with ONLY this JSON, no other text:
{"bugs": [{"id": "b1", "title": "<3 to 8 plain words>", "where": "<file:line>", "why": "<one plain sentence: what goes wrong and when>", "owns": ["<pattern>"], "test": "<the test file path>", "command": "<shell command from the repository root that runs only this test>"}],
 "regression": "<command that runs all existing tests>",
 "dropped": [{"title": "<suspect>", "why": "<why it was dropped>"}]}
`, focus, max)
}

func fixPrompt(b bug) string {
	return fmt.Sprintf(`Fix this bug: %s

Where: %s
What goes wrong: %s

Find the root cause and fix it properly. Do not special-case one input. Add or update a test in the files you own that shows the fix, and keep all existing tests passing. A hidden test will check the fix later.`, b.Title, b.Where, b.Why)
}

// hunt runs the bug hunter in a throwaway worktree, keeps only the bugs whose
// test really fails on today's code, and turns them into cards and an exam.
func (r *runner) hunt(ctx context.Context) (*Plan, []Check, []byte, error) {
	t0 := time.Now()
	view := &cardRun{n: 1, card: Card{Title: "Bug hunter"}, state: stWorking, thought: "reading the code", started: t0}
	var (
		bugs       []bug
		regression string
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
	var checks []Check
	for _, b := range bugs {
		if !b.proven {
			r.ui.say("  %s dropped: %s (%s)", r.ui.dim("·"), b.Title, b.dropped)
			continue
		}
		plan.Cards = append(plan.Cards, Card{ID: b.ID, Title: b.Title, Owns: b.Owns, Prompt: fixPrompt(b), Where: b.Where, Why: b.Why})
		checks = append(checks, Check{Text: "Fixed: " + b.Title, Command: b.Command})
	}
	if len(plan.Cards) > 0 && strings.TrimSpace(regression) != "" {
		checks = append(checks, Check{Text: "All existing tests still pass", Command: regression})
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
	r.ev.log("hunt.ready", map[string]any{"found": len(bugs), "proven": len(plan.Cards)})
	return plan, checks, patch, nil
}

func (r *runner) runHunter(ctx context.Context, view *cardRun) ([]bug, string, []byte, error) {
	wt := filepath.Join(r.dir, "hunt-worktree")
	drop, err := r.checkout(ctx, wt, r.base)
	if err != nil {
		return nil, "", nil, err
	}
	defer drop()
	max := r.o.MaxCards
	out, err := hostAgent(ctx, r.o.HuntCmd, wt, huntPrompt(r.o.Task, max)+r.freshCopyNote(), filepath.Join(r.dir, "logs", "hunter.log"))
	if err != nil {
		return nil, "", nil, fmt.Errorf("the bug hunter failed: %w", err)
	}
	js, err := extractJSON(out, "bugs")
	if err != nil {
		return nil, "", nil, fmt.Errorf("the bug hunter gave no findings: %w", err)
	}
	var h struct {
		Bugs       []bug  `json:"bugs"`
		Regression string `json:"regression"`
		Dropped    []struct {
			Title string `json:"title"`
			Why   string `json:"why"`
		} `json:"dropped"`
	}
	if err := json.Unmarshal([]byte(js), &h); err != nil {
		return nil, "", nil, fmt.Errorf("the findings are not valid JSON: %w", err)
	}
	if len(h.Bugs) > max {
		h.Bugs = h.Bugs[:max]
	}
	for _, d := range h.Dropped {
		if strings.TrimSpace(d.Title) != "" {
			h.Bugs = append(h.Bugs, bug{Title: d.Title, dropped: "the hunter dropped it: " + d.Why, ID: "-"})
		}
	}

	// Only new files with "taskwing_exam" in the path count.
	_, _ = git(ctx, wt, "add", "-A")
	// -z: without it git quotes non-ASCII paths ("\303\251"), and a quoted
	// name never matches the test path the hunter gave.
	status, err := gitRaw(ctx, wt, "diff", "--cached", "--name-status", "--no-renames", "-z", r.base)
	if err != nil {
		return nil, "", nil, err
	}
	added := map[string]bool{}
	fields := splitNUL(status)
	for i := 0; i+1 < len(fields); i += 2 {
		if st, f := fields[i], fields[i+1]; st == "A" && strings.Contains(strings.ToLower(f), examMarker) {
			added[f] = true
		}
	}
	// Take every test file out, then check each bug with only its own test in
	// place, so one broken test cannot make another bug look proven.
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
	// put sets the worktree back to today's code plus these tests. Anything else
	// the hunter or an earlier test changed is not in the exam box either, so it
	// must not decide whether a test fails. The hunter may also have committed.
	put := func(tests ...string) error {
		if _, err := git(ctx, wt, "reset", "-q", "--hard", r.base); err != nil {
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

	// Prove each bug: its test must fail on today's code. Owned files must not overlap.
	var keep []string
	seen := map[string]bool{}
	for i := range h.Bugs {
		b := &h.Bugs[i]
		if b.dropped != "" {
			continue
		}
		b.Test = strings.TrimPrefix(strings.TrimSpace(b.Test), "./")
		// The id names a git ref and a log file: it must be safe and unique.
		// Case-folded: "B1" and "b1" are one ref file on macOS.
		if !validCardID(b.ID) || seen[strings.ToLower(b.ID)] {
			b.ID = fmt.Sprintf("b%d", i+1)
			for n := i + 2; seen[b.ID]; n++ {
				b.ID = fmt.Sprintf("b%d", n)
			}
		}
		seen[strings.ToLower(b.ID)] = true
		view.set(func(c *cardRun) { c.thought = "checking " + b.ID + " fails today: " + b.Title })
		switch {
		case strings.TrimSpace(b.Command) == "" || len(b.Owns) == 0:
			b.dropped = "no test command or no files to fix"
			continue
		case files[b.Test] == nil:
			b.dropped = "its test file is missing or not a new taskwing_exam file"
			continue
		}
		// The same rules as a lead's plan, so a fixer cannot own the whole
		// repository, a path outside it, or the exam's own files.
		card := Card{ID: b.ID, Title: b.Title, Owns: b.Owns, Prompt: fixPrompt(*b)}
		one := &Plan{Cards: []Card{card}}
		if err := one.Validate(0); err != nil {
			b.dropped = "its files are unsafe to hand out: " + err.Error()
			continue
		}
		card = one.Cards[0]
		b.Owns = card.Owns
		if t := ownsAny(card, added); t != "" {
			b.dropped = "its files cover the hidden test " + t
			continue
		}
		if o := overlapsEarlier(card, h.Bugs[:i]); o != "" {
			b.dropped = "touches the same files as " + o
			continue
		}
		if err := put(b.Test); err != nil {
			b.dropped = err.Error()
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, r.o.CheckTimeout)
		cmd := exec.CommandContext(cctx, "nice", "-n", "10", "bash", "-c", b.Command)
		cmd.Dir = wt
		var cmdOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &cmdOut, &cmdOut
		err = proc.Run(cctx, cmd)
		timedOut := cctx.Err() != nil
		cancel()
		if ctx.Err() != nil {
			return nil, "", nil, ctx.Err()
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
			continue
		}
		b.proven = true
		keep = append(keep, b.Test)
		r.ev.log("bug.proven", map[string]any{"id": b.ID, "title": b.Title, "where": b.Where})
	}
	if len(keep) == 0 {
		return h.Bugs, h.Regression, nil, nil
	}
	if err := put(keep...); err != nil {
		return nil, "", nil, err
	}
	// Whatever the repository's own setting: a test run as ./script needs its
	// execute bit in the exam's sandbox too.
	if _, err := git(ctx, wt, append([]string{"-c", "core.fileMode=true", "add", "--"}, keep...)...); err != nil {
		return nil, "", nil, err
	}
	patch, err := gitRaw(ctx, wt, "diff", "--cached", "--binary", r.base)
	if err != nil {
		return nil, "", nil, err
	}
	examDir := filepath.Join(r.dir, "exam")
	if err := os.MkdirAll(examDir, 0o700); err != nil {
		return nil, "", nil, err
	}
	if err := os.WriteFile(filepath.Join(examDir, "exam.patch"), []byte(patch), 0o600); err != nil {
		return nil, "", nil, fmt.Errorf("could not save the exam patch: %w", err)
	}
	return h.Bugs, h.Regression, []byte(patch), nil
}

// overlapsEarlier names an earlier proven bug whose files c would also touch.
func overlapsEarlier(c Card, earlier []bug) string {
	for _, e := range earlier {
		if !e.proven {
			continue
		}
		if _, _, ok := c.overlaps(Card{Owns: e.Owns}); ok {
			return e.ID
		}
	}
	return ""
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
