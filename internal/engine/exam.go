package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// joinedBox makes a clean sandbox that holds the joined work and nothing else.
// kind is what it is for: "exam", or "page" for the screenshots. The caller
// destroys it; after an error it is gone already.
func (r *runner) joinedBox(ctx context.Context, kind string) (*box.Box, error) {
	joined := filepath.Join(r.dir, "joined.bundle")
	if err := bundle(ctx, filepath.Join(r.dir, "join"), r.base, joined); err != nil {
		return nil, err
	}
	r.ui.say("  Starting a clean sandbox for the %s...", kind)
	b, err := r.o.Provider.Create(ctx, fmt.Sprintf("%s · %s · %s", BoxPrefix, r.id, kind))
	if err != nil {
		return nil, fmt.Errorf("no %s sandbox: %w", kind, err)
	}
	r.track(b)
	fail := func(err error) (*box.Box, error) {
		r.destroy(b)
		return nil, err
	}
	found, err := r.pushCreds(ctx, b)
	if err != nil {
		return fail(fmt.Errorf("could not check the %s sandbox for push credentials: %w", kind, err))
	}
	if len(found) > 0 {
		return fail(fmt.Errorf("the %s sandbox has %s: make a base without push credentials (docs/guide.md)", kind, strings.Join(found, ", ")))
	}
	if err := r.upload(ctx, b, joined, BranchPrefix+kind); err != nil {
		return fail(err)
	}
	if err := r.prepareBox(ctx, b); err != nil {
		return fail(fmt.Errorf("%s sandbox prepare failed: %w", kind, err))
	}
	return b, nil
}

func (r *runner) exam(ctx context.Context, checks []Check, patch, userPatch []byte) error {
	b, err := r.joinedBox(ctx, "exam")
	if err != nil {
		return err
	}
	defer r.destroy(b)
	if err := r.applyPatch(ctx, b, patch); err != nil {
		return fmt.Errorf("the exam's tests did not apply on the joined work: %w", err)
	}
	// The user's checks have their own tests. If those do not apply, only
	// the user's checks fail.
	userBroken := ""
	if err := r.applyPatch(ctx, b, userPatch); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		userBroken = "the tests for your checks did not apply: " + err.Error()
	}
	show := func(i int) {
		c := &checks[i]
		mark := r.ui.red("✗")
		if c.Passed {
			mark = r.ui.green("✓")
		}
		r.ui.say("  %s %s", mark, c.Text)
		if why := lastLines(c.Output, 1); !c.Passed && why != "" {
			r.ui.say("      %s", r.ui.dim(truncate(why, 110)))
		}
		r.ev.log("exam.check", map[string]any{"n": i + 1, "passed": c.Passed})
	}
	failed := map[int]map[string]int{} // by check: existing tests that may have failed before
	for i := range checks {
		// After Ctrl-C every remaining check would "fail"; stop instead.
		if err := ctx.Err(); err != nil {
			return err
		}
		c := &checks[i]
		c.Ruling, c.Diagnosis = "", "" // of an earlier round
		c.Text = knownNote.ReplaceAllString(c.Text, "")
		broken := c.User && userBroken != ""
		if broken {
			c.Output = userBroken
		}
		if c.Command == "" || broken {
			c.Passed = false
			show(i)
			continue
		}
		out, rc, err := r.runCheck(ctx, b, c)
		if err != nil {
			return err
		}
		c.Output, c.Passed = lastLines(out, 40), rc == 0
		if c.Existing && !c.Passed && r.base != "" {
			if f := failures(out, rc); len(f) > 0 {
				failed[i] = f
				continue
			}
		}
		show(i)
	}
	if len(failed) == 0 {
		return ctx.Err()
	}
	return r.compareWithBase(ctx, b, checks, failed, show)
}

// checkLogMax is how much of an existing suite's output is read for its failed
// tests. More than that is not compared: a new failure could be in the rest.
const checkLogMax = 4 << 20

// runCheck runs a check's command in the box: what it printed (its last lines,
// or everything when it runs existing tests) and its exit code, -1 when it ran
// out of time. An error means that the box is gone or the run was stopped.
func (r *runner) runCheck(ctx context.Context, b *box.Box, c *Check) (string, int, error) {
	keep := "-n 40"
	if c.Existing {
		keep = fmt.Sprintf("-c %d", checkLogMax)
	}
	cctx, cancel := context.WithTimeout(ctx, r.o.CheckTimeout)
	defer cancel()
	out := capped{left: checkLogMax}
	// The command sits on its own lines, so a trailing "# comment" in it
	// cannot swallow the closing parenthesis.
	script := fmt.Sprintf("cd \"$TW_REPO\" || exit 99\n(\n%s\n) > \"$TW_REPO.check.log\" 2>&1 </dev/null\nrc=$?\ntail %s \"$TW_REPO.check.log\"\nexit $rc\n", c.Command, keep)
	rc, err := r.o.Provider.Exec(cctx, b, script, nil, &out)
	switch {
	case ctx.Err() != nil:
		return "", 0, ctx.Err()
	case errors.Is(cctx.Err(), context.DeadlineExceeded):
		// The script died before its tail: read where the check hung.
		tctx, tcancel := context.WithTimeout(ctx, 30*time.Second)
		defer tcancel()
		out = capped{left: checkLogMax}
		_, _ = r.o.Provider.Exec(tctx, b, `tail -n 40 "$TW_REPO.check.log"`, nil, &out)
		return strings.TrimSpace(out.buf.String() + "\n(ran over " + dur(r.o.CheckTimeout) + " and was stopped)"), -1, nil
	case err != nil:
		// The sandbox is gone, which says nothing about the work.
		return "", 0, fmt.Errorf("the exam could not run: %w", err)
	}
	return out.buf.String(), rc, nil
}

