//go:build !windows

package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// aKey looks like a credential to the scan.
var aKey = "ghp_" + strings.Repeat("a1B2", 8)

// pageApp is a page whose app is this test binary on a free port. before is
// shell that runs first, in the app's own process.
type pageApp struct {
	addr, url, before string
}

func newPageApp(t *testing.T, before string) pageApp {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return pageApp{addr: l.Addr().String(), url: "http://localhost:" + port, before: before}
}

func (a pageApp) page(t *testing.T, paths ...string) *Page {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := &Page{Start: a.before + "\nTW_TEST_APP=" + a.addr + " exec " + shq(exe)}
	for _, path := range paths {
		p.URLs = append(p.URLs, a.url+path)
	}
	return p
}

// wantStopped fails when the app still answers.
func (a pageApp) wantStopped(t *testing.T) {
	t.Helper()
	if c, err := net.DialTimeout("tcp", a.addr, time.Second); err == nil {
		c.Close()
		t.Error("the app still runs")
	}
}

// writePNG writes a picture of this size and returns its path.
func writePNG(t *testing.T, w, h int) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "p.png")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func pngSize(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, format, err := image.DecodeConfig(f)
	if err != nil || format != "png" {
		t.Fatalf("%s: %s %v", path, format, err)
	}
	return fmt.Sprintf("%dx%d", c.Width, c.Height)
}

// shotsBrowser is a stand-in browser. Every page says "Hello", and its picture
// is 30 by 40, or 50 by 60 once index.html says "fixed". first is shell that
// runs before that; $url is the open page, $width what it was opened at, $load
// how many times it was opened, $to the last argument, and page_text answers
// what the page shows.
func shotsBrowser(t *testing.T, first string) (calls string) {
	t.Helper()
	return fakeBrowser(t, `state="$HOME/open-page"
[ "$1 $2" != "set viewport" ] || echo "$3" > "$state-width"
[ "$1" != open ] || { echo "$2 $(cat "$state-width" 2>/dev/null)" >> "$state"; }
to="${@: -1}"
read -r url width <<<"$(tail -n 1 "$state" 2>/dev/null)"
load=$(cut -d ' ' -f 1 "$state" 2>/dev/null | grep -cxF -- "$url")
page_text() { printf '"%s\\n%s"\n' "$url" "$1"; }
`+first+`
case "$1 $2" in
  "eval "*) page_text Hello ;;
  "screenshot "*)
    if grep -qs fixed "$TW_REPO/index.html"; then cp '`+writePNG(t, 50, 60)+`' "$to"; else cp '`+writePNG(t, 30, 40)+`' "$to"; fi ;;
esac`)
}

// pageCalls is what the browser was asked between its setup and its end.
func pageCalls(t *testing.T, calls string) []string {
	t.Helper()
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(readText(t, calls)), "\n") {
		who, args, _ := strings.Cut(l, "] ")
		if !strings.HasSuffix(strings.Split(who, "|")[0], "-00") || strings.HasPrefix(args, "open about:") || args == "close" {
			continue
		}
		if strings.HasPrefix(args, "eval ") {
			args = "read the page"
		} else if strings.HasPrefix(args, " ") || !regexp.MustCompile("^(set|open|wait|screenshot) ").MatchString(args) {
			continue // the script goes over several lines
		}
		out = append(out, args)
	}
	return out
}

// A take without the rest of a run: the joined work is the repository's own commit.
type take struct {
	*runner
	res  *Result
	out  string // terminal
	err  error
	made *box.Local
}

func takeOnce(t *testing.T, ctx context.Context, page *Page) take {
	t.Helper()
	quietSecrets(t)
	r := bareRunner(t, newRepo(t), Options{})
	r.id = "tw-20261226-120000-cd34"
	var err error
	if r.ev, err = openEvents(r.dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.ev.close)
	sh(t, r.root, "git", "worktree", "add", "-q", "--detach", filepath.Join(r.dir, "join"), "HEAD")
	x := take{runner: r, res: &Result{RunID: r.id, RunDir: r.dir}, made: r.o.Provider.(*box.Local)}
	x.err = r.takeShots(ctx, pagePlan(page), []*cardRun{{card: Card{Browser: true}}}, x.res)
	x.out = r.o.Out.(*bytes.Buffer).String()
	if left, _ := os.ReadDir(x.made.Root); len(left) != 0 {
		t.Errorf("%d boxes left behind", len(left))
	}
	return x
}

func pagePlan(page *Page) *Plan {
	return &Plan{Task: "a page", Page: page, Cards: []Card{{ID: "c1", Title: "Page", Owns: []string{"index.html"}, Prompt: "write it", Browser: true}}}
}

func (x take) sizes() string {
	var out []string
	for _, s := range x.res.Screenshots {
		out = append(out, strings.TrimSuffix(strings.TrimPrefix(s.File, "shots/"), ".png"))
	}
	return strings.Join(out, " ")
}

// wantReason checks why pictures are missing, in every place that says it.
func (x take) wantReason(t *testing.T, want string) {
	t.Helper()
	why := x.res.NoScreenshots
	if x.err != nil || !strings.Contains(why, want) {
		t.Fatalf("err %v, reason %q, want %q", x.err, why, want)
	}
	if got := readEvents(t, x.dir, "shots.unavailable"); len(got) != 1 || got[0]["reason"] != why {
		t.Errorf("events: %v", got)
	}
	if strings.Count(x.out, why) != 1 {
		t.Errorf("terminal:\n%s", x.out)
	}
	if body := prBody(pagePlan(&Page{URLs: []string{"http://localhost:1/"}}), nil, nil, x.res, 0); !strings.Contains(body, code(noMention(why))+".\n") {
		t.Errorf("pull request:\n%s", body)
	}
}

