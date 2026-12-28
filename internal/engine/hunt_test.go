package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

func TestHuntInsideTreeRefusesEscapes(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "pkg")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "ok"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"pkg/x_test.go", "pkg", "../x", "a/../../x", "/etc/x", ""} {
		if p, err := insideTree(root, rel); err == nil {
			t.Errorf("insideTree(%q) = %q, want an error", rel, p)
		}
	}
	for _, rel := range []string{"ok/x_test.go", "new/dir/x_test.go"} {
		if p, err := insideTree(root, rel); err != nil || p != filepath.Join(root, rel) {
			t.Errorf("insideTree(%q) = %q, %v", rel, p, err)
		}
	}
}

func TestHuntOwnsAnyHiddenTest(t *testing.T) {
	tests := map[string]bool{"billing/taskwing_exam_b1_test.go": true}
	if got := ownsAny(Card{Owns: []string{"Billing/**"}}, tests); got == "" {
		t.Error("a folder pattern covering the hidden test was allowed")
	}
	if got := ownsAny(Card{Owns: []string{"billing/retry.go"}}, tests); got != "" {
		t.Errorf("an exact file was refused: %s", got)
	}
}

func TestHuntPromptAllowsOverlapAndListsRegression(t *testing.T) {
	p := huntPrompt("billing", 4)
	if strings.Contains(p, "Two bugs must not share files") {
		t.Error("huntPrompt still forbids bugs from sharing files")
	}
	for _, want := range []string{
		"share files",
		"taskwing_exam",
		`"regression": [`,
		`["go test ./...", "cd web && npm test"]`,
	} {
		if !strings.Contains(p, want) {
			t.Errorf("huntPrompt missing %q", want)
		}
	}
}

func TestGroupBugsMergesOverlapping(t *testing.T) {
	proven := []bug{
		{
			ID:      "b1",
			Title:   "add subtracts",
			Where:   "calc/add.go:10",
			Why:     "add(2, 3) returns -1",
			Owns:    []string{"calc/add.go", "calc/add_b1_fix_test.go"},
			Command: "go test -run TestExamB1 ./calc",
			proven:  true,
		},
		{
			ID:      "b2",
			Title:   "upper leaves lowercase",
			Where:   "text/upper.go:5",
			Why:     "upper(\"hi\") returns \"hi\"",
			Owns:    []string{"text/upper.go", "text/upper_b2_fix_test.go"},
			Command: "go test -run TestExamB2 ./text",
			proven:  true,
		},
		{
			ID:      "b3",
			Title:   "add overflows on zero",
			Where:   "calc/add.go:10",
			Why:     "add(0, 5) returns -5",
			Owns:    []string{"calc/add.go", "calc/add_b3_fix_test.go"},
			Command: "go test -run TestExamB3 ./calc",
			proven:  true,
		},
	}

	cards := groupBugs(proven)
	if len(cards) != 2 {
		t.Fatalf("got %d cards, want 2: %+v", len(cards), cards)
	}

	// Card 0 merges b1 and b3.
	c0 := cards[0]
	if c0.ID != "b1" {
		t.Errorf("card 0 ID = %q, want b1", c0.ID)
	}
	wantOwns := []string{"calc/add.go", "calc/add_b1_fix_test.go", "calc/add_b3_fix_test.go"}
	if !slices.Equal(c0.Owns, wantOwns) {
		t.Errorf("card 0 Owns = %v, want %v", c0.Owns, wantOwns)
	}
	if !strings.Contains(c0.Title, "add subtracts") || !strings.Contains(c0.Title, "add overflows on zero") {
		t.Errorf("card 0 Title = %q, want both bug titles", c0.Title)
	}
	// Identical Where entries are deduplicated.
	if c0.Where != "calc/add.go:10" {
		t.Errorf("card 0 Where = %q, want deduplicated %q", c0.Where, "calc/add.go:10")
	}
	if !strings.Contains(c0.Why, "add(2, 3) returns -1") || !strings.Contains(c0.Why, "add(0, 5) returns -5") {
		t.Errorf("card 0 Why = %q, want both bug whys", c0.Why)
	}
	for _, want := range []string{
		"Bug 1 of 2. Fix this bug: add subtracts",
		"Bug 2 of 2. Fix this bug: add overflows on zero",
		"calc/add.go:10",
		"add(2, 3) returns -1",
		"add(0, 5) returns -5",
		"root cause",
		"existing tests passing",
		"A hidden test",
	} {
		if !strings.Contains(c0.Prompt, want) {
			t.Errorf("card 0 Prompt missing %q:\n%s", want, c0.Prompt)
		}
	}

	// Card 1 is b2 unchanged.
	c1 := cards[1]
	if c1.ID != "b2" || c1.Title != "upper leaves lowercase" || c1.Prompt != fixPrompt(proven[1]) {
		t.Errorf("card 1 unexpected: %+v", c1)
	}

	plan := &Plan{Task: "Fix bugs", Cards: cards}
	if err := plan.Validate(4); err != nil {
		t.Fatalf("merged plan failed Validate: %v", err)
	}
}