// compareWithBase runs suites that failed once more on the base commit, without
// the hidden tests. A check passes when every failure was there before the work.
// It is the last thing that happens in the exam's box, which it takes back to
// the base commit. Ignored files go too: what the work built must not make the
// base commit fail.
func (r *runner) compareWithBase(ctx context.Context, b *box.Box, checks []Check, failed map[int]map[string]int, show func(int)) error {
	r.ui.say("  %s", r.ui.dim("Existing tests failed. Running them on the code from before the work, to compare..."))
	var out strings.Builder
	rc, err := r.o.Provider.Exec(ctx, b, fmt.Sprintf(`cd "$TW_REPO" && git reset -q --hard %s 2>&1 && git clean -ffdqx 2>&1`, shq(r.base)), nil, &out)
	if err == nil && rc != 0 {
		err = withDetail(fmt.Errorf("git reset exited %d", rc), lastLines(out.String(), 3))
	}
	if err == nil {
		err = r.prepareBox(ctx, b)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("the exam could not run on the base commit: %w", err)
	}
	for i := range checks {
		now, ok := failed[i]
		if !ok {
			continue
		}
		c := &checks[i]
		out, rc, err := r.runCheck(ctx, b, c)
		if err != nil {
			return err
		}
		before := failures(out, rc)
		var fresh []string
		known := 0
		for name, n := range now {
			if n > before[name] {
				fresh = append(fresh, name)
			} else if !notATest.MatchString(name) {
				known++
			}
		}
		switch {
		case rc != 0 && len(before) == 0:
			c.Output += "\nCould not compare with the base commit: the same command names no failed test there, or did not finish."
		case len(fresh) == 0:
			known = max(known, 1)
			c.Passed = true
			c.Text += fmt.Sprintf(" (%d %s already failed on base)", known, plural(known, "test", "tests"))
		default:
			slices.Sort(fresh)
			c.Output += "\nNew failures, not on the base commit: " + truncate(strings.Join(fresh, "; "), 2000)
		}
		show(i)
	}
	return ctx.Err()
}

var (
	knownNote = regexp.MustCompile(` \(\d+ tests? already failed on base\)$`)
	// A line that names a failed test, or says that something crashed or did
	// not load: go test, bun, vitest, jest, pytest.
	failLine = regexp.MustCompile(`^(--- FAIL: |FAIL\s+\S|\(fail\) |[×✕✗] |● .+ › |● Test suite failed|(FAILED|ERROR) \S+::|ERROR collecting |panic: |.*Unhandled [Ee]rror)`)
	// The file that the next lines are about, in bun, vitest and jest.
	fileLine = regexp.MustCompile(`^(?:(?:FAIL|PASS|[❯✓×✗]) +)?(\S+\.[cm]?[jt]sx?)(?::$| |$)`)
	// go test names the package after its tests.
	goPackage = regexp.MustCompile(`^(?:FAIL|ok) *\t(\S+)`)
	// bun repeats every failure at the end, without its file.
	bunRepeat = regexp.MustCompile(`^\d+ tests? failed:$`)
	// What differs from run to run: the time at the end, and pytest's reason.
	runNoise  = regexp.MustCompile(`(\s+[\[(]?\d+(\.\d+)?\s?(ns|[uµμ]s|ms|s|m)[\])]?)+$`)
	pytestWhy = regexp.MustCompile(`^((?:FAILED|ERROR) \S+?::(?:\[[^\]]*\]|[^\[])*?) - .*`)
	// Lines that count, but are not one more test for the user.
	notATest = regexp.MustCompile(`: (FAIL\s|● |panic: |.*Unhandled )`)
)

// failures counts the lines that name a failed test, each with its file or
// package: another test may have the same name. Empty when they cannot be
// trusted: the suite ran out of time or was killed, or printed more than was read.
func failures(out string, rc int) map[string]int {
	n := map[string]int{}
	if rc <= 0 || rc > 125 || len(out) >= checkLogMax {
		return n
	}
	file := ""
	var waiting []string // go tests whose package is not named yet
	for _, l := range strings.Split(ansiRe.ReplaceAllString(out, ""), "\n") {
		l = strings.TrimSpace(l)
		if bunRepeat.MatchString(l) {
			file = "repeated"
		} else if m := fileLine.FindStringSubmatch(l); m != nil {
			file = m[1]
		}
		name := runNoise.ReplaceAllString(pytestWhy.ReplaceAllString(l, "$1"), "")
		if m := goPackage.FindStringSubmatch(l); m != nil {
			if l[0] == 'F' && len(waiting) == 0 {
				waiting = []string{"FAIL without a failed test"} // it crashed or did not build
			}
			for _, w := range waiting {
				n[m[1]+": "+w]++
			}
			waiting = nil
		} else if strings.HasPrefix(l, "--- FAIL: ") || strings.HasPrefix(l, "panic: ") {
			waiting = append(waiting, name)
		} else if failLine.MatchString(l) && file != "repeated" {
			n[file+": "+name]++
		}
	}
	for _, w := range waiting {
		n[": "+w]++
	}
	return n
}

// applyPatch applies a patch of exam tests in the box. An empty patch is a no-op.
func (r *runner) applyPatch(ctx context.Context, b *box.Box, patch []byte) error {
	if len(patch) == 0 {
		return nil
	}
	var out strings.Builder
	rc, err := r.o.Provider.Exec(ctx, b, `cd "$TW_REPO" && git apply --index --whitespace=nowarn`, bytes.NewReader(patch), &out)
	if err != nil {
		return err
	}
	if rc != 0 {
		return withDetail(fmt.Errorf("git apply exited %d", rc), lastLines(out.String(), 3))
	}
	return nil
}