// pageRun is a whole run of one card with a page.
func pageRun(t *testing.T, page *Page, join string, set func(*Options)) (x reviewRun, body string) {
	t.Helper()
	quietSecrets(t)
	repo, home, state := newRepo(t), t.TempDir(), t.TempDir()
	t.Setenv("PATH", testdata(t, "fakebin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_STATE", state)
	plan := filepath.Join(t.TempDir(), "plan.json")
	if err := (&runner{dir: filepath.Dir(plan)}).writePlan(pagePlan(page)); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	o := Options{
		Task: "a page", Dir: repo, Home: home, LeadCmd: "cat " + shq(plan), JoinCmd: join,
		ExamCmd:  script(t, `echo true > taskwing_exam.sh; echo '{"checks":[{"text":"not broken","command":"! grep -q broken index.html"}]}'`),
		AgentCmd: script(t, `say=first; grep -q "TaskWing repair round" <<<"$prompt" && say=${FIX:-fixed}; echo $say > index.html; git add -A; git commit -q -m page`),
		Provider: &box.Local{Root: filepath.Join(home, "boxes")}, MaxRepairs: 1, Yes: true, Out: &out, In: strings.NewReader(""),
	}
	if set != nil {
		set(&o)
	}
	res, err := Run(context.Background(), o)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if left, _ := os.ReadDir(filepath.Join(home, "boxes")); len(left) != 0 {
		t.Errorf("%d boxes left behind", len(left))
	}
	return reviewRun{res: res, out: out.String(), repo: repo, home: home}, readText(t, filepath.Join(state, "pr-body.md"))
}

func (r *runner) writePlan(p *Plan) error {
	r.ui = newUI(&bytes.Buffer{}, nil)
	r.saveJSON("plan.json", p)
	_, err := os.Stat(filepath.Join(r.dir, "plan.json"))
	return err
}

// keepingReviewer answers like reviewer and keeps the pictures each session
// finds: <keep>/1 for the first, <keep>/2 for the second.
func keepingReviewer(t *testing.T, keep, first, second string) string {
	return script(t, fmt.Sprintf(`n=1; out='%s'
if grep -q "Check these review findings again" <<<"$prompt"; then n=2; out='%s'; fi
mkdir %s/$n; cp .taskwing-shots-*/*.png %s/$n/ 2>/dev/null
echo "$out"`, first, second, keep, keep))
}

// The whole way: pictures of the joined page go to the review, the receipt and
// the pull request, and to origin under a ref of their own.
func TestScreenshotsReachThePullRequest(t *testing.T) {
	calls := shotsBrowser(t, "")
	notes, keep := t.TempDir(), t.TempDir()
	app := newPageApp(t, `env > `+notes+`/env; pwd > `+notes+`/pwd; ls index.html .git > /dev/null || exit 1`)
	urls := app.page(t, "/", "/a?x=1|2").URLs
	x, body := pageRun(t, app.page(t, "/", "/a?x=1|2"), keepingReviewer(t, keep, `{"findings":[]}`, ""), func(*Options) {
		// quietSecrets has cleared them; the agents and the app start after this.
		for _, names := range box.AgentLogins {
			for _, name := range names {
				t.Setenv(name, "a-login")
			}
		}
	})
	app.wantStopped(t)

	want := []string{}
	files := []string{"1-phone.png", "1-desktop.png", "2-phone.png", "2-desktop.png"}
	for i, u := range urls {
		want = append(want,
			"set viewport 390 844", "open "+u, "wait --load networkidle", "read the page", "screenshot "+files[2*i], "read the page",
			"set viewport 1280 800", "open "+u, "wait --load networkidle", "read the page", "screenshot "+files[2*i+1], "read the page")
	}
	got := pageCalls(t, calls)
	for i, c := range got {
		if p, ok := strings.CutPrefix(c, "screenshot --full "); ok {
			if strings.Contains(p, "/repo/") {
				t.Errorf("a picture inside the repository: %s", p)
			}
			got[i] = "screenshot " + filepath.Base(p)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	session := "browser[tw-" + x.res.RunID[len(x.res.RunID)-4:] + "-00|]"
	// Else a #/route is not loaded again at the second size.
	if all := readText(t, calls); strings.Count(all, session+" open about:blank\n") != 5 || !strings.Contains(all, session+" set viewport 1280 800\n"+session+" open about:blank\n"+session+" open "+urls[0]+"\n") {
		t.Errorf("not opened anew each time:\n%s", all)
	}
	if all := strings.TrimSpace(readText(t, calls)); !strings.HasSuffix(all, session+" close") {
		t.Errorf("the browser was not closed:\n%s", all)
	}

	env := readText(t, filepath.Join(notes, "env"))
	for _, names := range box.AgentLogins {
		for _, name := range names {
			if strings.Contains("\n"+env, "\n"+name+"=") {
				t.Errorf("the app has the login %s", name)
			}
		}
	}
	if dir := readText(t, filepath.Join(notes, "pwd")); !strings.HasSuffix(dir, "/repo\n") || !strings.Contains(dir, "-page-") {
		t.Errorf("the app started in %s", dir)
	}

	rec := x.receipt(t)
	if len(rec.Screenshots) != 4 || rec.Screenshots[1] != (Screenshot{URL: urls[0], Size: "desktop", File: "shots/1-desktop.png"}) {
		t.Errorf("receipt: %+v", rec.Screenshots)
	}
	for _, s := range rec.Screenshots {
		if pngSize(t, filepath.Join(x.res.RunDir, s.File)) != "30x40" {
			t.Errorf("%s has another size", s.File)
		}
	}
	if !strings.Contains(x.out, "Took 4 screenshots of the page: "+x.res.RunDir+"/shots\n") {
		t.Errorf("terminal:\n%s", x.out)
	}

	// The review session.
	if got := names(t, filepath.Join(keep, "1")); !slices.Equal(got, []string{"1-desktop.png", "1-phone.png", "2-desktop.png", "2-phone.png"}) {
		t.Errorf("the session found %v", got)
	}
	log := x.file(t, "logs/review-1.log")
	for _, want := range []string{"/1-phone.png: " + urls[0] + " (phone)\n", "/2-desktop.png: " + urls[1] + " (desktop)\n", "- .taskwing-shots-", "sideways overflow at phone width", `<meta name="viewport">`} {
		if !strings.Contains(log, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, log)
		}
	}

	// Origin: one commit without a parent that holds the pictures, no branch.
	ref := "refs/taskwing/shots/" + x.res.RunID
	sha, _, _ := strings.Cut(sh(t, x.repo, "git", "ls-remote", "origin", ref), "\t")
	origin := filepath.Join(filepath.Dir(x.repo), "origin.git")
	if got := sh(t, origin, "git", "ls-tree", "-r", "--name-only", ref); got != "1-desktop.png\n1-phone.png\n2-desktop.png\n2-phone.png" {
		t.Errorf("%s holds:\n%s", ref, got)
	}
	if got := sh(t, origin, "git", "log", "--format=%H|%P|%an|%s", ref); got != sha+"||Test Person|Screenshots of run "+x.res.RunID {
		t.Errorf("commit: %s", got)
	}
	if got := sh(t, x.repo, "git", "for-each-ref", "refs/taskwing/shots"); got != "" {
		t.Errorf("a local ref, which doctor would list: %s", got)
	}
	if got := sh(t, x.repo, "git", "log", "--name-only", "--format=", x.res.Branch); strings.Contains(got, ".png") || strings.Contains(got, "shots") {
		t.Errorf("pictures on the run's branch:\n%s", got)
	}

	// The pull request.
	page := body[strings.Index(body, "## Page"):strings.Index(body, "## Pieces")]
	if strings.Index(body, "**Exam: ") > strings.Index(body, "## Page") {
		t.Errorf("the section is out of place:\n%s", body)
	}
	at := "https://github.com/example/repo/blob/" + sha + "/"
	for _, want := range []string{
		"`" + urls[0] + "`\n\n| Phone | Desktop |\n|---|---|\n",
		"`" + urls[1] + "`\n",
		`| <img src="` + at + `1-phone.png?raw=true" width="200" alt="Page 1, phone"> | <img src="` + at + `1-desktop.png?raw=true" width="600" alt="Page 1, desktop"> |`,
		at + "2-phone.png?raw=true", at + "2-desktop.png?raw=true",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the pull request lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, "issing") || strings.Contains(page, "pixels") || !strings.Contains(body, "It also looked at the page.") {
		t.Errorf("pull request:\n%s", body)
	}
}

const blamePage = `{"findings":[{"card":"c1","file":"index.html","problem":"the title is cut off"}]}`

func TestScreenshotsAfterAFixRound(t *testing.T) {
	t.Run("kept", func(t *testing.T) {
		calls, keep := shotsBrowser(t, ""), t.TempDir()
		x, _ := pageRun(t, newPageApp(t, "").page(t, "/"), keepingReviewer(t, keep, blamePage, `{"findings":[]}`), func(o *Options) { o.NoPR = true })
		if x.res.Review.open() != 0 || strings.Count(readText(t, calls), "screenshot --full") != 4 {
			t.Fatalf("%+v\n%s", x.res.Review, x.out)
		}
		first, second := pngSize(t, filepath.Join(keep, "1", "1-phone.png")), pngSize(t, filepath.Join(keep, "2", "1-phone.png"))
		if now := pngSize(t, filepath.Join(x.res.RunDir, "shots", "1-phone.png")); first != "30x40" || second != "50x60" || now != second {
			t.Errorf("first session %s, second %s, kept %s", first, second, now)
		}
		if log := x.file(t, "logs/review-2.log"); !strings.Contains(log, "/1-desktop.png: http://localhost:") || !strings.Contains(log, "as it is now") || strings.Contains(log, "cannot be seen") {
			t.Errorf("second prompt:\n%s", log)
		}
		if sec := x.receipt(t).StageSec; sec["page"] <= 0 {
			t.Errorf("stage_seconds = %v", sec)
		}
	})
	t.Run("thrown away", func(t *testing.T) {
		calls, keep := shotsBrowser(t, ""), t.TempDir()
		t.Setenv("FIX", "broken")
		x, body := pageRun(t, newPageApp(t, "").page(t, "/"), keepingReviewer(t, keep, blamePage, ""), nil)
		if x.res.Review.Note == "" || strings.Count(readText(t, calls), "screenshot --full") != 2 {
			t.Fatalf("%+v\n%s", x.res.Review, x.out)
		}
		if got := pngSize(t, filepath.Join(x.res.RunDir, "shots", "1-phone.png")); got != "30x40" || len(x.receipt(t).Screenshots) != 2 || !strings.Contains(body, "1-phone.png?raw=true") {
			t.Errorf("not the first pictures: %s\n%s", got, body)
		}
	})
	// An old picture beside new code would be a lie.
	t.Run("the new take fails", func(t *testing.T) {
		shotsBrowser(t, "")
		keep := t.TempDir()
		page := newPageApp(t, `if grep -q fixed index.html; then echo "no database"; exit 1; fi`).page(t, "/")
		x, body := pageRun(t, page, keepingReviewer(t, keep, blamePage, `{"findings":[]}`), nil)
		if !strings.Contains(body, "## Page\n\nNo screenshots: `the app ended before it answered at "+page.URLs[0]+": no database`.\n") || strings.Contains(body, "<img") {
			t.Errorf("pull request:\n%s", body)
		}
		// The first session did have them.
		if !strings.Contains(body, "It also looked at the page.") || len(names(t, filepath.Join(keep, "1"))) != 2 {
			t.Errorf("review section:\n%s", body)
		}
		if _, err := os.Stat(filepath.Join(x.res.RunDir, "shots")); err == nil || strings.Contains(x.file(t, "receipt.json"), `"screenshots"`) || !strings.Contains(x.receipt(t).NoScreenshots, "no database") {
			t.Error("the old pictures are still there")
		}
		_, prompt, _ := strings.Cut(x.file(t, "logs/review-2.log"), "--- prompt\n")
		if got := names(t, filepath.Join(keep, "2")); len(got) != 0 || strings.Contains(prompt, ".taskwing-shots-") || !strings.Contains(prompt, "cannot be seen now. List a finding about how it looks") {
			t.Errorf("the second session does not know that it cannot see the page: %v\n%s", got, prompt)
		}
	})
}

// A key that only a wide screen shows: the phone picture, taken before anybody
// knew, goes nowhere either.
func TestScreenshotsOfAWideKeyStayHere(t *testing.T) {
	shotsBrowser(t, `if [[ "$1" = eval && $width = 1280 ]]; then page_text "key: `+aKey+`"; exit; fi`)
	keep := t.TempDir()
	page := newPageApp(t, "").page(t, "/")
	x, body := pageRun(t, page, keepingReviewer(t, keep, `{"findings":[]}`, ""), nil)
	if !strings.Contains(body, "No screenshots: `"+page.URLs[0]+": the page shows something that looks like a credential`.\n") || strings.Contains(body, "<img") || strings.Contains(body, "It also looked at the page.") {
		t.Errorf("pull request:\n%s", body)
	}
	if got := sh(t, x.repo, "git", "ls-remote", "origin", "refs/taskwing/shots/*"); got != "" {
		t.Errorf("pushed: %s", got)
	}
	if got := append(names(t, filepath.Join(keep, "1")), names(t, filepath.Join(x.res.RunDir, "shots"))...); len(got) != 0 || len(x.receipt(t).Screenshots) != 0 {
		t.Errorf("pictures are left: %v", got)
	}
	if strings.Contains(x.out+body+x.file(t, "events.jsonl"), aKey) {
		t.Error("the key was repeated")
	}
}

func TestScreenshotsWithoutReviewOrPullRequest(t *testing.T) {
	shotsBrowser(t, "")
	x, body := pageRun(t, newPageApp(t, "").page(t, "/"), "false", func(o *Options) { o.NoPR, o.NoReview = true, true })
	if len(x.receipt(t).Screenshots) != 2 || pngSize(t, filepath.Join(x.res.RunDir, "shots", "1-desktop.png")) != "30x40" {
		t.Errorf("receipt: %s", x.file(t, "receipt.json"))
	}
	if got := sh(t, x.repo, "git", "ls-remote", "origin", "refs/taskwing/*"); got != "" || body != "" {
		t.Errorf("--no-pr pushed %s", got)
	}
}

// Whatever goes wrong with a page, the run goes on, says why once and leaves
// neither the app nor the browser on this machine.
func TestScreenshotsThatCannotBeTaken(t *testing.T) {
	was := appTimeout
	t.Cleanup(func() { appTimeout = was })
	marker := filepath.Join(t.TempDir(), "started")
	big := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(big, make([]byte, shotMax+1), 0o600); err != nil {
		t.Fatal(err)
	}
	photo, _ := os.Create(filepath.Join(t.TempDir(), "photo"))
	if err := jpeg.Encode(photo, image.NewGray(image.Rect(0, 0, 9, 9)), nil); err != nil {
		t.Fatal(err)
	}
	photo.Close()
	picture := func(path string) string {
		return `if [ "$1" = screenshot ] && [[ "$to" == *1-phone.png ]]; then cp '` + path + `' "$to"; exit; fi`
	}
	for name, tc := range map[string]struct {
		before, browser string // shell of the app and of the browser
		taken, reason   string
	}{
		"app ends":          {before: `printf 'starting\nno \033[31mdatabase\033[0m\n'; exit 3`, reason: "the app ended before it answered at http://localhost:"},
		"its last lines":    {before: `for i in $(seq 90); do echo "line $i"; done; exit 3`, reason: "line 89 line 90"},
		"app never answers": {before: `echo "still building"; sleep 60`, reason: "still building"},
		"app prints a key":  {before: `echo "token ` + aKey + ` refused"; exit 1`, reason: "looks like a credential"},
		"key in colours":    {before: `printf 'token ` + aKey[:9] + `\033[1m` + aKey[9:] + ` refused\n'; exit 1`, reason: "looks like a credential"},
		"browser broken":    {browser: `[ "$1" != open ] || { echo "no display"; exit 1; }`, reason: "no browser: it did not start: no display"},
		"page with a key":   {browser: `if [[ "$1" = eval && "$url" == */one ]]; then page_text "key: ` + aKey + `"; exit; fi`, taken: "2-phone 2-desktop", reason: "/one: the page shows something that looks like a credential"},
		"key when wide":     {browser: `if [[ "$1" = eval && $width = 1280 && "$url" == */one ]]; then page_text "key: ` + aKey + `"; exit; fi`, taken: "2-phone 2-desktop", reason: "/one: the page shows something that looks like a credential"},
		"key at 2nd load":   {browser: `if [[ "$1" = eval && $load = 2 && "$url" == */two ]]; then page_text "key: ` + aKey + `"; exit; fi`, taken: "1-phone 1-desktop", reason: "/two: the page shows something that looks like a credential"},
		"unreadable wide":   {browser: `if [[ "$1" = eval && $width = 1280 && "$url" == */one ]]; then echo "secret plan"; exit 1; fi`, taken: "2-phone 2-desktop", reason: "/one: the text of the page could not be read"},
		"endless when wide": {browser: `if [[ "$1" = eval && $width = 1280 && "$url" == */one ]]; then head -c 1048577 /dev/zero | tr '\0' x; exit; fi`, taken: "2-phone 2-desktop", reason: "/one: the output is too long"},
		"unreadable text":   {browser: `if [[ "$1" = eval && "$url" == */one ]]; then echo "secret plan"; exit 1; fi`, taken: "2-phone 2-desktop", reason: "/one: the text of the page could not be read"},
		"endless text":      {browser: `if [[ "$1" = eval && "$url" == */two ]]; then head -c 1048577 /dev/zero | tr '\0' x; exit; fi`, taken: "1-phone 1-desktop", reason: "/two: the output is too long"},
		"key comes late":    {browser: `if [[ "$1" = eval && "$url" == */one ]] && [ -e "$TW_REPO.shots/1-phone.png" ]; then page_text "key: ` + aKey + `"; exit; fi`, taken: "2-phone 2-desktop", reason: "/one: the page shows something that looks like a credential"},
		"page goes away":    {browser: `if [[ "$1" = eval && "$url" == */one ]]; then url=http://localhost:1/login; fi`, taken: "2-phone 2-desktop", reason: "/one: the page sent the browser to another address"},
		"page not there":    {browser: `if [[ "$1" = open && "$url" == */one ]]; then echo "ERR_REFUSED"; exit 1; fi`, taken: "2-phone 2-desktop", reason: "/one (phone): the page did not open: ERR_REFUSED"},
		"no desktop page":   {browser: `if [[ "$1" = open && $width = 1280 ]]; then echo "ERR_REFUSED"; exit 1; fi`, taken: "1-phone", reason: "/one (desktop): the page did not open: ERR_REFUSED"},
		"no picture":        {browser: `if [[ "$1" = screenshot && "$to" == *1-desktop.png ]]; then echo "out of memory"; exit 1; fi`, taken: "1-phone", reason: "/one (desktop): the browser took no picture: out of memory"},
		"not a PNG":         {browser: picture(photo.Name()), taken: "1-desktop", reason: "/one (phone): the picture is not a PNG"},
		"too many bytes":    {browser: picture(big), taken: "1-desktop", reason: "/one (phone): the picture is too large"},
		"symlink":           {browser: `if [[ "$1" = screenshot && "$to" == *1-phone.png ]]; then ln -s '` + writePNG(t, 5, 5) + `' "$to"; exit; fi`, taken: "1-desktop", reason: "the picture is not a plain file"},
		"password in a log": {before: `echo "dial postgres://app:hunter2@db:5432/shop: refused"; exit 1`, reason: "looks like a credential"},
		"other kind of key": {browser: `if [[ "$1" = eval && "$url" == */one ]]; then page_text "AKIAABCDEFGHIJKLMNOP"; exit; fi`, taken: "2-phone 2-desktop", reason: "/one: the page shows something that looks like a credential"},
		"end of a key":      {before: `echo "-----BEGIN PRIVATE KEY-----"; seq 28; echo "-----END PRIVATE KEY-----"; exit 1`, reason: "looks like a credential"},
		"no curl":           {before: "touch " + marker, reason: "curl is missing"},
		"port in use":       {before: "touch " + marker, reason: "the port is in use"},
	} {
		t.Run(name, func(t *testing.T) {
			appTimeout = was
			calls := shotsBrowser(t, tc.browser)
			app := newPageApp(t, tc.before)
			page := app.page(t, "/one")
			if strings.Contains(tc.taken+tc.reason, "2") || strings.Contains(tc.reason, "/two") {
				page = app.page(t, "/one", "/two")
			}
			switch name {
			case "app never answers":
				appTimeout = time.Second
			case "no curl":
				if err := os.WriteFile(filepath.Join(filepath.Dir(calls), "bin", "curl"), []byte("#!/bin/sh\nexit 127\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			case "port in use":
				other := newPageApp(t, "")
				for other.addr == app.addr { // the system may give a free port twice
					other = newPageApp(t, "")
				}
				l, err := net.Listen("tcp", other.addr) // it takes the connection and says nothing
				if err != nil {
					t.Fatal(err)
				}
				defer l.Close()
				page.URLs = append(page.URLs, other.url+"/")
			}
			x := takeOnce(t, context.Background(), page)
			x.wantReason(t, tc.reason)
			if got := x.sizes(); got != tc.taken {
				t.Errorf("taken: %q, want %q", got, tc.taken)
			}
			x.res.shotsURL = "https://github.com/example/repo/blob/abc/"
			if s, missing := pageSection(pagePlan(page), x.res), len(page.URLs)*len(shotSizes)-len(x.res.Screenshots); tc.taken != "" && strings.Count(s, " no picture |") != missing {
				t.Errorf("%d pictures are missing:\n%s", missing, s)
			}
			said := x.out + readText(t, filepath.Join(x.dir, "events.jsonl")) + prBody(pagePlan(page), nil, nil, x.res, 0)
			for _, leak := range []string{aKey[:9], aKey[9:], "secret plan", "hunter2", "AKIA", "\x1b"} {
				if strings.Contains(said, leak) {
					t.Errorf("%q was repeated:\n%s", leak, said)
				}
			}
			var files []string
			if len(x.res.Screenshots) > 0 {
				files = names(t, filepath.Join(x.dir, "shots"))
			}
			if len(files) != len(x.res.Screenshots) {
				t.Errorf("files: %v", files)
			}
			if strings.Contains(tc.browser, `"$1" = eval`) && name != "key comes late" { // not even in the sandbox
				n := map[bool]string{true: "1", false: "2"}[strings.HasPrefix(tc.reason, "/one")]
				if strings.Contains(readText(t, calls), "/"+n+"-desktop.png") {
					t.Errorf("a picture was taken after its text failed the check:\n%s", readText(t, calls))
				}
			}
			app.wantStopped(t)
			if _, err := os.Stat(marker); err == nil {
				t.Error("the start command ran")
			}
			if all := strings.TrimSpace(readText(t, calls)); !strings.HasSuffix(all, "] close") {
				t.Errorf("the browser was not closed:\n%s", all)
			}
		})
	}
}

// What a box sends as a picture is not trusted: nothing of it reaches the disk
// before it was decoded here.
func TestKeepShot(t *testing.T) {
	r := &runner{dir: t.TempDir()}
	read := func(path string) []byte { return []byte(readText(t, path)) }
	good := read(writePNG(t, 5, 6))
	var deep bytes.Buffer
	if err := png.Encode(&deep, image.NewRGBA64(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		enc, why string
	}{
		"too wide":     {base64.StdEncoding.EncodeToString(read(writePNG(t, shotWidth+1, 1))), "too large: 4001 by 1 pixels"},
		"too high":     {base64.StdEncoding.EncodeToString(read(writePNG(t, 1, shotHeight+1))), "too large: 1 by 30001 pixels"},
		"too many":     {base64.StdEncoding.EncodeToString(read(writePNG(t, 1400, 29000))), "too large: 1400 by 29000 pixels"},
		"16 bits":      {base64.StdEncoding.EncodeToString(deep.Bytes()), "16 bits per colour"},
		"cut off":      {base64.StdEncoding.EncodeToString(good[:len(good)-20]), "damaged PNG"},
		"no base64":    {"<html>", "came back damaged"},
		"nothing":      {"", "not a PNG"},
		"a byte over":  {base64.StdEncoding.EncodeToString(make([]byte, shotMax+1)), "over 8 MB"},
		"only a claim": {base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\n<script>")), "not a PNG"},
	} {
		if _, err := r.keepShot(tc.enc, "shots/1-phone.png"); err == nil || !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if left := names(t, r.dir); len(left) != 0 {
		t.Errorf("saved all the same: %v", left)
	}
	// What a PNG carries behind its pixels stays behind.
	if cropped, err := r.keepShot(base64.StdEncoding.EncodeToString(append(good, "hidden words"...)), "shots/1-phone.png"); err != nil || cropped {
		t.Fatalf("%v %v", cropped, err)
	}
	kept := filepath.Join(r.dir, "shots", "1-phone.png")
	st, err := os.Stat(kept)
	if err != nil || st.Mode().Perm() != filePerm || pngSize(t, kept) != "5x6" || strings.Contains(readText(t, kept), "hidden") {
		t.Errorf("%v %v", st, err)
	}
}

// Of a page that is too large for one picture, the part in the window is kept,
// and only after the page was checked again.
func TestScreenshotsOfAHugePage(t *testing.T) {
	shotsBrowser(t, `if [ "$1 $2" = "screenshot --full" ]; then echo "too much"; exit 1; fi`)
	if x := takeOnce(t, context.Background(), newPageApp(t, "").page(t, "/")); x.sizes() != "1-phone 1-desktop" || !x.res.Screenshots[1].cropped {
		t.Errorf("the browser cannot take the whole page: %+v", x.res)
	}
	huge := `if [ "$1 $2" = "screenshot --full" ]; then cp '` + writePNG(t, 1, shotHeight+1) + `' "$to"; exit; fi`
	calls := shotsBrowser(t, huge)
	x := takeOnce(t, context.Background(), newPageApp(t, "").page(t, "/"))
	if x.sizes() != "1-phone 1-desktop" || x.res.NoScreenshots != "" || !x.res.Screenshots[0].cropped || pngSize(t, filepath.Join(x.dir, "shots", "1-phone.png")) != "30x40" {
		t.Fatalf("%+v\n%s", x.res, x.out)
	}
	if got := pageCalls(t, calls); len(got) != 14 || !strings.HasPrefix(got[5], "screenshot /") || got[6] != "read the page" {
		t.Errorf("calls:\n%s", strings.Join(got, "\n"))
	}

	shotsBrowser(t, huge+`
if [ "$1" = eval ] && [ -e "$TW_REPO.shots/1-phone.png" ]; then page_text "key: `+aKey+`"; exit; fi`)
	x = takeOnce(t, context.Background(), newPageApp(t, "").page(t, "/"))
	x.wantReason(t, "looks like a credential")
	if left := names(t, filepath.Join(x.dir, "shots")); len(left) != 0 {
		t.Errorf("pictures are left: %v", left)
	}
}

// A page can take seconds to answer, each time.
func TestScreenshotsOfASlowApp(t *testing.T) {
	calls := shotsBrowser(t, "")
	curl := filepath.Join(filepath.Dir(calls), "bin", "curl")
	fake := "#!/usr/bin/env bash\ncase \"$*\" in *'--max-time 3 '*) exit 7 ;; *'--max-time 25 '*) printf 200 ;; *) printf 000; exit 28 ;; esac\n"
	if err := os.WriteFile(curl, []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	if x := takeOnce(t, context.Background(), newPageApp(t, "").page(t, "/")); x.sizes() != "1-phone 1-desktop" {
		t.Errorf("%+v\n%s", x.res, x.out)
	}
}

// Without a browser on this machine no sandbox is made and prepared for one.
func TestNoSandboxWithoutALocalBrowser(t *testing.T) {
	notInstalled(t, shotsBrowser(t, ""))
	r := bareRunner(t, newRepo(t), Options{})
	res := &Result{}
	if err := r.takeShots(context.Background(), pagePlan(newPageApp(t, "").page(t, "/")), []*cardRun{{card: Card{Browser: true}}}, res); err != nil {
		t.Fatal(err)
	}
	if out := r.o.Out.(*bytes.Buffer).String(); res.NoScreenshots != "no browser: agent-browser is not installed on this machine" || strings.Contains(out, "Starting a clean sandbox") {
		t.Errorf("%+v\n%s", res, out)
	}
}

// A browser that TaskWing installed itself is not on the PATH, and is closed all the same.
func TestScreenshotsCloseAnInstalledBrowser(t *testing.T) {
	calls := shotsBrowser(t, "")
	notInstalled(t, calls)
	r := bareRunner(t, newRepo(t), Options{})
	r.o.Provider = &sandboxedLocal{box.Local{Root: t.TempDir()}}
	b, err := r.o.Provider.Create(context.Background(), "page")
	if err != nil {
		t.Fatal(err)
	}
	if why := r.startBrowser(context.Background(), b, 0); why != "" {
		t.Fatal(why)
	}
	before := strings.Count(readText(t, calls), "] close")
	r.closeBrowser(b, 0)
	if got := strings.Count(readText(t, calls), "] close"); got != before+1 {
		t.Errorf("closed %d times:\n%s", got-before, readText(t, calls))
	}
}

// A long page is cut, and both readers know that the cut is no bug.
func TestScreenshotsAreCropped(t *testing.T) {
	shotsBrowser(t, `if [[ "$1" = screenshot && "$to" == *phone.png ]]; then cp '`+writePNG(t, 7, shotTop+1)+`' "$to"; exit; fi`)
	page := newPageApp(t, "").page(t, "/")
	x := takeOnce(t, context.Background(), page)
	if x.sizes() != "1-phone 1-desktop" || x.res.NoScreenshots != "" || pngSize(t, filepath.Join(x.dir, "shots", "1-phone.png")) != "7x2400" {
		t.Fatalf("%+v", x.res)
	}
	x.res.shotsURL = "https://github.com/example/repo/blob/abc/"
	if s := pageSection(pagePlan(page), x.res); strings.Count(s, "Only a part of the page is shown") != 1 || !strings.Contains(s, `alt="Page 1, phone"><br>Only`) {
		t.Errorf("pull request:\n%s", s)
	}
	if p := reviewPrompt(&Plan{}, "", nil, false, x.res.Screenshots...); !strings.Contains(p, "(phone, cropped)\n") || !strings.Contains(p, "(desktop)\n") {
		t.Errorf("prompt:\n%s", p)
	}
}

// Some pages never have a quiet network. They get their pictures all the same.
func TestScreenshotsOfABusyPage(t *testing.T) {
	shotsBrowser(t, `[ "$1" != wait ] || { echo "timed out"; exit 1; }`)
	x := takeOnce(t, context.Background(), newPageApp(t, "").page(t, "/"))
	if x.err != nil || x.sizes() != "1-phone 1-desktop" || x.res.NoScreenshots != "" {
		t.Errorf("%v %+v\n%s", x.err, x.res, x.out)
	}
}

// The limit and a stop end a take in the middle. Neither may leave the app or
// the browser behind; only the stop ends the run.
func TestScreenshotsAreCutOff(t *testing.T) {
	was := shotsTimeout
	t.Cleanup(func() { shotsTimeout = was })
	marker := filepath.Join(t.TempDir(), "taking")
	hang := `if [ "$1" = screenshot ]; then touch ` + marker + `; sleep 60; fi`

	calls := shotsBrowser(t, hang)
	app := newPageApp(t, "")
	shotsTimeout = 10 * time.Second
	x := takeOnce(t, context.Background(), app.page(t, "/"))
	x.wantReason(t, "it took longer than 8 minutes")
	app.wantStopped(t)
	shotsTimeout = was
	if err := os.Remove(marker); err != nil {
		t.Fatal("the limit came before the picture")
	}

	calls2 := shotsBrowser(t, hang)
	app = newPageApp(t, "")
	x = takeOnce(t, stopWhen(t, marker), app.page(t, "/"))
	if !errors.Is(x.err, context.Canceled) || len(readEvents(t, x.dir, "shots.unavailable")) != 0 {
		t.Errorf("err = %v\n%s", x.err, x.out)
	}
	app.wantStopped(t)
	for _, c := range []string{calls, calls2} {
		if all := strings.TrimSpace(readText(t, c)); !strings.HasSuffix(all, "] close") {
			t.Errorf("the browser was not closed:\n%s", all)
		}
	}
}

// An app that ignores TERM is killed, and so is what it started.
func TestStopApp(t *testing.T) {
	r := bareRunner(t, newRepo(t), Options{})
	b, err := r.o.Provider.Create(context.Background(), "app")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(b.RepoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(t.TempDir(), "child")
	pid, err := r.startApp(context.Background(), b, &Page{Start: `trap '' TERM; (trap '' TERM; while :; do sleep 0.1; done) & echo $! > ` + child + `; wait`, URLs: []string{newPageApp(t, "").url}})
	if err != nil {
		t.Fatal(err)
	}
	alive := func(pid string) bool {
		stat, _, _ := run(t, r.dir, "ps", "-o", "stat=", "-p", pid)
		return stat != "" && !strings.HasPrefix(strings.TrimSpace(stat), "Z")
	}
	for i := 0; readText(t, child) == "" && i < 50; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	kid := strings.TrimSpace(readText(t, child))
	if kid == "" || !alive(kid) || !alive(fmt.Sprint(pid)) {
		t.Fatalf("the app did not outlive its start: %d, child %q", pid, kid)
	}
	r.stopApp(b, pid)
	time.Sleep(100 * time.Millisecond)
	if alive(kid) || alive(fmt.Sprint(pid)) {
		t.Error("the app still runs")
	}
}

// Pictures that cannot be uploaded cost neither the pull request nor the
// user's name or token.
func TestScreenshotsThatCannotBeUploaded(t *testing.T) {
	for name, set := range map[string]func(t *testing.T, r *runner){
		"gh repo view fails": func(t *testing.T, r *runner) {
			t.Setenv("FAKE_GH_NO_REPO", "no access with token hunter2")
		},
		"the push fails": func(t *testing.T, r *runner) {
			hook := "#!/bin/sh\ncase $1 in refs/taskwing/*) echo refused hunter2 >&2; exit 1;; esac\n"
			if err := os.WriteFile(filepath.Join(filepath.Dir(r.root), "origin.git", "hooks", "update"), []byte(hook), 0o755); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			state := t.TempDir()
			t.Setenv("PATH", testdata(t, "fakebin")+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("FAKE_STATE", state)
			r := bareRunner(t, newRepo(t), Options{})
			r.meta.Branch = "main"
			sh(t, r.root, "git", "branch", "taskwing/tw-test")
			if err := os.Mkdir(filepath.Join(r.dir, "shots"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(writePNG(t, 3, 3), filepath.Join(r.dir, "shots", "1-phone.png")); err != nil {
				t.Fatal(err)
			}
			res := &Result{RunID: r.id, Branch: "taskwing/tw-test", NoScreenshots: "too slow", Screenshots: []Screenshot{{URL: "http://localhost:1/", Size: "phone", File: "shots/1-phone.png"}}}
			set(t, r)
			url, err := r.openPR(context.Background(), pagePlan(&Page{URLs: []string{"http://localhost:1/"}}), nil, nil, res, &Receipt{})
			if err != nil || url == "" {
				t.Fatalf("no pull request: %v", err)
			}
			body, out := readText(t, filepath.Join(state, "pr-body.md")), r.o.Out.(*bytes.Buffer).String()
			if !strings.Contains(body, "could not be uploaded") || !strings.Contains(body, "Some screenshots are missing: `too slow`.\n") || strings.Contains(body, "<img") {
				t.Errorf("pull request:\n%s", body)
			}
			if strings.Contains(body, r.dir) || strings.Contains(body, "hunter2") {
				t.Errorf("the pull request holds the folder or the error:\n%s", body)
			}
			if !strings.Contains(out, "hunter2") || !strings.Contains(out, filepath.Join(r.dir, "shots")) {
				t.Errorf("terminal:\n%s", out)
			}
			ctx, stop := context.WithCancel(context.Background())
			stop()
			if err := r.uploadShots(ctx, res); !errors.Is(err, context.Canceled) {
				t.Errorf("a stop goes on: %v", err)
			}
		})
	}
}

// A resumed run replaces its earlier pictures, also when gh does not know the
// host in origin's address, and an address with a quote in it is refused.
func TestUploadShotsAgain(t *testing.T) {
	t.Setenv("PATH", testdata(t, "fakebin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	r := bareRunner(t, newRepo(t), Options{})
	if err := os.Mkdir(filepath.Join(r.dir, "shots"), 0o700); err != nil {
		t.Fatal(err)
	}
	res := &Result{Screenshots: []Screenshot{{File: "shots/1-phone.png"}}}
	var urls []string
	for size := 1; size <= 2; size++ {
		if err := os.Rename(writePNG(t, size, size), filepath.Join(r.dir, "shots", "1-phone.png")); err != nil {
			t.Fatal(err)
		}
		if err := r.uploadShots(context.Background(), res); err != nil || res.shotsURL == "" {
			t.Fatalf("%v\n%s", err, r.o.Out)
		}
		sha, _, _ := strings.Cut(sh(t, r.root, "git", "ls-remote", "origin", AgentRefPrefix+"shots/"+r.id), "\t")
		if !strings.HasSuffix(res.shotsURL, "/blob/"+sha+"/") {
			t.Errorf("origin has %s, the pull request %s", sha, res.shotsURL)
		}
		urls = append(urls, res.shotsURL)
	}
	if urls[0] == urls[1] {
		t.Error("the pictures were not replaced")
	}

	// Without pictures this time, the earlier ones go. Only a resumed run has any.
	ref := AgentRefPrefix + "shots/" + r.id
	for _, step := range []struct {
		resume string
		left   bool
	}{{"", true}, {r.id, false}, {r.id, false}} {
		r.o.Resume = step.resume
		if err := r.uploadShots(context.Background(), &Result{NoScreenshots: "too slow"}); err != nil {
			t.Fatal(err)
		}
		if got := sh(t, r.root, "git", "ls-remote", "origin", ref); (got != "") != step.left {
			t.Errorf("resume %q: origin has %q", step.resume, got)
		}
	}
	if out := r.o.Out.(*bytes.Buffer).String(); strings.Contains(out, "Older screenshots") {
		t.Errorf("terminal:\n%s", out)
	}
	sh(t, r.root, "git", "remote", "set-url", "--push", "origin", filepath.Join(t.TempDir(), "hunter2.git"))
	if err := r.uploadShots(context.Background(), &Result{}); err != nil || strings.Contains(r.o.Out.(*bytes.Buffer).String(), "Older") {
		t.Errorf("a run without a page: %v\n%s", err, r.o.Out)
	}
	if err := r.uploadShots(context.Background(), &Result{NoScreenshots: "too slow"}); err != nil || strings.Contains(r.o.Out.(*bytes.Buffer).String(), "hunter2") || !strings.Contains(r.o.Out.(*bytes.Buffer).String(), "git push origin --delete "+ref+"\n") {
		t.Errorf("%v\n%s", err, r.o.Out)
	}

	// The pictures go where a push goes, which can be another address.
	sh(t, r.root, "git", "remote", "set-url", "--push", "origin", "git@work:me/pushed.git")
	t.Setenv("FAKE_GH_URL", "https://github.com/me/pushed")
	t.Setenv("FAKE_GH_NO_HOST", "1")
	if got, err := r.repoURL(context.Background()); err != nil || got != "https://github.com/me/pushed" {
		t.Errorf("push address: %q, %v", got, err)
	}
	sh(t, r.root, "git", "config", "--unset", "remote.origin.pushurl")
	t.Setenv("FAKE_GH_URL", "")
	for origin, want := range map[string]string{"git@work:Example/repo.git": "https://github.com/example/repo", "git@work:me/fork.git": ""} {
		sh(t, r.root, "git", "remote", "set-url", "origin", origin)
		if got, err := r.repoURL(context.Background()); got != want || (err == nil) != (want != "") {
			t.Errorf("%s: %q, %v", origin, got, err)
		}
	}
	t.Setenv("FAKE_GH_NO_HOST", "")
	t.Setenv("FAKE_GH_URL", `https://github.com/a/b" onerror="x`)
	if got, err := r.repoURL(context.Background()); err == nil {
		t.Errorf("let through: %s", got)
	}
}

// After a resume that restored every card nobody has asked the provider for a
// browser yet. The sandbox for the pictures needs one all the same.
func TestScreenshotsAfterAResume(t *testing.T) {
	shotsBrowser(t, "")
	quietSecrets(t)
	r := bareRunner(t, newRepo(t), Options{})
	p := &browserImage{sandboxedLocal: sandboxedLocal{box.Local{Root: t.TempDir()}}}
	r.o.Provider = p
	plan := pagePlan(newPageApp(t, "").page(t, "/"))
	sh(t, r.root, "git", "update-ref", AgentRefPrefix+r.id+"/c1", r.base)
	cards, err := r.build(context.Background(), plan, r.restoreCards(context.Background(), plan))
	if err != nil || p.calls != 0 {
		t.Fatalf("prepared %d times, %v", p.calls, err)
	}
	if err := r.join(context.Background(), plan, cards, "taskwing/tw-test"); err != nil {
		t.Fatal(err)
	}
	res := &Result{}
	if err := r.takeShots(context.Background(), plan, cards, res); err != nil || len(res.Screenshots) != 2 {
		t.Errorf("%v, %+v", err, res)
	}
	if p.calls != 1 || p.made != 1 || p.madeBefore != 0 {
		t.Errorf("prepared %d times, after %d of %d boxes", p.calls, p.madeBefore, p.made)
	}

	// No image with a browser: that is the reason, and no sandbox is made for it.
	r.browserAsked, p.err = false, errors.New("docker build failed: "+aKey)
	if err := r.takeShots(context.Background(), plan, cards, res); err != nil || len(res.Screenshots) != 0 || res.NoScreenshots != "no browser: the output held something that looks like a credential" || p.made != 1 {
		t.Errorf("%v, %+v, %d boxes", err, res, p.made)
	}
}

func TestReviewPromptsWithoutScreenshots(t *testing.T) {
	for _, p := range []string{reviewPrompt(&Plan{}, "", nil, false), recheckPrompt(&Plan{}, nil, "", nil, false)} {
		if strings.Contains(strings.ToLower(p), "screenshot") || strings.Contains(p, "image") {
			t.Errorf("a prompt without pictures speaks of them:\n%s", p)
		}
	}
	if s := reviewSection(&Review{}); strings.Contains(s, "looked at the page") {
		t.Errorf("section:\n%s", s)
	}
	if s := reviewSection(&Review{looked: true}); !strings.Contains(s, "after the exam. It also looked at the page.\n\nNothing found.") {
		t.Errorf("section:\n%s", s)
	}
	// A picture that is gone costs only the pictures.
	r, wt := &runner{dir: t.TempDir()}, t.TempDir()
	shot := []Screenshot{{File: "shots/1-phone.png"}}
	if got := r.lendShots(wt, shot); got != nil || len(names(t, wt)) != 0 {
		t.Errorf("lent %v, left %v", got, names(t, wt))
	}
	// The folder has a new name each time: an agent could have committed a
	// symlink with a name it knows.
	if err := os.Mkdir(filepath.Join(r.dir, "shots"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(writePNG(t, 1, 1), filepath.Join(r.dir, "shots", "1-phone.png")); err != nil {
		t.Fatal(err)
	}
	if a, b := r.lendShots(wt, shot), r.lendShots(wt, shot); len(a) != 1 || len(b) != 1 || a[0].File == b[0].File {
		t.Errorf("lent %v and %v", a, b)
	}
}

func TestSiteOf(t *testing.T) {
	for addr, same := range map[string]bool{
		"http://localhost:80/a": true, "http://127.0.0.1/": true, "http://localhost:0080/#x": true,
		"http://localhost:8080/": false, "https://localhost/": false, "http://localhost.evil.com/": false, "about:blank": false, "": false,
	} {
		if got := siteOf(addr) == siteOf("http://localhost/"); got != same {
			t.Errorf("%q: %v", addr, got)
		}
	}
}

func TestReason(t *testing.T) {
	t.Setenv("HOME", "/home/jane")
	long := "first " + strings.Repeat("x", 2000) + " last"
	if got := reason(long); len([]rune(got)) > reasonMax+3 || !strings.HasPrefix(got, "first ") || !strings.HasSuffix(got, " last") {
		t.Errorf("long: %q", got)
	}
	for raw, want := range map[string]string{
		"no such file: /home/jane/app/x.js.\n":          "no such file: ~/app/x.js",
		strings.Repeat("y", reasonMax/2-5) + " " + aKey: "the output held something that looks like a credential", // a cut would halve it
		"env:\n\x1b[1mGH_TOKEN=abc\x1b[0m\nstopping":    "the output held something that looks like a credential",
		// These tell nothing.
		"redis://:***@cache:6379 at http://localhost:3000/@me": "redis://:***@cache:6379 at http://localhost:3000/@me",
	} {
		if got := reason(raw); got != want {
			t.Errorf("reason(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestPublicSecret(t *testing.T) {
	x := strings.Repeat("a1B2", 8)
	for _, s := range []string{
		"postgres://app:hunter2@db:5432/shop", "redis://:hunter2@cache", "https://me:pw@example.com/", "sk_" + "live_" + x, "rk_" + "test_" + x, "whsec_" + x,
		"xox" + "b-123456789012-abc", "glpat-" + x, "AKIA" + "ABCDEFGHIJKLMNOP", "-----BEGIN PRIVATE KEY-----", "-----BEGIN OPENSSH PRIVATE KEY-----", "-----END RSA PRIVATE KEY-----",
		"postgres://app:ab/cd@db/x", "postgres://app:123456@db", "postgres://app:3kings@db", "xapp" + "-1-A012345-123456789", "https://hooks.slack.com/services/T0/B0/" + x,
		"aws_secret_access_key = " + x, `"AWS_SECRET_ACCESS_KEY": "` + x + `"`,
	} {
		if !hasSecret("at " + s + " now") {
			t.Errorf("let through: %s", s)
		}
	}
	for _, s := range []string{
		`{"app":"http://localhost:3000","owner":"me@example.com"}`, "on http://localhost:3000?email=me@example.com", "on http://localhost:3000,admin@example.com", "postgres://<user>:<password>@host/db",
		"http://localhost:3000/@me", "mail me@example.com at 10:30", "postgres://app:***@db", "https://example.com:8080/a?b=c:d@e", "pk_" + "live_" + x, "-----BEGIN PUBLIC KEY-----", "a disk_test_name",
	} {
		if hasSecret(s) {
			t.Errorf("refused: %s", s)
		}
	}
}

func TestPageInThePlan(t *testing.T) {
	valid := func(start string, urls ...string) error {
		return pagePlan(&Page{Start: start, URLs: urls}).Validate(0)
	}
	for _, u := range []string{"http://localhost:3000", "http://localhost:3000/", "http://127.0.0.1:1/a/b?x=1&y=(2)#/route", "http://localhost:65535/é"} {
		if err := valid("npm start", u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	for _, u := range []string{
		"", "localhost:3000", "https://localhost:3000/", "file:///etc/passwd", "javascript:alert(1)", "http:localhost:3000",
		"http://localhost/", "http://localhost:/", "http://localhost:0/", "http://localhost:65536/", "http://localhost:x/",
		"http://localhost:3000@evil.com/", "http://me@localhost:3000/", "http://evil.com:3000/", "http://localhost.evil.com:3000/", "http://LOCALHOST:3000/",
		"http://0.0.0.0:3000/", "http://[::1]:3000/", "http://[localhost]:3000/", "http://127.0.0.2:3000/",
		"http://localhost:3000/'", `http://localhost:3000/"`, "http://localhost:3000/`id`", `http://localhost:3000/\`, "http://localhost:3000/a b",
		"http://localhost:3000/\t", "http://localhost:3000/\n", "http://localhost:3000/\u00a0", "http://localhost:3000/\u2028", "http://localhost:3000/\x00", "http://localhost:3000/\x7f", "http://localhost:3000/\u0085",
	} {
		if valid("npm start", u) == nil {
			t.Errorf("%q was let through", u)
		}
	}
	u := "http://localhost:3000/"
	if valid("", u) == nil || valid(" \n", u) == nil || valid("npm start") == nil || valid("npm start", u, u, u, u) == nil {
		t.Error("an empty start, or not 1 to 3 urls, was let through")
	}
	if err := valid("npm start", u, u, u); err != nil {
		t.Error(err)
	}

	// Without a browser card the page does not count, not even its shape.
	const card = `{"cards":[{"id":"c1","title":"Page","owns":["a"],"prompt":"p"%s}]%s}`
	for _, page := range []string{"", `,"page":null`, `,"page":{"start":"","urls":["https://evil.com"]}`, `,"page":"none"`} {
		p, err := parsePlan(fmt.Sprintf(card, "", page))
		if err != nil || p.Validate(0) != nil || p.page() != nil || pageSection(p, &Result{}) != "" {
			t.Errorf("%s: %v %+v", page, err, p)
		}
	}
	if _, err := parsePlan(fmt.Sprintf(card, `,"browser":true`, `,"page":"none"`)); err == nil {
		t.Error("a page that is no object was let through")
	}
	p, err := parsePlan(fmt.Sprintf(card, `,"browser":true`, ""))
	if err != nil || p.Validate(0) != nil || pageSection(p, &Result{}) != "" {
		t.Errorf("an old plan: %v %+v", err, p)
	}

	// The plan screen, and what the lead is told.
	r := bareRunner(t, newRepo(t), Options{})
	r.showPlan(p, nil, nil)
	out := r.o.Out.(*bytes.Buffer)
	if strings.Contains(out.String(), "page:") {
		t.Errorf("a page line without a page:\n%s", out)
	}
	p.Page = &Page{Start: "npm ci &&\n\x1b[2Jnpm start", URLs: []string{u, u + "two"}}
	r.showPlan(p, nil, nil)
	if !strings.Contains(out.String(), "page: npm ci && npm start · http://localhost:3000/ http://localhost:3000/two\n") || !strings.Contains(out.String(), "puts screenshots of it into the pull request") {
		t.Errorf("plan:\n%s", out)
	}
	for _, want := range []string{`"page"`, `"start"`, `"urls"`, `"page": {"start": `} {
		if !strings.Contains(leadPrompt("t", 2, ""), want) {
			t.Errorf("the lead is not told of %s", want)
		}
	}
	// A client that approves for the user is told too.
	var sent map[string]any
	s := newStream("r", func(ev map[string]any) { sent = ev })
	if s.planReady(p, nil); sent["page"] != p.Page {
		t.Errorf("plan.ready: %v", sent)
	}
	if s.planReady(&Plan{Page: p.Page}, nil); sent["page"] != nil {
		t.Errorf("plan.ready without a browser card: %v", sent)
	}
	res := &Result{NoScreenshots: reason("<b>it</b> broke.")}
	if s := pageSection(p, res); s != "## Page\n\nNo screenshots: `<b>it</b> broke`.\n\n" {
		t.Errorf("section: %q", s)
	}
}