func TestGroupBugsTransitiveOverlap(t *testing.T) {
	proven := []bug{
		{ID: "b1", Title: "bug A", Where: "a.go:1", Why: "a broken", Owns: []string{"a.go"}, proven: true},
		{ID: "b2", Title: "bug B", Where: "b.go:2", Why: "b broken", Owns: []string{"b.go"}, proven: true},
		{ID: "b3", Title: "bug C", Where: "a.go:9", Why: "a and b disagree", Owns: []string{"a.go", "b.go"}, proven: true},
	}

	cards := groupBugs(proven)
	if len(cards) != 1 {
		t.Fatalf("got %d cards, want 1 merged card: %+v", len(cards), cards)
	}
	c := cards[0]
	if c.ID != "b1" {
		t.Errorf("ID = %q, want b1", c.ID)
	}
	wantOwns := []string{"a.go", "b.go"}
	if !slices.Equal(c.Owns, wantOwns) {
		t.Errorf("Owns = %v, want %v", c.Owns, wantOwns)
	}
	for _, want := range []string{"bug A", "bug B", "bug C"} {
		if !strings.Contains(c.Title, want) {
			t.Errorf("Title %q missing %q", c.Title, want)
		}
		if !strings.Contains(c.Prompt, want) {
			t.Errorf("Prompt missing %q:\n%s", want, c.Prompt)
		}
	}
	if c.Where != "a.go:1; b.go:2; a.go:9" {
		t.Errorf("Where = %q, want %q", c.Where, "a.go:1; b.go:2; a.go:9")
	}
	if c.Why != "a broken; b broken; a and b disagree" {
		t.Errorf("Why = %q, want %q", c.Why, "a broken; b broken; a and b disagree")
	}
	plan := &Plan{Task: "Fix bugs", Cards: cards}
	if err := plan.Validate(4); err != nil {
		t.Fatalf("transitive merged plan failed Validate: %v", err)
	}
}

func TestGroupBugsNonOverlappingStaySeparate(t *testing.T) {
	if got := groupBugs(nil); len(got) != 0 {
		t.Fatalf("groupBugs(nil) = %v, want empty", got)
	}
	proven := []bug{
		{ID: "b1", Title: "bug one", Where: "a/a.go:1", Why: "one", Owns: []string{"a/a.go"}, proven: true},
		{ID: "b2", Title: "bug two", Where: "b/b.go:2", Why: "two", Owns: []string{"b/b.go"}, proven: true},
		{ID: "b3", Title: "bug three", Where: "c/c.go:3", Why: "three", Owns: []string{"c/c.go"}, proven: true},
	}
	cards := groupBugs(proven)
	if len(cards) != 3 {
		t.Fatalf("got %d cards, want 3", len(cards))
	}
	for i, c := range cards {
		if c.ID != proven[i].ID || c.Prompt != fixPrompt(proven[i]) {
			t.Errorf("card %d = %+v, want single-bug card for %s", i, c, proven[i].ID)
		}
	}
	if err := (&Plan{Task: "Fix bugs", Cards: cards}).Validate(4); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
}

func TestRegressionIsAListOrOneCommand(t *testing.T) {
	for in, want := range map[string][]string{
		`["go test ./...", "cd web && npm test"]`: {"go test ./...", "cd web && npm test"},
		`"go test ./..."`:                         {"go test ./..."},
		`null`:                                    nil,
	} {
		var got commandList
		if err := json.Unmarshal([]byte(in), &got); err != nil || len(regressionChecks(got)) != len(want) {
			t.Errorf("%s: got %q, %v, want %q", in, got, err, want)
		}
	}
	var l commandList
	if err := json.Unmarshal([]byte(`7`), &l); err == nil {
		t.Errorf("a number is no command: %q", l)
	}
}

func TestRegressionChecksNamingAndExisting(t *testing.T) {
	if got := regressionChecks(nil); len(got) != 0 {
		t.Fatalf("regressionChecks(nil) = %+v, want empty", got)
	}

	single := regressionChecks([]string{"cd web && npm test"})
	if len(single) != 1 {
		t.Fatalf("single len = %d, want 1", len(single))
	}
	if single[0].Text != "All existing tests still pass" || !single[0].Existing || single[0].Command != "cd web && npm test" {
		t.Errorf("single check = %+v", single[0])
	}

	multi := regressionChecks([]string{"go test ./...", " ", "cd web && npm test"})
	want := []string{"All existing tests still pass (1 of 2: go test ./...)", "All existing tests still pass (2 of 2: cd web && npm test)"}
	if len(multi) != 2 || multi[0].Text != want[0] || multi[1].Text != want[1] || !multi[0].Existing || !multi[1].Existing {
		t.Errorf("checks %+v, want %q", multi, want)
	}
}

