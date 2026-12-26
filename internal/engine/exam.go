package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// joinedBox makes a clean sandbox that holds the joined work and nothing else.
// kind is what it is for: "exam", or "page" for the screenshots. The caller
// destroys it; after an error it is gone already.
func (r *runner) joinedBox(ctx context.Context, kind string) (*box.Box, error) {
	joined := filepath.Join(r.dir, "joined.bundle")
	if err := bundle(ctx, filepath.Join(r.dir, "join"), joined); err != nil {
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
	for i := range checks {
		// After Ctrl-C every remaining check would "fail"; stop instead.
		if err := ctx.Err(); err != nil {
			return err
		}
		c := &checks[i]
		c.Ruling, c.Diagnosis = "", "" // of an earlier round
		show := func() {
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
		broken := c.User && userBroken != ""
		if broken {
			c.Output = userBroken
		}
		if c.Command == "" || broken {
			c.Passed = false
			show()
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, r.o.CheckTimeout)
		var out strings.Builder
		// The command sits on its own lines, so a trailing "# comment" in it
		// cannot swallow the closing parenthesis.
		script := fmt.Sprintf("cd \"$TW_REPO\" || exit 99\n(\n%s\n) > \"$TW_REPO.check.log\" 2>&1 </dev/null\nrc=$?\ntail -n 40 \"$TW_REPO.check.log\"\nexit $rc\n", c.Command)
		rc, err := r.o.Provider.Exec(cctx, b, script, nil, &out)
		timedOut := errors.Is(cctx.Err(), context.DeadlineExceeded)
		cancel()
		c.Output = lastLines(out.String(), 40)
		c.Passed = err == nil && rc == 0
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case timedOut:
			// The script died before its tail: read where the check hung.
			tctx, tcancel := context.WithTimeout(ctx, 30*time.Second)
			out.Reset()
			_, _ = r.o.Provider.Exec(tctx, b, `tail -n 40 "$TW_REPO.check.log"`, nil, &out)
			tcancel()
			c.Output = lastLines(out.String(), 40)
			c.Output = strings.TrimSpace(c.Output + "\n(ran over " + dur(r.o.CheckTimeout) + " and was stopped)")
		case err != nil:
			// The sandbox is gone, which says nothing about the work.
			return fmt.Errorf("the exam could not run: %w", err)
		}
		show()
	}
	return ctx.Err()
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
