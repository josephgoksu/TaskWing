package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

func shortenUploadTimeouts(t *testing.T, stall, finish, delay time.Duration, maxTries int) {
	t.Helper()
	wasStall, wasFinish, wasDelay, wasTries := uploadStallTimeout, uploadFinishTimeout, uploadRetryDelay, uploadMaxTries
	uploadStallTimeout = stall
	uploadFinishTimeout = finish
	uploadRetryDelay = delay
	uploadMaxTries = maxTries
	t.Cleanup(func() {
		uploadStallTimeout = wasStall
		uploadFinishTimeout = wasFinish
		uploadRetryDelay = wasDelay
		uploadMaxTries = wasTries
	})
}

func commitFile(t *testing.T, repo, name, body, msg string) string {
	t.Helper()
	p := filepath.Join(repo, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	sh(t, repo, "git", "add", "-A")
	sh(t, repo, "git", "commit", "-q", "-m", msg)
	return sh(t, repo, "git", "rev-parse", "HEAD")
}

func hasCommit(dir, sha string) bool {
	cmd := exec.Command("git", "cat-file", "-e", sha+"^{commit}")
	cmd.Dir = dir
	return cmd.Run() == nil
}

// verifyBoxRoundTrip verifies that a box unpacked at baseSHA/headSHA on branch
// supports making new commits, creating a base..HEAD bundle, fetching it back
// into hostRepo, and resetting hard to baseSHA.
func verifyBoxRoundTrip(t *testing.T, hostRepo string, b *box.Box, baseSHA, headSHA, branch, fetchRef string) {
	t.Helper()
	if got := sh(t, b.RepoDir, "git", "rev-parse", "HEAD"); got != headSHA {
		t.Fatalf("box HEAD = %s, want %s", got, headSHA)
	}
	if got := sh(t, b.RepoDir, "git", "rev-parse", baseSHA); got != baseSHA {
		t.Fatalf("box base = %s, want %s", got, baseSHA)
	}
	if got := sh(t, b.RepoDir, "git", "rev-parse", "--abbrev-ref", "HEAD"); got != branch {
		t.Fatalf("box branch = %q, want %q", got, branch)
	}
	startBytes, err := os.ReadFile(b.RepoDir + ".start")
	if err != nil {
		t.Fatalf("read .start: %v", err)
	}
	if got := strings.TrimSpace(string(startBytes)); got != headSHA {
		t.Fatalf(".start = %q, want %q", got, headSHA)
	}

	newCommit := commitFile(t, b.RepoDir, "agent-work.txt", "done\n", "agent commit")
	outBundle := filepath.Join(t.TempDir(), "out.bundle")
	sh(t, b.RepoDir, "git", "bundle", "create", outBundle, baseSHA+"..HEAD")
	sh(t, hostRepo, "git", "fetch", "-q", outBundle, "+HEAD:"+fetchRef)
	if got := sh(t, hostRepo, "git", "rev-parse", fetchRef); got != newCommit {
		t.Fatalf("host fetched %s, want %s", got, newCommit)
	}

	// Exam box resets back to baseSHA to verify existing checks / clean state.
	sh(t, b.RepoDir, "git", "reset", "-q", "--hard", baseSHA)
	if got := sh(t, b.RepoDir, "git", "rev-parse", "HEAD"); got != baseSHA {
		t.Fatalf("after reset --hard base: HEAD = %s, want %s", got, baseSHA)
	}
}

func TestShallowPackMultiCommitRepo(t *testing.T) {
	repo := newRepo(t)
	parent1 := sh(t, repo, "git", "rev-parse", "HEAD")
	parent2 := commitFile(t, repo, "history.txt", "old\n", "second commit")
	baseSHA := commitFile(t, repo, "base.txt", "base\n", "base commit")

	r := bareRunner(t, repo, Options{})
	packPath := filepath.Join(r.dir, "base.pack")
	if err := bundle(context.Background(), repo, baseSHA, packPath); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(packPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != filePerm {
		t.Errorf("pack mode = %o, want %o", perm, filePerm)
	}

	b, err := r.o.Provider.Create(context.Background(), "multi")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.upload(context.Background(), b, packPath, "tw/c1"); err != nil {
		t.Fatal(err)
	}
	if hasCommit(b.RepoDir, parent1) || hasCommit(b.RepoDir, parent2) {
		t.Fatalf("parent history leaked into shallow box (parent1=%v parent2=%v)", hasCommit(b.RepoDir, parent1), hasCommit(b.RepoDir, parent2))
	}
	verifyBoxRoundTrip(t, repo, b, baseSHA, baseSHA, "tw/c1", "refs/test/multi")
}

func TestShallowPackRootCommitRepo(t *testing.T) {
	repo := newRepo(t) // single root commit
	rootSHA := sh(t, repo, "git", "rev-parse", "HEAD")

	r := bareRunner(t, repo, Options{})
	packPath := filepath.Join(r.dir, "root.pack")
	if err := bundle(context.Background(), repo, rootSHA, packPath); err != nil {
		t.Fatal(err)
	}
	b, err := r.o.Provider.Create(context.Background(), "root")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.upload(context.Background(), b, packPath, "tw/root"); err != nil {
		t.Fatal(err)
	}
	verifyBoxRoundTrip(t, repo, b, rootSHA, rootSHA, "tw/root", "refs/test/root")
}

func TestShallowPackEmptyBaseDefaultsToHead(t *testing.T) {
	repo := newRepo(t)
	parentSHA := sh(t, repo, "git", "rev-parse", "HEAD")
	headSHA := commitFile(t, repo, "top.txt", "top\n", "top commit")

	r := bareRunner(t, repo, Options{})
	packPath := filepath.Join(r.dir, "emptybase.pack")
	if err := bundle(context.Background(), repo, "", packPath); err != nil {
		t.Fatal(err)
	}
	b, err := r.o.Provider.Create(context.Background(), "emptybase")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.upload(context.Background(), b, packPath, "tw/exam"); err != nil {
		t.Fatal(err)
	}
	if hasCommit(b.RepoDir, parentSHA) {
		t.Fatalf("parent commit %s should not be present when base defaults to HEAD", parentSHA)
	}
	verifyBoxRoundTrip(t, repo, b, headSHA, headSHA, "tw/exam", "refs/test/emptybase")
}

func TestShallowPackRepairAndJoinedCopy(t *testing.T) {
	repo := newRepo(t)
	oldParent := sh(t, repo, "git", "rev-parse", "HEAD")
	baseSHA := commitFile(t, repo, "base.txt", "base\n", "base commit")

	r := bareRunner(t, repo, Options{})

	// 1. Repair copy: card already has commits on top of r.base at a ref.
	c1 := built(t, r, 1, "a.txt", map[string]string{"a.txt": "piece one\n"})
	c1Head := sh(t, repo, "git", "rev-parse", c1.ref)

	repairPack := filepath.Join(r.dir, "repair.bundle")
	if err := r.bundleRef(context.Background(), c1.ref, repairPack); err != nil {
		t.Fatal(err)
	}
	repairBox, err := r.o.Provider.Create(context.Background(), "repair")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.upload(context.Background(), repairBox, repairPack, "tw/c1-repair"); err != nil {
		t.Fatal(err)
	}
	if hasCommit(repairBox.RepoDir, oldParent) {
		t.Fatalf("repair box has parent commit %s before r.base", oldParent)
	}
	verifyBoxRoundTrip(t, repo, repairBox, baseSHA, c1Head, "tw/c1-repair", "refs/test/repair")

	// 2. Joined copy: merge commits joining two cards on top of r.base.
	c2 := built(t, r, 2, "b.txt", map[string]string{"b.txt": "piece two\n"})
	joinWT := filepath.Join(r.dir, "join")
	sh(t, repo, "git", "worktree", "add", "-q", "--detach", joinWT, baseSHA)
	sh(t, joinWT, "git", "merge", "-q", "--no-ff", "-m", "join c1", c1.ref)
	sh(t, joinWT, "git", "merge", "-q", "--no-ff", "-m", "join c2", c2.ref)
	joinHead := sh(t, joinWT, "git", "rev-parse", "HEAD")

	joinPack := filepath.Join(r.dir, "joined.bundle")
	if err := bundle(context.Background(), joinWT, r.base, joinPack); err != nil {
		t.Fatal(err)
	}
	joinBox, err := r.o.Provider.Create(context.Background(), "joined")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.upload(context.Background(), joinBox, joinPack, "tw/exam"); err != nil {
		t.Fatal(err)
	}
	if hasCommit(joinBox.RepoDir, oldParent) {
		t.Fatalf("joined box has parent commit %s before r.base", oldParent)
	}
	verifyBoxRoundTrip(t, repo, joinBox, baseSHA, joinHead, "tw/exam", "refs/test/joined")
}

type fakeUploadProvider struct {
	box.Local
	execFn func(ctx context.Context, b *box.Box, script string, stdin io.Reader, stdout io.Writer) (int, error)
}

func (f *fakeUploadProvider) Exec(ctx context.Context, b *box.Box, script string, stdin io.Reader, stdout io.Writer) (int, error) {
	return f.execFn(ctx, b, script, stdin, stdout)
}

func makeTestPack(t *testing.T) (*runner, *box.Box, string) {
	t.Helper()
	repo := newRepo(t)
	r := bareRunner(t, repo, Options{})
	packPath := filepath.Join(r.dir, "repo.pack")
	if err := bundle(context.Background(), repo, r.base, packPath); err != nil {
		t.Fatal(err)
	}
	b, err := r.o.Provider.Create(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	return r, b, packPath
}

func TestUploadStallTimeoutAndRetries(t *testing.T) {
	shortenUploadTimeouts(t, 60*time.Millisecond, 2*time.Second, 10*time.Millisecond, 3)
	r, b, packPath := makeTestPack(t)

	var calls atomic.Int32
	r.o.Provider = &fakeUploadProvider{
		execFn: func(ctx context.Context, _ *box.Box, _ string, _ io.Reader, _ io.Writer) (int, error) {
			calls.Add(1)
			// Block without reading stdin until cancelled by the stall watchdog.
			<-ctx.Done()
			return -1, ctx.Err()
		},
	}

	start := time.Now()
	err := r.upload(context.Background(), b, packPath, "tw/c1")
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected stall timeout error, got nil")
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("calls = %d, want 3", got)
	}
	if elapsed > 2*time.Second {
		t.Errorf("took %v, expected stall timeout near 3 * 60ms", elapsed)
	}
	msg := err.Error()
	if !strings.Contains(msg, "sending the repository") || !strings.Contains(msg, "after 3 tries") {
		t.Errorf("error %q should name failing step and try count", msg)
	}
}

func TestUploadFinishTimeoutAndRetries(t *testing.T) {
	shortenUploadTimeouts(t, 2*time.Second, 60*time.Millisecond, 10*time.Millisecond, 3)
	r, b, packPath := makeTestPack(t)

	var calls atomic.Int32
	r.o.Provider = &fakeUploadProvider{
		execFn: func(ctx context.Context, _ *box.Box, _ string, stdin io.Reader, _ io.Writer) (int, error) {
			calls.Add(1)
			// Read all of stdin (EOF switches watchdog to finish timeout), then block.
			if _, err := io.Copy(io.Discard, stdin); err != nil {
				return -1, err
			}
			<-ctx.Done()
			return -1, ctx.Err()
		},
	}

	start := time.Now()
	err := r.upload(context.Background(), b, packPath, "tw/c1")
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected finish timeout error, got nil")
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("calls = %d, want 3", got)
	}
	if elapsed > 2*time.Second {
		t.Errorf("took %v, expected finish timeout near 3 * 60ms", elapsed)
	}
	msg := err.Error()
	if !strings.Contains(msg, "unpacking/checking out in the box") || !strings.Contains(msg, "after 3 tries") {
		t.Errorf("error %q should name failing step and try count", msg)
	}
}

func TestUploadProgressResetsStallTimeout(t *testing.T) {
	shortenUploadTimeouts(t, 80*time.Millisecond, 2*time.Second, 10*time.Millisecond, 1)
	r, b, packPath := makeTestPack(t)

	r.o.Provider = &fakeUploadProvider{
		execFn: func(ctx context.Context, _ *box.Box, _ string, stdin io.Reader, _ io.Writer) (int, error) {
			// Drip-read 16 bytes every 10ms across >80ms total; each read resets stall timer.
			buf := make([]byte, 16)
			for {
				_, err := stdin.Read(buf)
				if errors.Is(err, io.EOF) {
					return 0, nil
				}
				if err != nil {
					return -1, err
				}
				select {
				case <-ctx.Done():
					return -1, ctx.Err()
				case <-time.After(10 * time.Millisecond):
				}
			}
		},
	}

	if err := r.upload(context.Background(), b, packPath, "tw/c1"); err != nil {
		t.Fatalf("steady progress should not trigger stall timeout: %v", err)
	}
}

func TestUploadRetrySucceedsAfterTransientError(t *testing.T) {
	shortenUploadTimeouts(t, 2*time.Second, 2*time.Second, 10*time.Millisecond, 3)
	r, b, packPath := makeTestPack(t)
	local := r.o.Provider

	var calls atomic.Int32
	r.o.Provider = &fakeUploadProvider{
		execFn: func(ctx context.Context, b *box.Box, script string, stdin io.Reader, stdout io.Writer) (int, error) {
			n := calls.Add(1)
			if n < 3 {
				// Simulate a connection drop after leaving partial state on try 1.
				if n == 1 {
					_ = os.MkdirAll(b.RepoDir, 0o755)
					_ = os.WriteFile(filepath.Join(b.RepoDir, "partial.tmp"), []byte("junk"), 0o600)
				}
				return -1, fmt.Errorf("ssh: connection reset by peer (try %d)", n)
			}
			return local.Exec(ctx, b, script, stdin, stdout)
		},
	}

	if err := r.upload(context.Background(), b, packPath, "tw/c1"); err != nil {
		t.Fatalf("expected upload to succeed on 3rd try: %v", err)
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("calls = %d, want 3", got)
	}
	if _, err := os.Stat(filepath.Join(b.RepoDir, "partial.tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("partial state from failed attempt was not cleaned up")
	}
	if got := sh(t, b.RepoDir, "git", "rev-parse", "HEAD"); got != r.base {
		t.Errorf("box HEAD = %s, want %s", got, r.base)
	}
}

func TestUploadNoRetryAfterUserCancellation(t *testing.T) {
	shortenUploadTimeouts(t, 2*time.Second, 2*time.Second, 50*time.Millisecond, 3)
	r, b, packPath := makeTestPack(t)

	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	r.o.Provider = &fakeUploadProvider{
		execFn: func(execCtx context.Context, _ *box.Box, _ string, _ io.Reader, _ io.Writer) (int, error) {
			calls.Add(1)
			cancel()
			<-execCtx.Done()
			return -1, execCtx.Err()
		},
	}

	err := r.upload(ctx, b, packPath, "tw/c1")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("calls = %d, want 1 (must not retry after user cancellation)", got)
	}
}

func TestUploadNoRetryOnRemoteScriptNonZeroExit(t *testing.T) {
	shortenUploadTimeouts(t, 2*time.Second, 2*time.Second, 10*time.Millisecond, 3)
	r, b, packPath := makeTestPack(t)

	t.Run("provider returns non-zero without step marker", func(t *testing.T) {
		var calls atomic.Int32
		r.o.Provider = &fakeUploadProvider{
			execFn: func(_ context.Context, _ *box.Box, _ string, stdin io.Reader, stdout io.Writer) (int, error) {
				calls.Add(1)
				_, _ = io.Copy(io.Discard, stdin)
				_, _ = io.WriteString(stdout, "disk full\n")
				return 1, nil
			},
		}
		err := r.upload(context.Background(), b, packPath, "tw/c1")
		if err == nil {
			t.Fatal("expected error on remote exit 1")
		}
		if got := calls.Load(); got != 1 {
			t.Errorf("calls = %d, want 1 (must not retry remote exit)", got)
		}
		msg := err.Error()
		if !strings.Contains(msg, "unpacking/checking out in the box") || !strings.Contains(msg, "after 1 try") || !strings.Contains(msg, "disk full") {
			t.Errorf("unexpected error message: %q", msg)
		}
	})

	t.Run("real remote git index-pack failure names step", func(t *testing.T) {
		local := &box.Local{Root: t.TempDir()}
		b2, err := local.Create(context.Background(), "corrupt")
		if err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int32
		r.o.Provider = &fakeUploadProvider{
			execFn: func(ctx context.Context, b *box.Box, script string, stdin io.Reader, stdout io.Writer) (int, error) {
				calls.Add(1)
				return local.Exec(ctx, b, script, stdin, stdout)
			},
		}
		// Valid header followed by corrupt pack bytes.
		corruptPath := filepath.Join(r.dir, "corrupt.pack")
		body := fmt.Sprintf("%s %s\nnot-a-valid-pack", r.base, r.base)
		if err := os.WriteFile(corruptPath, []byte(body), filePerm); err != nil {
			t.Fatal(err)
		}
		err = r.upload(context.Background(), b2, corruptPath, "tw/c1")
		if err == nil {
			t.Fatal("expected error for corrupt pack")
		}
		if got := calls.Load(); got != 1 {
			t.Errorf("calls = %d, want 1", got)
		}
		msg := err.Error()
		if !strings.Contains(msg, "git index-pack") || !strings.Contains(msg, "after 1 try") {
			t.Errorf("error %q should name git index-pack and 1 try", msg)
		}
	})
}