func TestHuntMaxCardsCapsBugs(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	_ = os.MkdirAll(filepath.Join(repo, "calc"), 0o755)
	_ = os.WriteFile(filepath.Join(repo, "calc/add.sh"), []byte("echo $(($1 - $2))\n"), 0o644)
	sh(t, repo, "git", "add", "-A")
	sh(t, repo, "git", "commit", "-q", "-m", "buggy add")

	home := t.TempDir()
	hunter := script(t, `
echo '[ "$(bash calc/add.sh 2 3)" = 5 ]' > taskwing_exam_b1.sh
echo '[ "$(bash calc/add.sh 0 5)" = 5 ]' > taskwing_exam_b2.sh
echo '[ "$(bash calc/add.sh 1 1)" = 2 ]' > taskwing_exam_b3.sh
cat <<'JSON'
{"bugs": [
  {"id": "b1", "title": "bug one", "where": "calc/add.sh:1", "why": "2+3", "owns": ["calc/add.sh"], "test": "taskwing_exam_b1.sh", "command": "bash taskwing_exam_b1.sh"},
  {"id": "b2", "title": "bug two", "where": "calc/add.sh:1", "why": "0+5", "owns": ["calc/add.sh"], "test": "taskwing_exam_b2.sh", "command": "bash taskwing_exam_b2.sh"},
  {"id": "b3", "title": "bug three", "where": "calc/add.sh:1", "why": "1+1", "owns": ["calc/add.sh"], "test": "taskwing_exam_b3.sh", "command": "bash taskwing_exam_b3.sh"}
 ],
 "regression": []}
JSON`)
	fixer := script(t, `
echo 'echo $(($1 + $2))' > calc/add.sh
git add -A && git commit -q -m "fix add"
echo "PROOF: fixed calc/add.sh"`)

	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Hunt:     true,
		MaxCards: 2,
		Dir:      repo,
		Home:     home,
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		HuntCmd:  hunter,
		AgentCmd: fixer,
		Yes:      true,
		NoPR:     true,
		NoReview: true,
		Out:      &out,
		In:       strings.NewReader(""),
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if res.Total != 2 || res.Passed != 2 {
		t.Fatalf("exam: %d of %d passed, want 2 of 2 (capped by MaxCards)\n%s", res.Passed, res.Total, out.String())
	}
	var checks []Check
	if err := readJSON(filepath.Join(res.RunDir, "exam", "checks.json"), &checks); err != nil {
		t.Fatal(err)
	}
	if len(checks) != 2 {
		t.Fatalf("got %d checks, want 2: %+v", len(checks), checks)
	}
	if strings.Contains(out.String(), "bug three") {
		t.Errorf("third bug was not capped by MaxCards:\n%s", out.String())
	}
}

