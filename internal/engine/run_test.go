package engine

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newRepo makes a small repository with one commit, plus a bare origin.
func newRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	origin := filepath.Join(root, "origin.git")
	sh(t, root, "git", "init", "-q", "--bare", origin)
	sh(t, root, "git", "init", "-q", "-b", "main", repo)
	sh(t, repo, "git", "config", "user.name", "Test Person")
	sh(t, repo, "git", "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sh(t, repo, "git", "add", "-A")
	sh(t, repo, "git", "commit", "-q", "-m", "start")
	sh(t, repo, "git", "remote", "add", "origin", origin)
	sh(t, repo, "git", "push", "-q", "origin", "main")
	return repo
}

func testdata(t *testing.T, name string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// quietSecrets clears every credential the box secret scan would find, so the
// fake boxes (which run on this machine and inherit its environment) pass the
// scan wherever the tests run, including a release job that holds tokens such as
// HOMEBREW_TAP_TOKEN.
func quietSecrets(t *testing.T) {
	t.Helper()
	names := []string{"GH_TOKEN", "GITHUB_TOKEN", "AWS_SECRET_ACCESS_KEY"}
	for _, logins := range box.AgentLogins {
		names = append(names, logins...)
	}
	for _, k := range names {
		t.Setenv(k, "")
	}
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if ok && k != "" && len(findSecrets(kv)) > 0 {
			t.Setenv(k, "")
		}
	}
}

func checkJoined(t *testing.T, repo string, res *Result) {
	t.Helper()
	if res.Passed != 3 || res.Total != 3 {
		t.Fatalf("exam: %d of %d passed", res.Passed, res.Total)
	}
	files := sh(t, repo, "git", "ls-tree", "-r", "--name-only", res.Branch)
	for _, want := range []string{"README.md", "greet/hello.txt", "farewell/bye.txt"} {
		if !strings.Contains(files, want) {
			t.Errorf("branch %s is missing %s:\n%s", res.Branch, want, files)
		}
	}
	if strings.Contains(files, "taskwing_exam") {
		t.Errorf("the hidden exam leaked into the branch:\n%s", files)
	}
	log := sh(t, repo, "git", "log", "--format=%an <%ae> %s", res.Branch)
	if strings.Contains(log, "Claude") || !strings.Contains(log, "Test Person <test@example.com>") {
		t.Errorf("unexpected authors:\n%s", log)
	}
}

func TestRunLocal(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	home := t.TempDir()
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Task:     "add a greeting and a farewell",
		Dir:      repo,
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd: "bash " + testdata(t, "agent.sh"),
		Home:     home,
		LeadCmd:  "bash " + testdata(t, "lead.sh"),
		ExamCmd:  "bash " + testdata(t, "exam.sh"),
		Yes:      true,
		NoPR:     true,
		Out:      &out,
		In:       strings.NewReader(""),
	})
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	checkJoined(t, repo, res)
	if !strings.Contains(out.String(), "Plan refused") {
		t.Error("the overlapping first plan was not refused")
	}
	if left, _ := os.ReadDir(filepath.Join(home, "boxes")); len(left) != 0 {
		t.Errorf("%d boxes left behind", len(left))
	}
	if st := sh(t, repo, "git", "status", "--porcelain"); st != "" {
		t.Errorf("the user's working tree changed:\n%s", st)
	}
	if wts := sh(t, repo, "git", "worktree", "list"); strings.Count(wts, "\n") != 0 {
		t.Errorf("worktrees left behind:\n%s", wts)
	}
	if sh(t, repo, "git", "rev-parse", "--abbrev-ref", "HEAD") != "main" {
		t.Error("the user's branch changed")
	}
}

func TestRunBoatWithPR(t *testing.T) {
	quietSecrets(t)
	t.Setenv("MISTRAL_API_KEY", "k") // a login saved in the boat account
	repo := newRepo(t)
	home := t.TempDir()
	state := t.TempDir()
	t.Setenv("PATH", testdata(t, "fakebin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_STATE", state)
	t.Setenv("FAKE_AGENT", testdata(t, "agent.sh"))
	t.Setenv("FAKE_AGENT_STRAY", "1")
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Task:     "add a greeting and a farewell",
		Dir:      repo,
		Provider: &box.Boat{Base: "base1", Poll: 200 * time.Millisecond},
		Home:     home,
		LeadCmd:  "bash " + testdata(t, "lead.sh"),
		ExamCmd:  "bash " + testdata(t, "exam.sh"),
		Out:      &out,
		In:       strings.NewReader("y\n"),
	})
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	checkJoined(t, repo, res)
	if res.PRURL != "https://github.com/example/repo/pull/7" {
		t.Errorf("PR url = %q", res.PRURL)
	}
	if got := sh(t, repo, "git", "ls-remote", "origin", res.Branch); got == "" {
		t.Error("the branch was not pushed")
	}
	body, err := os.ReadFile(filepath.Join(state, "pr-body.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"3 of 3 checks passed", "01 Greeting", "greet/hello.txt says hello", "outside its area: `stray.txt`", "Secret scan: only agent logins found"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("PR body is missing %q:\n%s", want, body)
		}
	}
	for _, banned := range []string{"Claude", "Anthropic", "AI "} {
		if strings.Contains(string(body), banned) {
			t.Errorf("PR body mentions %q", banned)
		}
	}
	if left, _ := os.ReadDir(filepath.Join(state, "boxes")); len(left) != 0 {
		t.Errorf("%d boat boxes left behind", len(left))
	}
}

