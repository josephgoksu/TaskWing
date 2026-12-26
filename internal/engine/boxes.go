package engine

import (
	"bufio"
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// How long a copy into a box may stand still, how long the box may take after
// the last byte, and how often a lost connection is tried again.
var (
	uploadStallTimeout  = 60 * time.Second
	uploadFinishTimeout = 10 * time.Minute
	uploadMaxTries      = 3
	uploadRetryDelay    = 2 * time.Second
)

func (r *runner) track(b *box.Box) {
	r.boxesMu.Lock()
	r.boxes = append(r.boxes, b)
	r.boxesMu.Unlock()
}

// untrack reports whether b was still tracked: whoever untracks a box deletes
// it, so it is never scanned and deleted twice.
func (r *runner) untrack(b *box.Box) bool {
	r.boxesMu.Lock()
	defer r.boxesMu.Unlock()
	i := slices.Index(r.boxes, b)
	if i >= 0 {
		r.boxes = slices.Delete(r.boxes, i, i+1)
	}
	return i >= 0
}

// scan reads what a box holds that could be a credential. A scan that cannot
// run is an error, never "nothing found". On boat every sandbox holds every
// agent login saved in the boat account, so all known agent logins are
// expected there; elsewhere only those of the run's agents are expected.
func (r *runner) scan(ctx context.Context, b *box.Box) (leaks []string, agentLogin bool, err error) {
	var sb strings.Builder
	rc, err := r.o.Provider.Exec(ctx, b, secretScanScript, nil, &sb)
	if err == nil && rc != 0 {
		err = fmt.Errorf("exit %d", rc)
	}
	if err != nil {
		return nil, false, err
	}
	agents := r.o.Router.Agents(r.o.Agent)
	if r.o.Provider.Name() == "boat" {
		agents = box.Agents
	}
	leaks, agentLogin = scanBox(sb.String(), agents...)
	return leaks, agentLogin, nil
}

// destroy scans a box for secrets, then deletes it (unless --keep).
func (r *runner) destroy(b *box.Box) {
	if !r.untrack(b) {
		return
	}
	if r.o.Provider.Sandboxed() {
		// The scan gets its own deadline: a box that stopped answering (the
		// usual reason to tear one down) must not use up the time to delete it.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		found, login, err := r.scan(ctx, b)
		cancel()
		if err == nil {
			r.boxesMu.Lock()
			r.agentLogin = r.agentLogin || login
			for _, f := range found {
				r.secrets = append(r.secrets, f+" in "+b.Name)
			}
			r.boxesMu.Unlock()
			if len(found) > 0 {
				r.ev.log("secret.found", map[string]any{"box": b.ID, "kinds": found})
			}
		} else {
			r.boxesMu.Lock()
			r.scanFailed = append(r.scanFailed, b.Name)
			r.boxesMu.Unlock()
			r.ev.log("secret.scan_failed", map[string]any{"box": b.ID, "error": err.Error()})
			r.ui.say("  %s secret scan could not run on %s: %v", r.ui.amber("!"), b.Name, err)
		}
	}
	if r.o.Keep {
		r.ev.log("box.kept", map[string]any{"box": b.ID})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := r.o.Provider.Destroy(ctx, b); err != nil {
		r.ui.say("  %s could not delete box %s: %v (taskwing doctor finds it)", r.ui.amber("!"), b.ID, err)
		return
	}
	r.ev.log("box.state", map[string]any{"box": b.ID, "state": "deleted"})
}

// pushCreds lists what in a fresh box would let an agent push as the user:
// GitHub tokens, a gh login, an SSH key or agent. Agents never start in such
// a box.
func (r *runner) pushCreds(ctx context.Context, b *box.Box) ([]string, error) {
	if !r.o.Provider.Sandboxed() {
		return nil, nil
	}
	found, _, err := r.scan(ctx, b)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(found, func(name string) bool { return !canPush(name) }), nil
}

// bundle writes what a box needs to path: a line with the ids of base and of
// dir's HEAD, then a pack of the commits from base on. The history before base
// stays here, because in a large repository it is most of the bytes. A git
// bundle cannot leave it out. An empty base means HEAD.
func bundle(ctx context.Context, dir, base, path string) error {
	head, err := git(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if base, err = git(ctx, dir, "rev-parse", "--verify", cmp.Or(base, head)+"^{commit}"); err != nil {
		return err
	}
	// Renamed when it is whole: a run killed here must not leave half a copy
	// for resume.
	part := path + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, filePerm)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := fmt.Fprintln(f, base, head); err != nil {
		return err
	}
	var errb strings.Builder
	cmd := exec.CommandContext(ctx, "git", append(slices.Clone(hostGit), "pack-objects", "--revs", "--shallow", "--stdout", "-q")...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, f, &errb
	cmd.Stdin = strings.NewReader("--shallow " + base + "\n" + head + "\n")
	if err := cmd.Run(); err != nil {
		return withDetail(fmt.Errorf("git pack-objects: %w", err), errb.String())
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(part, path)
}

// cleanup deletes any box still alive, for example after Ctrl-C or an error.
func (r *runner) cleanup() {
	r.boxesMu.Lock()
	left := append([]*box.Box(nil), r.boxes...)
	r.boxesMu.Unlock()
	var wg sync.WaitGroup
	for _, b := range left {
		wg.Add(1)
		go func(b *box.Box) { defer wg.Done(); r.destroy(b) }(b)
	}
	wg.Wait()
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// upload copies what bundle wrote into the box and checks it out on a new
// branch. A copy that stalls or loses its connection is tried again.
func (r *runner) upload(ctx context.Context, b *box.Box, path, branch string) error {
	for try := 1; ; try++ {
		again, err := r.uploadOnce(ctx, b, path, branch)
		switch {
		case err == nil:
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case !again || try >= uploadMaxTries:
			return fmt.Errorf("copying the repository into box %s failed after %d %s: %w", b.ID, try, plural(try, "try", "tries"), err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(uploadRetryDelay):
		}
	}
}

// uploadOnce reports whether a failed copy is worth another try: when the
// connection failed, not when the box answered that a step went wrong.
func (r *runner) uploadOnce(parent context.Context, b *box.Box, path, branch string) (again bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	pack := bufio.NewReader(f)
	line, _ := pack.ReadString('\n')
	base, head, ok := strings.Cut(strings.TrimSpace(line), " ")
	if !ok {
		return false, fmt.Errorf("%s is not a copy of a repository", path)
	}
	format := "sha1"
	if len(head) == 64 {
		format = "sha256"
	}
	script := fmt.Sprintf(`set -e -o pipefail
exec 2>&1
# A try that was stopped may still run here.
if p=$(cat "$TW_REPO.pid" 2>/dev/null); then pkill -9 -P "$p" || true; kill -9 "$p" 2>/dev/null || true; fi
rm -rf "$TW_REPO"
mkdir -p "$TW_REPO"
echo $$ > "$TW_REPO.pid"
cd "$TW_REPO"
git init -q --object-format=%s </dev/null
base64 -d | git index-pack --stdin >/dev/null || { echo "git index-pack failed"; exit 1; }
echo %s > .git/shallow
git checkout -q -B %s %s </dev/null
git config user.name %s
git config user.email %s
git rev-parse HEAD > "$TW_REPO.start"
rm "$TW_REPO.pid"
`, format, shq(base), shq(branch), shq(head), shq(r.author[0]), shq(r.author[1]))

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	timer := time.AfterFunc(uploadStallTimeout, cancel)
	defer timer.Stop()
	// Base64 both ways, so no terminal layer in between can damage the bytes.
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		enc := base64.NewEncoder(base64.StdEncoding, pw)
		_, err := io.Copy(enc, pack)
		if err == nil {
			err = enc.Close()
		}
		pw.CloseWithError(err)
	}()
	src := &timedReader{r: pr, timer: timer}
	var out strings.Builder
	rc, err := r.o.Provider.Exec(ctx, b, script, src, &out)
	step := "sending the repository"
	if src.sent.Load() {
		step = "unpacking/checking out in the box"
	}
	switch {
	case err == nil && rc == 0:
		return false, nil
	case ctx.Err() != nil:
		return true, fmt.Errorf("%s made no progress and was stopped", step)
	case err != nil:
		return true, fmt.Errorf("%s: %w", step, err)
	}
	return false, withDetail(fmt.Errorf("%s: exit %d", step, rc), lastLines(out.String(), 3))
}

// timedReader pushes the timer back with every read that moves bytes. A copy of
// a few KB is in the pipe at once, so only the longer limit stops that one.
type timedReader struct {
	r     io.Reader
	timer *time.Timer
	sent  atomic.Bool // everything was read
}

func (t *timedReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	switch {
	case err == io.EOF:
		t.sent.Store(true)
		t.timer.Reset(uploadFinishTimeout)
	case n > 0:
		t.timer.Reset(uploadStallTimeout)
	}
	return n, err
}
