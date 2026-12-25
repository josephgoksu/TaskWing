package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// errOwnCommits is join's refusal to rebuild a branch the user committed on.
// Nothing may move such a branch, a review putting back older work neither.
var errOwnCommits = errors.New("has commits of your own")

func (r *runner) join(ctx context.Context, plan *Plan, cards []*cardRun, branch string) error {
	wt := filepath.Join(r.dir, "join")
	// The branch is TaskWing's to rebuild, until the user commits on it.
	if at, err := git(ctx, r.root, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil && r.meta.Joined != "" && at != r.meta.Joined {
		return fmt.Errorf("branch %s %w; move them first: git branch -m %s my-work", branch, errOwnCommits, branch)
	}
	// Clean any prior join worktree (a repair round, a resume). Git also forgets
	// one whose folder is already gone, which would keep the branch taken.
	_, _ = r.gitWrite(ctx, "worktree", "remove", "--force", wt)
	_ = os.RemoveAll(wt)
	if _, err := r.gitWrite(ctx, "worktree", "add", "-q", "-B", branch, wt, r.base); err != nil {
		return err
	}
	// However this ends (Ctrl-C in a second round too), what is on the branch
	// is TaskWing's: resume must not take it for the user's own commits.
	defer func() {
		r.meta.Joined, _ = git(context.Background(), wt, "rev-parse", "HEAD")
		r.saveJSON(runMetaFile, r.meta)
	}()
	joined := 0
	var leftOut []string
	// Pieces that kept to their own files go first: in a conflict the one that
	// strayed into another's files loses, not the owner.
	order := slices.Clone(cards)
	slices.SortStableFunc(order, func(a, b *cardRun) int {
		return cmp.Compare(min(len(a.outside), 1), min(len(b.outside), 1))
	})
	for _, cr := range order {
		cr.joined = false
		cr.leftOut = ""
		if cr.state != stDone {
			continue
		}
		why, err := r.mergeCard(ctx, wt, cr, plan)
		if err != nil {
			return err
		}
		if cr.joined = why == ""; cr.joined {
			joined++
			continue
		}
		cr.leftOut = why
		leftOut = append(leftOut, fmt.Sprintf("%02d %s %s", cr.n, cr.card.Title, why))
		r.ev.log("join.conflict", map[string]any{"card": cr.card.ID, "why": why})
	}
	r.ui.say("  Joined %d %s on branch %s", joined, plural(joined, "piece", "pieces"), branch)
	for _, c := range leftOut {
		r.ui.say("  %s %s and was left out", r.ui.red("✗"), c)
	}
	for _, cr := range cards {
		if len(cr.outside) > 0 {
			names := make([]string, len(cr.outside))
			for i, f := range cr.outside {
				names[i] = safeName(f)
			}
			r.ui.say("  %s %02d changed files outside its area: %s", r.ui.amber("!"), cr.n, truncate(strings.Join(names, ", "), 100))
		}
	}
	if joined == 0 {
		return errors.New("nothing could be joined")
	}
	return nil
}

// mergeCard merges a card's commits in the join worktree wt. When the card
// must be left out it says why, and wt is as it was before.
func (r *runner) mergeCard(ctx context.Context, wt string, cr *cardRun, plan *Plan) (why string, err error) {
	if i := slices.IndexFunc(cr.files, func(f string) bool { return strings.Contains(strings.ToLower(f), examMarker) }); i >= 0 {
		// The hidden tests would no longer apply, for every piece.
		return "wrote an exam file (" + safeName(cr.files[i]) + ")", nil
	}
	before, _ := git(ctx, wt, "rev-parse", "HEAD")
	msg := fmt.Sprintf("Join %02d: %s", cr.n, cr.card.Title)
	// With rerere on, git may settle a conflict and still fail, naming no file.
	_, mergeErr := git(ctx, wt, "-c", "rerere.enabled=false", "merge", "--no-ff", "--no-edit", "-m", msg, cr.ref)
	if mergeErr == nil {
		return "", nil
	}
	raw, _ := gitRaw(ctx, wt, "diff", "--name-only", "--diff-filter=U", "-z")
	unmerged := splitNUL(raw)
	if len(unmerged) > 0 && r.resolveConflict(ctx, wt, cr, unmerged, plan) {
		return "", nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	_, _ = git(ctx, wt, "merge", "--abort")
	_, _ = git(ctx, wt, "reset", "-q", "--hard", before)
	_, _ = git(ctx, wt, "clean", "-fdq")
	if len(unmerged) == 0 {
		// An unrelated history, or a path this machine cannot check out.
		// Git's own words, not the long command in front of them.
		_, said, _ := strings.Cut(mergeErr.Error(), cr.ref+": ")
		if _, words, ok := strings.Cut(said, ": "); ok { // after "exit status 1"
			said = words
		}
		return "could not be merged: " + truncate(cmp.Or(said, mergeErr.Error()), 120), nil
	}
	return "conflicted with the other pieces", nil
}