func TestRunStopsWhenUserSaysNo(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	home := t.TempDir()
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Task:     "add a greeting and a farewell",
		Dir:      repo,
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd: "false",
		Home:     home,
		LeadCmd:  "bash " + testdata(t, "lead.sh"),
		ExamCmd:  "bash " + testdata(t, "exam.sh"),
		NoPR:     true,
		Out:      &out,
		In:       strings.NewReader("n\n"),
	})
	if err != nil || !res.Stopped {
		t.Fatalf("expected a clean stop, got %v %+v\n%s", err, res, out.String())
	}
	if _, err := os.Stat(filepath.Join(res.RunDir, "exam", "exam.patch")); err != nil {
		t.Error("the exam was not saved")
	}
}

func TestRunRefusesDirtyTree(t *testing.T) {
	repo := newRepo(t)
	_ = os.WriteFile(filepath.Join(repo, "README.md"), []byte("changed\n"), 0o644)
	_, err := Run(context.Background(), Options{Task: "x", Dir: repo, Provider: &box.Local{}, Home: t.TempDir(), NoPR: true, Out: &bytes.Buffer{}, In: strings.NewReader("")})
	if err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("expected an uncommitted-changes error, got %v", err)
	}
}

func TestRunRefusesBoxWithGitHubLogin(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	home := t.TempDir()
	state := t.TempDir()
	t.Setenv("PATH", testdata(t, "fakebin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_STATE", state)
	t.Setenv("FAKE_AGENT", testdata(t, "agent.sh"))
	t.Setenv("GH_TOKEN", "ghp_abcdefghijklmnopqrstuvwxyz0123")
	var out bytes.Buffer
	_, err := Run(context.Background(), Options{
		Task:     "add a greeting and a farewell",
		Dir:      repo,
		Provider: &box.Boat{Base: "base1", Poll: 200 * time.Millisecond},
		Home:     home,
		LeadCmd:  "bash " + testdata(t, "lead.sh"),
		ExamCmd:  "bash " + testdata(t, "exam.sh"),
		Yes:      true,
		NoPR:     true,
		Out:      &out,
		In:       strings.NewReader(""),
	})
	if err == nil || !strings.Contains(out.String(), "has GitHub token") {
		t.Fatalf("expected the run to refuse a box with a GitHub token, got %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "ghp_") {
		t.Error("a token value was printed")
	}
	if left, _ := os.ReadDir(filepath.Join(state, "boxes")); len(left) != 0 {
		t.Errorf("%d boxes left behind", len(left))
	}
}

func TestRunFailsFastWhenBoxHasNoClaudeLogin(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	state := t.TempDir()
	t.Setenv("PATH", testdata(t, "fakebin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_STATE", state)
	t.Setenv("FAKE_AGENT", testdata(t, "agent.sh"))
	t.Setenv("FAKE_BOAT_NO_LOGIN", "1")
	var out bytes.Buffer
	start := time.Now()
	_, err := Run(context.Background(), Options{
		Task:     "add a greeting and a farewell",
		Dir:      repo,
		Provider: &box.Boat{Base: "base1", Poll: 200 * time.Millisecond},
		Home:     t.TempDir(),
		LeadCmd:  "bash " + testdata(t, "lead.sh"),
		ExamCmd:  "bash " + testdata(t, "exam.sh"),
		Yes:      true,
		NoPR:     true,
		Out:      &out,
		In:       strings.NewReader(""),
	})
	if err == nil || !strings.Contains(out.String(), "Claude login required") {
		t.Fatalf("expected the pieces to fail with the login error, got %v\n%s", err, out.String())
	}
	if time.Since(start) > 30*time.Second {
		t.Errorf("took %s to notice", time.Since(start))
	}
}

func TestHuntLocal(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	for f, body := range map[string]string{"calc/add.sh": "echo $(($1 - $2))\n", "text/upper.sh": "echo \"$1\"\n"} {
		_ = os.MkdirAll(filepath.Join(repo, filepath.Dir(f)), 0o755)
		_ = os.WriteFile(filepath.Join(repo, f), []byte(body), 0o644)
	}
	sh(t, repo, "git", "add", "-A")
	sh(t, repo, "git", "commit", "-q", "-m", "buggy scripts")
	home := t.TempDir()
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Hunt:     true,
		Dir:      repo,
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd: "bash " + testdata(t, "fixer.sh"),
		Home:     home,
		HuntCmd:  "bash " + testdata(t, "hunter.sh"),
		Yes:      true,
		NoPR:     true,
		Out:      &out,
		In:       strings.NewReader(""),
	})
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 4 || res.Passed != 4 {
		t.Fatalf("exam: %d of %d passed (want 4 of 4: three bugs + regression)", res.Passed, res.Total)
	}
	for _, want := range []string{"add subtracts instead of adding", "add also bad", "upper does not uppercase", "a false alarm (its test passes on today's code)", "readme typo (the hunter dropped it: not a bug)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output is missing %q", want)
		}
	}
	if strings.Contains(out.String(), "touches the same files") {
		t.Errorf("overlapping bug b4 was dropped instead of grouped:\n%s", out.String())
	}
	if got := sh(t, repo, "bash", "-c", "git show "+res.Branch+":calc/add.sh"); !strings.Contains(got, "+") {
		t.Errorf("add.sh not fixed on the branch: %s", got)
	}
	if strings.Contains(sh(t, repo, "git", "ls-tree", "-r", "--name-only", res.Branch), "taskwing_exam") {
		t.Error("the hidden tests leaked into the branch")
	}
	logs, _ := filepath.Glob(filepath.Join(res.RunDir, "logs", "agent-*.log"))
	for _, l := range logs {
		if b, _ := os.ReadFile(l); strings.Contains(string(b), "LEAK") {
			t.Errorf("%s: the fixer saw the hidden test", l)
		}
	}
}

