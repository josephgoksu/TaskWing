package engine

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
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

// bundle writes HEAD of dir into a git bundle at path.
func bundle(ctx context.Context, dir, path string) error {
	_, err := git(ctx, dir, "bundle", "create", path, "HEAD")
	return err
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

// upload copies a git bundle into the box and checks it out on a new branch.
func (r *runner) upload(ctx context.Context, b *box.Box, bundle, branch string) error {
	f, err := os.Open(bundle)
	if err != nil {
		return err
	}
	defer f.Close()
	// Base64 both ways, so no terminal layer in between can damage the bytes.
	pr, pw := io.Pipe()
	go func() {
		enc := base64.NewEncoder(base64.StdEncoding, pw)
		_, err := io.Copy(enc, f)
		if err == nil {
			err = enc.Close()
		}
		pw.CloseWithError(err)
	}()
	script := fmt.Sprintf(`set -e
exec 2>&1
rm -rf "$TW_REPO" "$TW_REPO.bundle"
mkdir -p "$(dirname "$TW_REPO")"
base64 -d > "$TW_REPO.bundle"
git clone -q "$TW_REPO.bundle" "$TW_REPO" </dev/null
cd "$TW_REPO"
git checkout -q -B %s </dev/null
git remote remove origin </dev/null || true
git config user.name %s
git config user.email %s
git rev-parse HEAD > "$TW_REPO.start"
`, shq(branch), shq(r.author[0]), shq(r.author[1]))
	var out strings.Builder
	rc, err := r.o.Provider.Exec(ctx, b, script, pr, &out)
	pr.Close()
	if err != nil {
		return err
	}
	if rc != 0 {
		return fmt.Errorf("copying the repository into box %s failed (exit %d): %s", b.ID, rc, lastLines(out.String(), 3))
	}
	return nil
}
