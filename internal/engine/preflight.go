package engine

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
	"github.com/josephgoksu/TaskWing/v2/internal/proxy"
)

// Need is one thing a run needs, and what is wrong with it (nil: ready).
type Need struct {
	What string
	Err  error
}

// Preflight checks everything a run with these options needs, without
// starting it (taskwing doctor).
func Preflight(ctx context.Context, o Options) []Need { return newRunner(o).preflight(ctx) }

// Problems turns the failed needs into one error that lists them all, so the
// user fixes them in one go and not one per attempt.
func Problems(ctx context.Context, needs []Need) error {
	var bad []string
	for _, n := range needs {
		if n.Err != nil {
			bad = append(bad, strings.ReplaceAll(n.Err.Error(), "\n", "\n  "))
		}
	}
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case len(bad) == 0:
		return nil
	case len(bad) == 1:
		return errors.New(strings.ReplaceAll(bad[0], "\n  ", "\n"))
	}
	return fmt.Errorf("%d things to fix first:\n  - %s", len(bad), strings.Join(bad, "\n  - "))
}

var identRe = regexp.MustCompile(`^(.*) <(.*)> \d+ [+-]\d+$`)

// preflight checks what a run needs before it starts the lead, so a missing
// login or setup shows in a second and not after minutes of planning.
func (r *runner) preflight(ctx context.Context) (needs []Need) {
	o := r.o
	need := func(what string, err error) { needs = append(needs, Need{what, err}) }

	var err error
	if r.root, err = git(ctx, o.Dir, "rev-parse", "--show-toplevel"); err != nil {
		where := "this is not a git repository; run taskwing inside one"
		if r.s != nil {
			where = o.Dir + " is not a git repository"
		}
		need("git repository", errors.New(where))
		return needs // everything below needs one
	}
	if r.base, err = git(ctx, r.root, "rev-parse", "HEAD"); err != nil {
		need("git repository", errors.New("the repository has no commits yet"))
		return needs
	}
	need("git repository", nil)
	// The exam's tests were written against the plan's commit, and the agents
	// start from it.
	if m := r.meta; m.Repo != "" && !samePath(m.Repo, r.root) {
		need("saved plan", fmt.Errorf("run %s belongs to %s; go there first", o.RunID, m.Repo))
		return needs
	} else if m.Repo != "" && m.Base != r.base {
		need("saved plan", fmt.Errorf("the repository moved since the plan: git checkout %.8s to build it from there, or plan again", m.Base))
		return needs
	}
	if r.prepareCmd = strings.TrimSpace(o.PrepareCmd); r.prepareCmd == "" {
		r.prepareCmd = repoPrepare(r.root)
	}
	st, err := git(ctx, r.root, "status", "--porcelain")
	if st != "" {
		n := len(strings.Split(st, "\n"))
		err = fmt.Errorf("you have %d uncommitted %s; commit or run \"git stash\" first, because agents start from your last commit", n, plural(n, "change", "changes"))
	}
	need("clean working tree", err)

	// Agents commit in their boxes and the engine merges here, both as the user.
	ident, _ := git(ctx, r.root, "var", "GIT_COMMITTER_IDENT")
	if m := identRe.FindStringSubmatch(ident); m != nil {
		r.author, err = [2]string{m[1], m[2]}, nil
	} else {
		err = errors.New(`git has no name and email for commits: git config --global user.name "Your Name"; git config --global user.email you@example.com`)
	}
	need("git name and email", err)
	need("claude login", claudeReady(ctx, o))
	if o.Provider != nil {
		r.preflightSandbox(ctx, need)
	}
	if !o.NoPR {
		skip := ", or pass --no-pr"
		if r.s != nil {
			skip = `, or start the run with "no_pr": true`
		}
		if err := r.pullRequestReady(ctx); err != nil {
			need("pull requests", errors.New(err.Error()+skip))
		} else {
			need("pull requests", nil)
		}
	}
	return needs
}