// At the terminal prompt the user can ask for a new plan and add a check of
// their own, the same as a client can over the stream.
func TestRunPromptRedoAndOwnCheck(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	home := t.TempDir()
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Task:     "add a greeting and a farewell",
		Dir:      repo,
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd: "bash " + testdata(t, "agent.sh"),
		Home:     home,
		LeadCmd:  "bash " + testdata(t, "lead.sh"),
		ExamCmd:  "bash " + testdata(t, "exam.sh"),
		NoPR:     true,
		Out:      &out,
		In:       strings.NewReader("r\nThe greeting ends with a newline\ny\n"),
	})
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Asking for a new plan") {
		t.Error("r did not ask for a new plan")
	}
	if res.Total != 4 || res.Passed != 4 {
		t.Errorf("exam: %d of %d passed, want the user's check as the 4th", res.Passed, res.Total)
	}
}

// n (or just Enter) stops before any agent starts; it is not a failed exam.
func TestRunPromptStops(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	home := t.TempDir()
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Task:     "add a greeting and a farewell",
		Dir:      repo,
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd: "bash " + testdata(t, "agent.sh"),
		Home:     home,
		LeadCmd:  "bash " + testdata(t, "lead.sh"),
		ExamCmd:  "bash " + testdata(t, "exam.sh"),
		NoPR:     true,
		Out:      &out,
		In:       strings.NewReader("\n"),
	})
	if err != nil || !res.Stopped || res.Total != 0 {
		t.Fatalf("got %+v, %v\n%s", res, err, out.String())
	}
}

// Concurrent agent bundle fetches on a repository with fetch.writeCommitGraph
// enabled must not race on .git lock files (commit-graph-chain.lock).
func TestConcurrentAgentFetchWithCommitGraph(t *testing.T) {
	repo := newRepo(t)
	sh(t, repo, "git", "config", "fetch.writeCommitGraph", "true")

	const n = 8
	bundles := make([]string, n)
	for i := range n {
		clone := filepath.Join(t.TempDir(), fmt.Sprintf("c%d", i))
		sh(t, repo, "git", "clone", "-q", repo, clone)
		sh(t, clone, "git", "config", "user.name", "Test")
		sh(t, clone, "git", "config", "user.email", "test@example.com")
		if err := os.WriteFile(filepath.Join(clone, fmt.Sprintf("f%d.txt", i)), []byte("ok\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		sh(t, clone, "git", "add", ".")
		sh(t, clone, "git", "commit", "-q", "-m", fmt.Sprintf("card %d", i))
		b := filepath.Join(t.TempDir(), fmt.Sprintf("agent-%02d.bundle", i))
		sh(t, clone, "git", "bundle", "create", "-q", b, "HEAD~1..HEAD")
		bundles[i] = b
	}

	r := &runner{root: repo}
	start := make(chan struct{})
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ref := fmt.Sprintf("%stw-test/c%d", AgentRefPrefix, i)
			_, err := r.gitWrite(context.Background(), "-c", "fetch.writeCommitGraph=false", "-c", "gc.auto=0", "fetch", "-q", bundles[i], "HEAD:"+ref)
			errs <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent fetch failed: %v", err)
		}
	}
	for i := range n {
		ref := fmt.Sprintf("%stw-test/c%d", AgentRefPrefix, i)
		if got := sh(t, repo, "git", "rev-parse", "--verify", ref); got == "" {
			t.Fatalf("ref %s missing after fetch", ref)
		}
	}
}
