//go:build !windows

package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// fakeBrowser puts a stand-in agent-browser and npm in front of the PATH and
// returns the file that lists every call. body decides how agent-browser ends.
func fakeBrowser(t *testing.T, body string) (calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	browser := "#!/usr/bin/env bash\necho \"browser[$AGENT_BROWSER_SESSION|$AGENT_BROWSER_ARGS] $*\" >> '" + calls + "'\n" + body + "\n"
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	npm := "#!/usr/bin/env bash\necho \"npm $*\" >> '" + calls + "'\nmkdir -p \"$HOME/.tw-browser/bin\" && cp '" + dir + "/agent-browser' \"$HOME/.tw-browser/bin/\"\n"
	for f, text := range map[string]string{"agent-browser": browser, "bin/agent-browser": browser, "bin/npm": npm} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENT_BROWSER_ARGS", "")
	t.Setenv("AGENT_BROWSER_SESSION", "the-users-own")
	return calls
}

// notInstalled takes agent-browser off the PATH; npm stays.
func notInstalled(t *testing.T, calls string) {
	t.Helper()
	if err := os.Remove(filepath.Join(filepath.Dir(calls), "bin", "agent-browser")); err != nil {
		t.Fatal(err)
	}
	if out, _, _ := run(t, t.TempDir(), "bash", "-c", "command -v agent-browser; true"); out != "" {
		t.Skip("this machine has its own agent-browser: " + out)
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

// buildPage builds one browser card with an agent that keeps its prompt and
// uses the browser it was given.
func buildPage(t *testing.T, p box.Provider) (r *runner, cr *cardRun, prompt, out string) {
	t.Helper()
	quietSecrets(t)
	r = bareRunner(t, newRepo(t), Options{})
	var err error
	if r.ev, err = openEvents(r.dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.ev.close)
	r.id = "tw-20261225-120000-ab12"
	if p != nil {
		r.o.Provider = p
	}
	r.o.AgentCmd = `cat > "` + r.dir + `/prompt"; [ ! -x "$TW_REPO.browser" ] || "$TW_REPO.browser" open "http://localhost:3000/a b"; echo x > page.html`
	cards, err := r.build(context.Background(), &Plan{Cards: []Card{{ID: "c1", Title: "Page", Owns: []string{"page.html"}, Prompt: "p", Browser: true}}}, nil)
	if err != nil || cards[0].state != stDone {
		t.Fatalf("%v %+v", err, cards)
	}
	return r, cards[0], readText(t, filepath.Join(r.dir, "prompt")), r.o.Out.(*bytes.Buffer).String()
}

func wantCalls(t *testing.T, calls string, want ...string) {
	t.Helper()
	if got := strings.TrimSpace(readText(t, calls)); got != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
}

func TestBrowserInLocalMode(t *testing.T) {
	calls := fakeBrowser(t, "")
	r, cr, prompt, _ := buildPage(t, nil)
	wantCalls(t, calls,
		"browser[tw-ab12-01|] open about:blank",
		"browser[tw-ab12-01|] close",
		"browser[tw-ab12-01|] open http://localhost:3000/a b",
		"browser[tw-ab12-01|] close") // no Chrome stays on the user's machine
	if !strings.Contains(prompt, "/repo.browser\n") || !strings.Contains(prompt, "skills get core") {
		t.Errorf("prompt:\n%s", prompt)
	}
	if got := readEvents(t, r.dir, "browser.ready"); len(got) != 1 || got[0]["card"] != "c1" {
		t.Errorf("events: %v", got)
	}
	rec := r.buildReceipt(&Plan{}, []*cardRun{cr}, &Result{}, 0, nil)
	if !rec.Cards[0].Browser {
		t.Error("the receipt does not say that the card had a browser")
	}
}

func TestNoBrowser(t *testing.T) {
	check := func(t *testing.T, r *runner, cr *cardRun, prompt, out, reason string) {
		t.Helper()
		if strings.Contains(prompt, ".browser") || !strings.Contains(prompt, "You have no browser") {
			t.Errorf("prompt:\n%s", prompt)
		}
		got := readEvents(t, r.dir, "browser.ready", "browser.unavailable")
		if len(got) != 1 || got[0]["card"] != "c1" || !strings.Contains(got[0]["reason"].(string), reason) {
			t.Errorf("events: %v, want the reason %q", got, reason)
		}
		if strings.Count(out, "No browser for piece 01") != 1 || !strings.Contains(out, reason) || cr.browser {
			t.Errorf("receipt %v, terminal:\n%s", cr.browser, out)
		}
	}
	t.Run("local mode installs nothing", func(t *testing.T) {
		calls := fakeBrowser(t, "")
		notInstalled(t, calls)
		r, cr, prompt, out := buildPage(t, nil)
		check(t, r, cr, prompt, out, "not installed on this machine")
		wantCalls(t, calls, "")
	})
	t.Run("local mode keeps Chrome's sandbox", func(t *testing.T) {
		calls := fakeBrowser(t, `[ "$1" != open ] || { printf 'starting\n\033[31mNo usable sandbox!\033[0m\n' >&2; exit 1; }`)
		r, cr, prompt, out := buildPage(t, nil)
		check(t, r, cr, prompt, out, "it did not start: starting No usable sandbox!")
		if got := readText(t, calls); strings.Contains(got, "no-sandbox") || strings.Contains(got, "npm") {
			t.Errorf("calls:\n%s", got)
		}
	})
	// The key lies across the first 4 KB, where the output was once cut.
	t.Run("a key in a long output", func(t *testing.T) {
		calls := fakeBrowser(t, `[ "$1" != open ] || { head -c 4060 /dev/zero | tr '\0' x; echo " ghp_`+strings.Repeat("a1B2", 8)+`"; exit 1; }`)
		r, cr, prompt, out := buildPage(t, nil)
		check(t, r, cr, prompt, out, "something that looks like a credential")
		if strings.Contains(out, "ghp_") || !strings.Contains(readText(t, calls), "open about:blank") {
			t.Errorf("terminal:\n%s", out)
		}
	})
	t.Run("the image's own arguments stay", func(t *testing.T) {
		calls := fakeBrowser(t, `[ "$1" != open ]`)
		t.Setenv("AGENT_BROWSER_ARGS", "--mine")
		r, cr, prompt, out := buildPage(t, &sandboxedLocal{box.Local{Root: t.TempDir()}})
		check(t, r, cr, prompt, out, "it did not start")
		wantCalls(t, calls, "browser[tw-ab12-01|--mine] open about:blank", "browser[tw-ab12-01|--mine] close")
	})
	t.Run("the provider could not prepare one", func(t *testing.T) {
		calls := fakeBrowser(t, "")
		p := &browserImage{sandboxedLocal: sandboxedLocal{box.Local{Root: t.TempDir()}}, err: errors.New("docker build failed: \x1b[31mexit 1\x1b[0m")}
		r, cr, prompt, out := buildPage(t, p)
		check(t, r, cr, prompt, out, "docker build failed: exit 1")
		wantCalls(t, calls, "")
		if p.calls != 1 {
			t.Errorf("prepared %d times", p.calls)
		}
	})
}

// In a sandbox a missing agent-browser is installed, and Chrome runs without
// its own sandbox only where it cannot start with it.
func TestBrowserInASandbox(t *testing.T) {
	calls := fakeBrowser(t, `[ "$1" != open ] || [ -n "$AGENT_BROWSER_ARGS" ]`)
	notInstalled(t, calls)
	home := os.Getenv("HOME")
	_, cr, prompt, _ := buildPage(t, &sandboxedLocal{box.Local{Root: t.TempDir()}})
	if !cr.browser || !strings.Contains(prompt, "/repo.browser\n") {
		t.Errorf("no browser; prompt:\n%s", prompt)
	}
	wantCalls(t, calls,
		"npm install -g --prefix "+home+"/.tw-browser agent-browser@0.45.1",
		"browser[tw-ab12-01|] open about:blank",
		"browser[tw-ab12-01|] close",
		"browser[tw-ab12-01|--no-sandbox] open about:blank",
		"browser[tw-ab12-01|--no-sandbox] close",
		"browser[tw-ab12-01|--no-sandbox] open http://localhost:3000/a b") // the box goes, and Chrome with it
}

// A command that hangs is stopped, and a daemon it leaves does not hold the call.
func TestLimit(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	out, _, _ := run(t, t.TempDir(), "bash", "-c", limitFn+`log='`+log+`'
limit 1 sleep 30; echo "slow $?"
limit 5 bash -c 'sleep 30 & echo started; exit 3'; echo "daemon $?"`)
	if !strings.Contains(out, "slow 137") || !strings.Contains(out, "daemon 3") || !strings.Contains(readText(t, log), "sleep took too long") {
		t.Errorf("%q, log %q", out, readText(t, log))
	}
}

// A resume that restores the browser card builds no image for it. A repair of
// that card needs one after all, before its box is made.
func TestRepairOfARestoredBrowserCard(t *testing.T) {
	calls := fakeBrowser(t, "")
	quietSecrets(t)
	r := bareRunner(t, newRepo(t), Options{AgentCmd: `grep -o '[^ ]*\.browser' >> page.html; date +%N >> page.html`})
	p := &browserImage{sandboxedLocal: sandboxedLocal{box.Local{Root: t.TempDir()}}}
	r.o.Provider = p
	plan := &Plan{Cards: []Card{
		{ID: "c1", Title: "Page", Owns: []string{"page.html"}, Prompt: "p", Browser: true},
		{ID: "c2", Title: "Api", Owns: []string{"page.html"}, Prompt: "p"},
	}}
	for _, c := range plan.Cards {
		sh(t, r.root, "git", "update-ref", AgentRefPrefix+r.id+"/"+c.ID, r.base)
	}
	cards, err := r.build(context.Background(), plan, r.restoreCards(context.Background(), plan))
	if err != nil || p.calls != 0 {
		t.Fatalf("nothing to build: prepared %d times, %v", p.calls, err)
	}
	fix := func(id string, round int) {
		t.Helper()
		if done := r.runRepairs(context.Background(), plan, cards, map[string][]string{id: {"broken"}}, round, "Repair"); !done[id] {
			t.Fatalf("%s: %+v", id, cards)
		}
	}
	fix("c2", 1)
	if p.calls != 0 || p.made != 1 {
		t.Errorf("a repair without a browser: prepared %d times, %d boxes", p.calls, p.made)
	}
	fix("c1", 2)
	fix("c1", 3)
	if p.calls != 1 || p.made != 3 || p.madeBefore != 1 {
		t.Errorf("prepared %d times, after %d of %d boxes", p.calls, p.madeBefore, p.made)
	}
	if page := sh(t, r.root, "git", "show", cards[0].ref+":page.html"); !cards[0].browser || strings.Count(page, ".browser") != 2 || !strings.Contains(readText(t, calls), "open about:blank") {
		t.Errorf("the repairs had no browser: %q", page)
	}

	// The work of a repair that fails is not kept, and neither is its browser.
	cards[0].browser = false
	r.o.AgentCmd = "exit 1"
	if done := r.runRepairs(context.Background(), plan, cards, map[string][]string{"c1": {"broken"}}, 4, "Repair"); len(done) != 0 || cards[0].browser {
		t.Errorf("a failed repair: %v, browser %v", done, cards[0].browser)
	}
	p.made = 3

	// A stop while the image is built starts no repair.
	r.browserAsked = false
	ctx, cancel := context.WithCancel(context.Background())
	p.stop = cancel
	if done := r.runRepairs(ctx, plan, cards, map[string][]string{"c1": {"broken"}}, 4, "Repair"); len(done) != 0 || p.made != 3 || cards[0].state != stDone {
		t.Errorf("a stop goes on: %v, %d boxes, %s", done, p.made, cards[0].state)
	}
}

// browserImage is a provider that prepares its boxes for a browser.
type browserImage struct {
	sandboxedLocal
	err              error
	calls            int
	made, madeBefore int // boxes, and those from before it was asked
	stop             context.CancelFunc
}

func (b *browserImage) Create(ctx context.Context, name string) (*box.Box, error) {
	b.made++
	return b.sandboxedLocal.Create(ctx, name)
}

func (b *browserImage) PrepareBrowser(context.Context, io.Writer) error {
	b.calls, b.madeBefore = b.calls+1, b.made
	if b.stop != nil {
		b.stop()
	}
	return b.err
}

func TestPrepareBrowserOnlyWhenNeeded(t *testing.T) {
	r := bareRunner(t, newRepo(t), Options{})
	p := &browserImage{}
	r.o.Provider = p
	page, plain := &cardRun{card: Card{Browser: true}}, &cardRun{}
	if err := r.prepareBrowser(context.Background(), []*cardRun{plain, plain}); err != nil || p.calls != 0 {
		t.Errorf("no card needs a browser: %d calls, %v", p.calls, err)
	}
	if err := r.prepareBrowser(context.Background(), []*cardRun{page, plain, page}); err != nil || p.calls != 1 {
		t.Errorf("two cards need one: %d calls, %v", p.calls, err)
	}
	if err := r.prepareBrowser(context.Background(), []*cardRun{page}); err != nil || p.calls != 1 {
		t.Errorf("prepared again: %d calls, %v", p.calls, err)
	}
	// Ctrl-C while the image is built ends the run; it is not "no browser".
	r.browserAsked = false
	ctx, cancel := context.WithCancel(context.Background())
	p.stop, p.err = cancel, errors.New("killed")
	if _, err := r.build(ctx, &Plan{Cards: []Card{{ID: "c1", Browser: true}}}, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a stop goes on: %v", err)
	}
}

func TestBrowserInThePlan(t *testing.T) {
	// A plan of an older version has none of the new fields.
	var old Plan
	path := filepath.Join(t.TempDir(), "plan.json")
	_ = os.WriteFile(path, []byte(`{"task":"t","cards":[{"id":"c1","title":"One","owns":["a.txt"],"prompt":"p"}]}`), 0o600)
	if err := readJSON(path, &old); err != nil || old.Validate(0) != nil || old.Cards[0].Browser {
		t.Fatalf("%v %+v", err, old)
	}
	p, err := parsePlan(`{"cards":[{"id":"c1","title":"Page","owns":["a"],"prompt":"p","browser":true},{"id":"c2","title":"Api","owns":["b"],"prompt":"p"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	r := bareRunner(t, newRepo(t), Options{})
	r.showPlan(p, nil, nil)
	out := r.o.Out.(*bytes.Buffer).String()
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "browser") != strings.Contains(line, "01 Page") {
			t.Errorf("plan line %q", line)
		}
	}
	if !strings.Contains(out, "01 Page") || !strings.Contains(leadPrompt("t", 2, ""), `"browser"`) {
		t.Errorf("plan:\n%s", out)
	}
}