func TestHuntEndToEndOverlappingAndMultiRegression(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	files := map[string]string{
		"calc/add.sh":   "echo $(($1 - $2))\n",
		"calc/sub.sh":   "echo $(($1 + $2))\n",
		"text/upper.sh": "echo \"$1\"\n",
		"web/ok.sh":     "exit 0\n",
		"api/tests/ok":  "ok\n",
	}
	for f, body := range files {
		_ = os.MkdirAll(filepath.Join(repo, filepath.Dir(f)), 0o755)
		_ = os.WriteFile(filepath.Join(repo, f), []byte(body), 0o644)
	}
	sh(t, repo, "git", "add", "-A")
	sh(t, repo, "git", "commit", "-q", "-m", "initial repo")

	home := t.TempDir()
	// b1 owns calc/add.sh, b2 owns calc/sub.sh, b3 owns both calc/add.sh and calc/sub.sh
	// (transitive overlap -> 1 card), b4 owns text/upper.sh (separate card).
	// b1 and b3 intentionally share one exam script file to exercise keep deduplication.
	hunter := script(t, `
cat <<'EOF' > taskwing_exam_calc.sh
if [ "$1" = "add" ]; then
  [ "$(bash calc/add.sh 2 3)" = 5 ]
else
  [ "$(bash calc/add.sh 10 5)" = 15 ] && [ "$(bash calc/sub.sh 10 5)" = 5 ]
fi
EOF
echo '[ "$(bash calc/sub.sh 9 4)" = 5 ]' > taskwing_exam_sub.sh
echo '[ "$(bash text/upper.sh hi)" = HI ]' > taskwing_exam_upper.sh
cat <<'JSON'
{"bugs": [
  {"id": "b1", "title": "add subtracts", "where": "calc/add.sh:1", "why": "2+3 gives -1", "owns": ["calc/add.sh"], "test": "taskwing_exam_calc.sh", "command": "bash taskwing_exam_calc.sh add"},
  {"id": "b2", "title": "sub adds", "where": "calc/sub.sh:1", "why": "9-4 gives 13", "owns": ["calc/sub.sh"], "test": "taskwing_exam_sub.sh", "command": "bash taskwing_exam_sub.sh"},
  {"id": "b3", "title": "add and sub disagree", "where": "calc/add.sh:1", "why": "10+5 and 10-5 are swapped", "owns": ["calc/add.sh", "calc/sub.sh"], "test": "taskwing_exam_calc.sh", "command": "bash taskwing_exam_calc.sh both"},
  {"id": "b4", "title": "upper does nothing", "where": "text/upper.sh:1", "why": "hi stays hi", "owns": ["text/upper.sh"], "test": "taskwing_exam_upper.sh", "command": "bash taskwing_exam_upper.sh"}
 ],
 "regression": ["test -f README.md", "cd web && bash ok.sh", "test -d api/tests"]}
JSON`)

	fixer := script(t, `
if grep -q "taskwing_exam_" <<<"$prompt"; then
  echo "LEAK: hidden test in prompt" >&2
  exit 1
fi
if grep -q "add subtracts" <<<"$prompt"; then
  grep -q "sub adds" <<<"$prompt" || { echo "missing b2 in grouped prompt" >&2; exit 1; }
  grep -q "add and sub disagree" <<<"$prompt" || { echo "missing b3 in grouped prompt" >&2; exit 1; }
  echo 'echo $(($1 + $2))' > calc/add.sh
  echo 'echo $(($1 - $2))' > calc/sub.sh
  git add -A && git commit -q -m "fix calc"
  echo "PROOF: fixed calc"
else
  echo 'echo "$1" | tr a-z A-Z' > text/upper.sh
  git add -A && git commit -q -m "fix upper"
  echo "PROOF: fixed upper"
fi`)

	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Hunt:     true,
		MaxCards: 4,
		Dir:      repo,
		Home:     home,
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		HuntCmd:  hunter,
		AgentCmd: fixer,
		Yes:      true,
		NoPR:     true,
		NoReview: true,
		Out:      &out,
		In:       strings.NewReader(""),
	})
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 7 || res.Passed != 7 {
		t.Fatalf("exam: %d of %d passed (want 7 of 7: 4 bugs + 3 regression suites)", res.Passed, res.Total)
	}

	var plan Plan
	if err := readJSON(filepath.Join(res.RunDir, "plan.json"), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Cards) != 2 {
		t.Fatalf("got %d cards in plan.json, want 2: %+v", len(plan.Cards), plan.Cards)
	}
	if plan.Cards[0].ID != "b1" || !slices.Equal(plan.Cards[0].Owns, []string{"calc/add.sh", "calc/sub.sh"}) {
		t.Errorf("card 0 = %+v", plan.Cards[0])
	}
	if plan.Cards[1].ID != "b4" || !slices.Equal(plan.Cards[1].Owns, []string{"text/upper.sh"}) {
		t.Errorf("card 1 = %+v", plan.Cards[1])
	}

	var checks []Check
	if err := readJSON(filepath.Join(res.RunDir, "exam", "checks.json"), &checks); err != nil {
		t.Fatal(err)
	}
	if len(checks) != 7 {
		t.Fatalf("got %d checks, want 7", len(checks))
	}
	for i := range checks {
		wantID := "k" + string(rune('1'+i))
		if checks[i].ID != wantID {
			t.Errorf("check[%d].ID = %q, want %q", i, checks[i].ID, wantID)
		}
		wantExisting := i >= 4
		if checks[i].Existing != wantExisting {
			t.Errorf("check[%d] (%q) Existing = %v, want %v", i, checks[i].Text, checks[i].Existing, wantExisting)
		}
	}
	wantRegTexts := []string{
		"All existing tests still pass (1 of 3: test -f README.md)",
		"All existing tests still pass (2 of 3: cd web && bash ok.sh)",
		"All existing tests still pass (3 of 3: test -d api/tests)",
	}
	for i, want := range wantRegTexts {
		if got := checks[4+i].Text; got != want {
			t.Errorf("regression check %d Text = %q, want %q", i, got, want)
		}
	}

	// Verify hunt.ready event logs accurate proven bug count (4), not card count (2).
	evBytes, err := os.ReadFile(filepath.Join(res.RunDir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	foundReady := false
	for _, line := range strings.Split(strings.TrimSpace(string(evBytes)), "\n") {
		if !strings.Contains(line, `"hunt.ready"`) {
			continue
		}
		foundReady = true
		var ev struct {
			Proven int `json:"proven"`
			Cards  int `json:"cards"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("bad event json: %v", err)
		}
		if ev.Proven != 4 {
			t.Errorf("hunt.ready proven = %d, want 4 (line: %s)", ev.Proven, line)
		}
		if ev.Cards != 2 {
			t.Errorf("hunt.ready cards = %d, want 2 (line: %s)", ev.Cards, line)
		}
	}
	if !foundReady {
		t.Errorf("events.jsonl missing hunt.ready event")
	}
}

// A test the hunter made executable and runs as ./script must still run when
// the hunt puts it back to check the bug fails on today's code.
func TestHuntKeepsExecutableTests(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	sh(t, repo, "git", "config", "core.fileMode", "false") // git then ignores the bit
	_ = os.MkdirAll(filepath.Join(repo, "calc"), 0o755)
	_ = os.WriteFile(filepath.Join(repo, "calc/add.sh"), []byte("echo $(($1 - $2))\n"), 0o644)
	sh(t, repo, "git", "add", "-A")
	sh(t, repo, "git", "commit", "-q", "-m", "buggy add")
	home := t.TempDir()
	hunter := script(t, `printf '#!/usr/bin/env bash\n[ "$(bash calc/add.sh 2 3)" = 5 ]\n' > taskwing_exam_b1.sh
chmod 755 taskwing_exam_b1.sh
echo '{"bugs":[{"id":"b1","title":"add subtracts instead of adding","where":"calc/add.sh:1","why":"2+3 is -1","owns":["calc/**"],"test":"taskwing_exam_b1.sh","command":"./taskwing_exam_b1.sh"}],"regression":"test -f README.md"}'`)
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Hunt: true, Dir: repo, Home: home, HuntCmd: hunter,
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd: "bash " + testdata(t, "fixer.sh"),
		Yes:      true, NoPR: true, Out: &out, In: strings.NewReader(""),
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "could not be run") || res.Stopped {
		t.Fatalf("the executable test was thrown away:\n%s", out.String())
	}
	if res.Total != 2 || res.Passed != 2 {
		t.Fatalf("exam: %d of %d passed (want 2 of 2)\n%s", res.Passed, res.Total, out.String())
	}
}

func TestWriteTestFileKeepsExecuteBits(t *testing.T) {
	dir := t.TempDir()
	for mode, want := range map[os.FileMode]os.FileMode{0o755: 0o700, 0o644: 0o600, 0o711: 0o700, 0: 0o600} {
		p := filepath.Join(dir, "t.sh")
		_ = os.Remove(p)
		if err := writeTestFile(p, []byte("true\n"), mode); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("mode %o written as %o, want %o", mode, got, want)
		}
	}
}

func TestHuntTreesAndWordings(t *testing.T) {
	// Default single-hunter path: 1 tree.
	single := huntTrees(Options{Agent: "claude", HuntVariations: 0})
	if len(single) != 1 || single[0].Wording != 1 || single[0].Execution != 1 {
		t.Fatalf("single trees = %+v, want 1 tree", single)
	}

	// Multi-route + multi-wording matrix with duplicate slots incrementing Execution.
	rt, err := ParseRoutes("2xclaude:opus,1xcodex:o3")
	if err != nil {
		t.Fatal(err)
	}
	trees := huntTrees(Options{Router: rt, HuntVariations: 2})
	if len(trees) != 6 {
		t.Fatalf("got %d trees, want 6: %+v", len(trees), trees)
	}
	wantNames := []string{
		"tree/claude:opus/w1/e1",
		"tree/claude:opus/w1/e2",
		"tree/codex:o3/w1/e1",
		"tree/claude:opus/w2/e1",
		"tree/claude:opus/w2/e2",
		"tree/codex:o3/w2/e1",
	}
	for i, want := range wantNames {
		if trees[i].Name != want {
			t.Errorf("tree[%d].Name = %q, want %q", i, trees[i].Name, want)
		}
	}

	// Wording 1 matches huntPrompt exactly; wording 2 and 3 differ.
	w1 := huntPromptWording("billing", 4, 1)
	w2 := huntPromptWording("billing", 4, 2)
	w3 := huntPromptWording("billing", 4, 3)
	if w1 != huntPrompt("billing", 4) {
		t.Error("wording 1 diverged from huntPrompt")
	}
	if w2 == w1 || w3 == w1 || w2 == w3 {
		t.Error("wordings 1, 2, 3 should be distinct")
	}

	// huntCmdForTree adapts claude model and exports env vars.
	cmd := huntCmdForTree(`claude -p --output-format text --model sonnet`, trees[0])
	if !strings.Contains(cmd, "TW_HUNT_MODEL='claude:opus'") || !strings.Contains(cmd, "--model 'opus'") {
		t.Errorf("unexpected claude huntCmdForTree: %s", cmd)
	}
	codexCmd := huntCmdForTree(`claude -p --output-format text`, trees[2])
	if !strings.Contains(codexCmd, "codex exec") || !strings.Contains(codexCmd, "--model 'o3'") {
		t.Errorf("unexpected codex huntCmdForTree: %s", codexCmd)
	}
}

func TestHuntGroupingProblemsAndRepair(t *testing.T) {
	answers := []huntAnswer{
		{
			Tree: huntTree{Route: Route{Agent: "claude", Model: "opus"}, Wording: 1, Execution: 1, Name: "tree/claude:opus/w1/e1"},
			Bugs: []bug{
				{Title: "add subtracts", Why: "2+3 gives -1"},
				{Title: "ignored suspect", dropped: "hunter dropped"},
			},
		},
		{
			Tree:    huntTree{Route: Route{Agent: "codex", Model: "o3"}, Wording: 1, Execution: 1, Name: "tree/codex:o3/w1/e1"},
			Failure: "timed out",
			Bugs:    []bug{{Title: "from failed tree"}},
		},
		{
			Tree: huntTree{Route: Route{Agent: "codex", Model: "o3"}, Wording: 2, Execution: 1, Name: "tree/codex:o3/w2/e1"},
			Bugs: []bug{
				{Title: "add uses minus", Why: "addition subtracts instead of adding"},
				{Title: "rare edge bug", Why: "empty input panics"},
			},
		},
	}

	findings := findingsOf(answers)
	if len(findings) != 3 {
		t.Fatalf("findingsOf len = %d, want 3: %+v", len(findings), findings)
	}
	for i, wantID := range []string{"f1", "f2", "f3"} {
		if findings[i].ID != wantID {
			t.Errorf("finding[%d].ID = %q, want %q", i, findings[i].ID, wantID)
		}
	}

	messy := huntGrouping{Groups: []huntGroup{
		{Title: "Add broken", Members: []string{"f1", "f99", "f2"}},
		{Title: "Duplicate group", Members: []string{"f2"}},
		{Title: "Empty group", Members: nil},
		{Title: "Only invented", Members: []string{"f404"}},
	}}
	probs := groupingProblems(messy, findings)
	if len(probs) != 5 {
		t.Fatalf("got %d problems, want 5: %v", len(probs), probs)
	}

	repaired, repairs := repairGrouping(messy, findings)
	if len(repairs) == 0 {
		t.Fatal("expected repair log sentences")
	}
	if after := groupingProblems(repaired, findings); len(after) != 0 {
		t.Fatalf("repaired grouping still has problems: %v", after)
	}
	if len(repaired.Groups) != 2 {
		t.Fatalf("repaired groups = %+v, want 2 groups", repaired.Groups)
	}
	if !slices.Equal(repaired.Groups[0].Members, []string{"f1", "f2"}) {
		t.Errorf("group 0 members = %v, want [f1 f2]", repaired.Groups[0].Members)
	}
	if !slices.Equal(repaired.Groups[1].Members, []string{"f3"}) || repaired.Groups[1].Title != "rare edge bug" {
		t.Errorf("group 1 = %+v, want singleton for f3", repaired.Groups[1])
	}
}

func TestHuntMergeFindingsCountsAndRare(t *testing.T) {
	t1 := huntTree{Route: Route{Agent: "claude", Model: "opus"}, Wording: 1, Execution: 1, Name: "tree/claude:opus/w1/e1"}
	t2 := huntTree{Route: Route{Agent: "codex", Model: "o3"}, Wording: 1, Execution: 1, Name: "tree/codex:o3/w1/e1"}
	t3 := huntTree{Route: Route{Agent: "claude", Model: "opus"}, Wording: 2, Execution: 1, Name: "tree/claude:opus/w2/e1"}
	t4 := huntTree{Route: Route{Agent: "codex", Model: "o3"}, Wording: 2, Execution: 1, Name: "tree/codex:o3/w2/e1"}

	answers := []huntAnswer{
		{Tree: t1, Bugs: []bug{
			{Title: "common bug", Why: "short", Test: "taskwing_exam_1.sh"},
			{Title: "common bug again in same tree", Why: "still same tree", Test: "taskwing_exam_1.sh"},
		}},
		{Tree: t2, Bugs: []bug{{Title: "common bug", Why: "longest detailed explanation of common bug", Test: "taskwing_exam_1.sh"}}},
		{Tree: t3, Bugs: []bug{
			{Title: "common bug", Why: "med", Test: "taskwing_exam_1.sh"},
			{Title: "one-model bug", Why: "only claude found this", Test: "taskwing_exam_2.sh"},
		}},
		{Tree: t4, Bugs: nil},
	}
	findings := findingsOf(answers)
	grouping := huntGrouping{Groups: []huntGroup{
		{Title: "Single-model bug", Members: []string{"f5"}},
		{Title: "", Members: []string{"f1", "f2", "f3", "f4"}},
	}}

	merged := mergeFindings(grouping, findings, answers, 0.3)
	if len(merged) != 2 {
		t.Fatalf("got %d merged items, want 2", len(merged))
	}
	// I01 is the common bug (3 distinct trees, NOT 4 even though t1 listed it twice).
	if merged[0].ID != "I01" || merged[0].Trees != 3 || merged[0].Rare {
		t.Errorf("I01 unexpected: %+v", merged[0])
	}
	if merged[0].Why != "longest detailed explanation of common bug" {
		t.Errorf("I01 Why = %q, want longest detail", merged[0].Why)
	}
	if merged[0].ByModel["claude:opus"] != 2 || merged[0].ByModel["codex:o3"] != 1 {
		t.Errorf("I01 ByModel = %v, want claude:opus=2 codex:o3=1", merged[0].ByModel)
	}
	if merged[0].ByWording[1] != 2 || merged[0].ByWording[2] != 1 {
		t.Errorf("I01 ByWording = %v, want w1=2 w2=1", merged[0].ByWording)
	}

	// I02 is rare (1 of 4 trees, 1 of 2 models, 1 of 2 wordings).
	if merged[1].ID != "I02" || merged[1].Trees != 1 || !merged[1].Rare {
		t.Errorf("I02 unexpected: %+v", merged[1])
	}
	if merged[1].ByModel["claude:opus"] != 1 || merged[1].ByModel["codex:o3"] != 0 {
		t.Errorf("I02 ByModel = %v, want zero included for codex:o3", merged[1].ByModel)
	}

	// Single-model item returned by 2/4 trees (50% > 0.3) is STILL rare because only 1 of 2 models returned it.
	if !isRare(2, 4, map[string]int{"claude:opus": 2, "codex:o3": 0}, map[int]int{1: 1, 2: 1}, 0.3) {
		t.Error("expected single-model item to be rare even when share > rareShare")
	}
	// With at most 1 answered tree, nothing is rare.
	if isRare(1, 1, map[string]int{"claude:opus": 1}, map[int]int{1: 1}, 0.3) {
		t.Error("expected isRare=false when answered <= 1")
	}
}

func TestHuntDecideRareNonCircularDuplicate(t *testing.T) {
	items := []mergedBug{
		{ID: "I01", Title: "common bug", Rare: false, Decision: "common"},
		{ID: "I02", Title: "rare copy A", Rare: true},
		{ID: "I03", Title: "rare copy B", Rare: true},
		{ID: "I04", Title: "rare valuable", Rare: true},
	}

	// Two copies try to mutually cancel: I02 claims duplicate_of I03 (INVALID: later rare item),
	// while I03 claims duplicate_of I02 (VALID: earlier rare item).
	votes := map[string][]rareVote{
		"checker-1": {
			{Item: "I02", Keep: false, Why: "duplicate", DuplicateOf: "I03", Reason: "same as I03"},
			{Item: "I03", Keep: false, Why: "duplicate", DuplicateOf: "I02", Reason: "same as I02"},
			{Item: "I04", Keep: true, Why: "valuable", Reason: "real edge bug"},
		},
		"checker-2": {
			{Item: "I02", Keep: false, Why: "duplicate", DuplicateOf: "I03", Reason: "same as I03"},
			{Item: "I03", Keep: false, Why: "duplicate", DuplicateOf: "I02", Reason: "same as I02"},
			{Item: "I04", Keep: true, Why: "valuable", Reason: "real edge bug"},
		},
	}

	got := decideRare(items, votes, 2)
	if got[0].Decision != "common" {
		t.Errorf("I01 Decision = %q, want common", got[0].Decision)
	}
	// I02 must NOT be dropped: its duplicate_of votes point forward to I03 and are ignored.
	if got[1].Decision != "disputed" {
		t.Errorf("I02 Decision = %q, want disputed (forward duplicate_of must be ignored)", got[1].Decision)
	}
	for _, v := range got[1].Votes {
		if v.Ignored == "" {
			t.Errorf("I02 vote should be ignored: %+v", v)
		}
	}
	// I03 IS dropped: duplicate_of I02 points to an earlier rare item.
	if got[2].Decision != "dropped" {
		t.Errorf("I03 Decision = %q, want dropped", got[2].Decision)
	}
	// I04 is kept by majority.
	if got[3].Decision != "kept" {
		t.Errorf("I04 Decision = %q, want kept", got[3].Decision)
	}
}

func TestHuntEnsembleEndToEnd(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	_ = os.MkdirAll(filepath.Join(repo, "calc"), 0o755)
	_ = os.MkdirAll(filepath.Join(repo, "text"), 0o755)
	_ = os.WriteFile(filepath.Join(repo, "calc/add.sh"), []byte("echo $(($1 - $2))\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "text/upper.sh"), []byte("echo \"$1\"\n"), 0o644)
	sh(t, repo, "git", "add", "-A")
	sh(t, repo, "git", "commit", "-q", "-m", "buggy repo")

	home := t.TempDir()
	// Ensemble hunter script uses TW_HUNT_MODEL and TW_HUNT_WORDING:
	// - Every tree finds the common bug (calc/add.sh) with the same filename taskwing_exam_common.sh.
	// - Only codex:o3 wording 2 finds the rare single-model bug (text/upper.sh) AND a bogus passing test.
	hunter := script(t, `
echo '[ "$(bash calc/add.sh 2 3)" = 5 ]' > taskwing_exam_common.sh
if [ "$TW_HUNT_MODEL" = "codex:o3" ] && [ "$TW_HUNT_WORDING" = "2" ]; then
  echo '[ "$(bash text/upper.sh hi)" = HI ]' > taskwing_exam_rare.sh
  echo 'true' > taskwing_exam_bogus.sh
  cat <<'JSON'
{"bugs": [
  {"id": "b1", "title": "addition subtracts", "where": "calc/add.sh:1", "why": "add(2, 3) returns -1 instead of 5", "owns": ["calc/add.sh"], "test": "taskwing_exam_common.sh", "command": "bash taskwing_exam_common.sh"},
  {"id": "b2", "title": "upper ignores lowercase", "where": "text/upper.sh:1", "why": "upper(hi) stays hi", "owns": ["text/upper.sh"], "test": "taskwing_exam_rare.sh", "command": "bash taskwing_exam_rare.sh"},
  {"id": "b3", "title": "bogus finding", "where": "calc/add.sh:1", "why": "passes today", "owns": ["calc/add.sh"], "test": "taskwing_exam_bogus.sh", "command": "bash taskwing_exam_bogus.sh"}
], "regression": ["test -f README.md"]}
JSON
else
  cat <<'JSON'
{"bugs": [
  {"id": "b1", "title": "add subtracts", "where": "calc/add.sh:1", "why": "2+3 gives -1", "owns": ["calc/add.sh"], "test": "taskwing_exam_common.sh", "command": "bash taskwing_exam_common.sh"}
], "regression": ["test -f README.md"]}
JSON
fi`)

	// Merger intentionally omits f5 (rare) and f6 (bogus) and adds an invented ID f99
	// to exercise deterministic repairGrouping in the live pipeline.
	merger := script(t, `cat <<'JSON'
{"groups": [
  {"title": "add subtracts instead of adding", "members": ["f1", "f2", "f3", "f4", "f99"]}
]}
JSON`)

	fixer := script(t, `
if grep -q "add subtracts" <<<"$prompt"; then
  echo 'echo $(($1 + $2))' > calc/add.sh
  git add -A && git commit -q -m "fix add"
  echo "PROOF: fixed add"
else
  echo 'echo "$1" | tr a-z A-Z' > text/upper.sh
  git add -A && git commit -q -m "fix upper"
  echo "PROOF: fixed upper"
fi`)

	// Part 1: Multi-model x multi-wording ensemble hunt (PlanOnly so Router doesn't
	// invoke real CLIs during the build stage in unit tests).
	rt, err := ParseRoutes("1xclaude:opus,1xcodex:o3")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Hunt:           true,
		HuntVariations: 2,
		MaxCards:       4,
		Router:         rt,
		Dir:            repo,
		Home:           home,
		Provider:       &box.Local{Root: filepath.Join(home, "boxes")},
		HuntCmd:        hunter,
		JoinCmd:        merger,
		PlanOnly:       true,
		Yes:            true,
		NoPR:           true,
		NoReview:       true,
		Out:            &out,
		In:             strings.NewReader(""),
	})
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}

	var ensemble struct {
		Trees    int         `json:"trees"`
		Answered int         `json:"answered"`
		Findings int         `json:"findings"`
		Repairs  []string    `json:"repairs"`
		Items    []mergedBug `json:"items"`
	}
	if err := readJSON(filepath.Join(res.RunDir, "hunt-ensemble.json"), &ensemble); err != nil {
		t.Fatalf("read hunt-ensemble.json: %v", err)
	}
	if ensemble.Trees != 4 || ensemble.Answered != 4 || ensemble.Findings != 6 {
		t.Errorf("ensemble summary = %+v, want trees=4 answered=4 findings=6", ensemble)
	}
	if len(ensemble.Repairs) == 0 {
		t.Errorf("expected deterministic repairs logged for invented/missing IDs")
	}
	if len(ensemble.Items) != 3 {
		t.Fatalf("got %d merged items, want 3 (common, rare proven, rare bogus): %+v", len(ensemble.Items), ensemble.Items)
	}
	if ensemble.Items[0].Trees != 4 || ensemble.Items[0].Rare {
		t.Errorf("item 0 = %+v, want 4 trees common", ensemble.Items[0])
	}
	if ensemble.Items[1].Trees != 1 || !ensemble.Items[1].Rare {
		t.Errorf("item 1 = %+v, want 1 tree rare", ensemble.Items[1])
	}
	var plan Plan
	if err := readJSON(filepath.Join(res.RunDir, "plan.json"), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Cards) != 2 {
		t.Fatalf("plan cards = %d, want 2 (common + proven rare single-model bug)", len(plan.Cards))
	}

	// Part 2: Full Hunt -> Build -> Exam end-to-end with multi-wording ensemble.
	var out2 bytes.Buffer
	hunter2 := script(t, `
echo '[ "$(bash calc/add.sh 2 3)" = 5 ]' > taskwing_exam_common.sh
if [ "$TW_HUNT_WORDING" = "2" ]; then
  echo '[ "$(bash text/upper.sh hi)" = HI ]' > taskwing_exam_rare.sh
  cat <<'JSON'
{"bugs": [
  {"id": "b1", "title": "addition subtracts", "where": "calc/add.sh:1", "why": "add(2, 3) returns -1 instead of 5", "owns": ["calc/add.sh"], "test": "taskwing_exam_common.sh", "command": "bash taskwing_exam_common.sh"},
  {"id": "b2", "title": "upper ignores lowercase", "where": "text/upper.sh:1", "why": "upper(hi) stays hi", "owns": ["text/upper.sh"], "test": "taskwing_exam_rare.sh", "command": "bash taskwing_exam_rare.sh"}
], "regression": ["test -f README.md"]}
JSON
else
  cat <<'JSON'
{"bugs": [
  {"id": "b1", "title": "add subtracts", "where": "calc/add.sh:1", "why": "2+3 gives -1", "owns": ["calc/add.sh"], "test": "taskwing_exam_common.sh", "command": "bash taskwing_exam_common.sh"}
], "regression": ["test -f README.md"]}
JSON
fi`)
	merger2 := script(t, `echo '{"groups":[{"title":"add subtracts instead of adding","members":["f1","f2"]}]}'`)
	res2, err := Run(context.Background(), Options{
		Hunt:           true,
		HuntVariations: 2,
		MaxCards:       4,
		Dir:            repo,
		Home:           t.TempDir(),
		Provider:       &box.Local{Root: filepath.Join(t.TempDir(), "boxes")},
		HuntCmd:        hunter2,
		JoinCmd:        merger2,
		AgentCmd:       fixer,
		Yes:            true,
		NoPR:           true,
		NoReview:       true,
		Out:            &out2,
		In:             strings.NewReader(""),
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, out2.String())
	}
	if res2.Total != 3 || res2.Passed != 3 {
		t.Fatalf("exam: %d of %d passed, want 3 of 3\n%s", res2.Passed, res2.Total, out2.String())
	}
}