func (r *runner) preflightSandbox(ctx context.Context, need func(string, error)) {
	p := r.o.Provider
	what := p.Name() + " sandboxes"
	if err := p.Check(ctx); err != nil {
		need(what, err)
		return
	}
	if r.o.AgentCmd != "" && !r.o.Router.Configured() {
		need(what, nil)
		return
	}
	// In a container the user's own login does not exist: an agent without an
	// API key fails there, after the plan and the exam were paid for.
	_, reaches := p.(box.HostReacher)
	keys, _ := proxy.KeysFromEnv()
	for _, a := range r.o.Router.Agents(r.o.Agent) {
		if !slices.Contains(p.Agents(), a) {
			need(what, fmt.Errorf("%s does not run in %s (use one of: %s)", a, p.Name(), strings.Join(p.Agents(), ", ")))
			return
		}
		if err := proxy.NeedKey(a, keys); reaches && p.Sandboxed() && err != nil {
			need(what, err)
			return
		}
	}
	need(what, nil)
}

// pullRequestReady finds the branch the pull request will target.
func (r *runner) pullRequestReady(ctx context.Context) error {
	if _, err := git(ctx, r.root, "remote", "get-url", "origin"); err != nil {
		return errors.New("no origin remote to push to; add one")
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return errors.New("the GitHub CLI is not installed (https://cli.github.com)")
	}
	if out, err := exec.CommandContext(ctx, "gh", "auth", "status").CombinedOutput(); err != nil {
		return fmt.Errorf("the GitHub CLI is not logged in: gh auth login (%s)", truncate(lastLines(string(out), 1), 120))
	}
	if r.meta.Branch != "" {
		return nil // approve and resume target the branch the plan was made on
	}
	r.meta.Branch, _ = git(ctx, r.root, "rev-parse", "--abbrev-ref", "HEAD")
	if r.meta.Branch == "HEAD" {
		// A detached worktree targets origin's default branch, so a run works
		// there without checking out main twice.
		head, err := git(ctx, r.root, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
		if err != nil {
			return errors.New("you are on a detached HEAD; check out the branch the pull request should target")
		}
		r.meta.Branch = strings.TrimPrefix(head, "origin/")
	}
	out, err := git(ctx, r.root, "ls-remote", "--heads", "origin", "refs/heads/"+r.meta.Branch)
	if err != nil {
		return fmt.Errorf("origin does not answer, so nothing could be pushed: %s", truncate(err.Error(), 200))
	}
	if out == "" {
		return fmt.Errorf("the pull request would target %s, which is not on origin yet: git push -u origin %s", r.meta.Branch, r.meta.Branch)
	}
	return nil
}

// claudeReady fails early when a session on this machine uses the claude CLI
// and it is missing or logged out (the desktop app's login is separate).
func claudeReady(ctx context.Context, o Options) error {
	uses, plans := false, o.LeadCmd
	if o.Hunt {
		plans = o.HuntCmd
	}
	for _, c := range []string{plans, o.ExamCmd} {
		uses = uses || strings.HasPrefix(strings.TrimSpace(c), "claude ")
	}
	if !uses {
		return nil
	}
	if _, err := exec.LookPath("claude"); err != nil {
		return errors.New("the claude CLI is not installed; it writes the plan and the exam: npm install -g @anthropic-ai/claude-code, then run claude and type /login")
	}
	// An older CLI without auth status fails here: find out on the first call.
	out, _ := exec.CommandContext(ctx, "claude", "auth", "status").CombinedOutput()
	if strings.Contains(strings.NewReplacer(" ", "", `"`, "").Replace(string(out)), "loggedIn:false") {
		return errNotLoggedIn
	}
	return nil
}

var errNotLoggedIn = errors.New("the claude CLI is not logged in (the desktop app's login is separate): run claude, type /login, then try again")
