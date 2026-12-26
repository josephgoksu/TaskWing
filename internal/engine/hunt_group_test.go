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
