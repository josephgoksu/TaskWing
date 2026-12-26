package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

func TestCheckExistingJSON(t *testing.T) {
	cTrue := Check{ID: "k1", Text: "Existing tests pass", Command: "go test ./...", Existing: true}
	raw, err := json.Marshal(cTrue)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"existing":true`) {
		t.Fatalf("expected existing:true in JSON, got %s", raw)
	}
	var decoded Check
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.Existing {
		t.Fatalf("expected Existing=true after round-trip, got %+v", decoded)
	}

	cFalse := Check{ID: "k2", Text: "New feature works", Command: "go test -run TestNew"}
	rawFalse, err := json.Marshal(cFalse)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawFalse), `"existing"`) {
		t.Fatalf("expected existing to be omitted when false, got %s", rawFalse)
	}
}

func TestExamPromptMentionsExisting(t *testing.T) {
	p := examPrompt("add caching", "func Cache()")
	if !strings.Contains(p, `"existing": true`) {
		t.Errorf("examPrompt should instruct setting \"existing\": true:\n%s", p)
	}
	if !strings.Contains(p, `"existing":`) {
		t.Errorf("examPrompt JSON example should include \"existing\":\n%s", p)
	}
}

func TestExamSessionPreservesExisting(t *testing.T) {
	repo := newRepo(t)
	examScript := script(t, `cat <<'EOF' > taskwing_exam_test.sh
#!/bin/sh
exit 0
EOF
echo '{"checks":[{"text":"feature works","command":"sh taskwing_exam_test.sh"},{"text":"existing tests pass","command":"go test ./...","existing":true}]}'`)
	r := bareRunner(t, repo, Options{ExamCmd: examScript})
	checks, patch, err := r.examSession(context.Background(), "write exam", "exam", examMarker)
	if err != nil {
		t.Fatal(err)
	}
	if len(patch) == 0 {
		t.Fatal("expected non-empty exam patch")
	}
	if len(checks) != 2 {
		t.Fatalf("got %d checks, want 2: %+v", len(checks), checks)
	}
	if checks[0].Existing {
		t.Errorf("check 0 Existing = true, want false")
	}
	if !checks[1].Existing {
		t.Errorf("check 1 Existing = false, want true")
	}
}

// newFailures is what compareWithBase finds in the two outputs.
func newFailures(now, before string) []string {
	old := failures(before, 1)
	var fresh []string
	for name, n := range failures(now, 1) {
		if n > old[name] {
			fresh = append(fresh, name)
		}
	}
	slices.Sort(fresh)
	return fresh
}

func TestOnlyNewFailuresCount(t *testing.T) {
	goA, goB := "--- FAIL: TestX (0.01s)\nFAIL\nFAIL\tdemo/a\t0.020s\n", "--- FAIL: TestX (0.03s)\nFAIL\nFAIL\tdemo/b\t0.050s\n"
	for _, tc := range []struct {
		name, before, now string
		want              []string
	}{
		{"go, other times", goA, strings.ReplaceAll(goA, "0.0", "7.1"), nil},
		{"go, the same name in another package", goA, goA + goB, []string{"demo/b: --- FAIL: TestX"}},
		{"go, fixed in one package and broken in another", goA, goB, []string{"demo/b: --- FAIL: TestX"}},
		{"go, swapped between two failing packages", goA + "--- FAIL: TestY (0.01s)\nFAIL\tdemo/b\t0.050s\n", goB, []string{"demo/b: --- FAIL: TestX"}},
		{"go, no longer builds", goA, "FAIL\tdemo/a [build failed]\n", []string{"demo/a: FAIL without a failed test"}},
		{"go, a panic", goA, "--- FAIL: TestX (0.01s)\npanic: boom\nFAIL\tdemo/a\t0.020s\n", []string{"demo/a: panic: boom"}},
		{"go, times in names", "--- FAIL: TestRetry/5s (0.01s)\n", "--- FAIL: TestRetry/10s (0.01s)\n", []string{": --- FAIL: TestRetry/10s"}},
		{"bun", "a.test.ts:\n(fail) noon [1.50ms]\n", "a.test.ts:\n\x1b[31m(fail)\x1b[0m noon [11.2ms]\n(fail) night [0.10ms]\n", []string{"a.test.ts: (fail) night"}},
		{"bun, the same name in another file", "a.test.ts:\n(fail) noon\n", "b.test.ts:\n(fail) noon\n", []string{"b.test.ts: (fail) noon"}},
		{"bun, the list at the end", "a.test.ts:\n(fail) noon\n\n1 tests failed:\n(fail) noon\n", "a.test.ts:\n(fail) noon\n\nz.test.ts:\n(pass) new\n\n1 tests failed:\n(fail) noon\n", nil},
		{"bun, a test file that no longer loads", "a.test.ts:\n(fail) a\n", "a.test.ts:\n(fail) a\n\nb.test.ts:\n# Unhandled error between tests\n", []string{"b.test.ts: # Unhandled error between tests"}},
		{"vitest", " ❯ src/a.test.ts (2 tests | 1 failed) 9ms\n   × adds 5ms\n FAIL  src/a.test.ts > adds\n", " ❯ src/a.test.ts (2 tests | 1 failed) 7ms\n   × adds 9ms\n FAIL  src/a.test.ts > adds\n FAIL  src/b.test.ts [ src/b.test.ts ]\n", []string{"src/b.test.ts: FAIL  src/b.test.ts [ src/b.test.ts ]"}},
		{"jest", " FAIL  a.test.js (1.2 s)\n    ✕ adds (5 ms)\n", " FAIL  a.test.js\n    ✕ adds (2 ms)\n    ✕ divides\n", []string{"a.test.js: ✕ divides"}},
		{"jest, a suite that no longer loads", " FAIL  a.test.js\n    ✕ adds (5 ms)\n", " FAIL  a.test.js\n  ● Test suite failed to run\n", []string{"a.test.js: ● Test suite failed to run"}},
		{"pytest, another reason", "FAILED t.py::test_a[x - 1] - assert 500 == 200\n", "FAILED t.py::test_a[x - 1] - assert 1 == 2\nFAILED t.py::test_a[x - 2] - assert 1 == 2\n", []string{": FAILED t.py::test_a[x - 2]"}},
	} {
		if got := newFailures(tc.now, tc.before); !slices.Equal(got, tc.want) {
			t.Errorf("%s: new failures %q, want %q", tc.name, got, tc.want)
		}
	}
	for name, f := range map[string]map[string]int{
		"no test runner":  failures("make: *** Error 2\n", 1),
		"timed out":       failures(goA, -1),
		"crashed":         failures(goA, 139),
		"more than read":  failures(goA+strings.Repeat("x", checkLogMax), 1),
		"summary numbers": failures(" 2 fail\n Tests  1 failed | 1 passed\n", 1),
	} {
		if len(f) != 0 {
			t.Errorf("%s: failures %v, want none, so that the check stays failed", name, f)
		}
	}
}

// setupExamRepo creates a git repo with baseFiles committed on base and
// joinedFiles committed in the runner's join worktree on top of base.
func setupExamRepo(t *testing.T, baseFiles, joinedFiles map[string]string, opts Options) *runner {
	t.Helper()
	quietSecrets(t)
	repo := newRepo(t)
	for path, content := range baseFiles {
		full := filepath.Join(repo, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if len(baseFiles) > 0 {
		sh(t, repo, "git", "add", "-A")
		sh(t, repo, "git", "commit", "-q", "-m", "base files")
	}
	r := bareRunner(t, repo, opts)
	joinWT := filepath.Join(r.dir, "join")
	sh(t, repo, "git", "worktree", "add", "-q", "--detach", joinWT, r.base)
	for path, content := range joinedFiles {
		full := filepath.Join(joinWT, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if len(joinedFiles) > 0 {
		sh(t, joinWT, "git", "add", "-A")
		sh(t, joinWT, "git", "commit", "-q", "-m", "joined work")
	}
	return r
}

func makeHiddenPatch(file, content string) []byte {
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n", file, file, file, len(lines))
	for _, l := range lines {
		b.WriteString("+" + l + "\n")
	}
	return []byte(b.String())
}

func TestExamPreExistingFailuresPassAndHiddenTestsIsolated(t *testing.T) {
	// Script that fails TestOld (more than 50 lines before EOF) on both base
	// and joined, AND asserts that the hidden exam file is NOT present when
	// running on base (it IS present on joined).
	baseScript := `#!/bin/sh
echo "--- FAIL: TestOld (0.01s)"
if [ -f hidden_taskwing_exam.txt ]; then
  echo "--- FAIL: TestHiddenLeakedIntoBase (0.01s)"
fi
i=1
while [ "$i" -le 60 ]; do
  echo "filler output line $i"
  i=$((i + 1))
done
echo "FAIL"
printf "FAIL\texample.com/demo\t0.02s\n"
exit 1
`
	joinedScript := `#!/bin/sh
echo "--- FAIL: TestOld (0.09s)"
i=1
while [ "$i" -le 60 ]; do
  echo "filler output line $i"
  i=$((i + 1))
done
echo "FAIL"
printf "FAIL\texample.com/demo\t0.15s\n"
exit 1
`
	r := setupExamRepo(t,
		map[string]string{
			"run_tests.sh": baseScript,
			"state.txt":    "base\n",
		},
		map[string]string{
			"run_tests.sh": joinedScript,
			"state.txt":    "joined\n",
		},
		Options{CheckTimeout: 30 * time.Second},
	)
	r.prepareCmd = `cat state.txt > generated.env`
	patch := makeHiddenPatch("hidden_taskwing_exam.txt", "secret exam content\n")

	checks := []Check{
		{ID: "k1", Text: "Existing tests pass", Command: `test "$(cat generated.env)" = "$(cat state.txt)" && sh run_tests.sh`, Existing: true},
		{ID: "k2", Text: "Hidden exam sees joined and hidden file", Command: `test -f hidden_taskwing_exam.txt && test "$(cat state.txt)" = "joined"`},
	}

	if err := r.exam(context.Background(), checks, patch, nil); err != nil {
		t.Fatalf("exam returned error: %v", err)
	}
	if !checks[0].Passed {
		t.Fatalf("existing check should pass when all failures are pre-existing; output:\n%s", checks[0].Output)
	}
	if want := "Existing tests pass (1 test already failed on base)"; checks[0].Text != want {
		t.Errorf("checks[0].Text = %q, want %q", checks[0].Text, want)
	}
	if !checks[1].Passed {
		t.Fatalf("hidden check should pass on joined before reset; output:\n%s", checks[1].Output)
	}
}

func TestExamNewFailureAlongsidePreExistingStaysFailed(t *testing.T) {
	baseScript := `#!/bin/sh
echo "--- FAIL: TestPreExisting (0.01s)"
echo "FAIL"
printf "FAIL\texample.com/demo\t0.02s\n"
exit 1
`
	joinedScript := `#!/bin/sh
echo "--- FAIL: TestNewRegression (0.01s)"
echo "--- FAIL: TestPreExisting (0.02s)"
i=1
while [ "$i" -le 60 ]; do
  echo "trailing noise line $i"
  i=$((i + 1))
done
echo "FAIL"
printf "FAIL\texample.com/demo\t0.05s\n"
exit 1
`
	r := setupExamRepo(t,
		map[string]string{"run_tests.sh": baseScript},
		map[string]string{"run_tests.sh": joinedScript},
		Options{CheckTimeout: 30 * time.Second},
	)
	checks := []Check{
		{ID: "k1", Text: "Existing tests pass", Command: "sh run_tests.sh", Existing: true},
	}

	if err := r.exam(context.Background(), checks, nil, nil); err != nil {
		t.Fatalf("exam returned error: %v", err)
	}
	if checks[0].Passed {
		t.Fatal("check should stay failed when a new failure is introduced")
	}
	if !strings.Contains(checks[0].Output, "TestNewRegression") {
		t.Errorf("c.Output should name TestNewRegression:\n%s", checks[0].Output)
	}
	if !strings.Contains(lastLines(checks[0].Output, 1), "TestNewRegression") {
		t.Errorf("last line of c.Output should name TestNewRegression for terminal summary:\n%s", checks[0].Output)
	}
	if checks[0].Text != "Existing tests pass" {
		t.Errorf("failed check should not have pre-existing pass note: %q", checks[0].Text)
	}
}

func TestExamUnrecognisedFailureStaysFailed(t *testing.T) {
	baseScript := `#!/bin/sh
echo "mystery failure output"
exit 1
`
	r := setupExamRepo(t,
		map[string]string{"run_tests.sh": baseScript},
		map[string]string{"feature.txt": "ok\n"},
		Options{CheckTimeout: 30 * time.Second},
	)
	checks := []Check{
		{ID: "k1", Text: "Existing tests pass", Command: "sh run_tests.sh", Existing: true},
	}

	if err := r.exam(context.Background(), checks, nil, nil); err != nil {
		t.Fatalf("exam returned error: %v", err)
	}
	if checks[0].Passed {
		t.Fatal("unrecognised failure output must stay failed")
	}
}

func TestExamTimedOutExistingCheckStaysFailed(t *testing.T) {
	r := setupExamRepo(t,
		map[string]string{"run_tests.sh": "echo '--- FAIL: TestSlow (0.01s)'; sleep 10; exit 1\n"},
		map[string]string{"feature.txt": "ok\n"},
		Options{CheckTimeout: 400 * time.Millisecond},
	)
	checks := []Check{
		{ID: "k1", Text: "Existing tests pass", Command: "sh run_tests.sh", Existing: true},
	}

	if err := r.exam(context.Background(), checks, nil, nil); err != nil {
		t.Fatalf("exam returned error: %v", err)
	}
	if checks[0].Passed {
		t.Fatal("timed-out existing check must stay failed")
	}
	if !strings.Contains(checks[0].Output, "ran over") {
		t.Errorf("expected timeout message in Output, got %q", checks[0].Output)
	}
}

// goneOnBaseProvider wraps box.Local and returns an error when the box resets
// or runs the base check, simulating a sandbox that died mid-exam.
type goneOnBaseProvider struct {
	box.Local
	failOnReset bool
	failOnBase  bool
	sawReset    bool
}

func (p *goneOnBaseProvider) Exec(ctx context.Context, b *box.Box, script string, stdin io.Reader, stdout io.Writer) (int, error) {
	if strings.Contains(script, "git reset -q --hard") {
		p.sawReset = true
		if p.failOnReset {
			return -1, errors.New("sandbox connection lost")
		}
	} else if p.sawReset && p.failOnBase {
		return -1, errors.New("sandbox disappeared during base check")
	}
	return p.Local.Exec(ctx, b, script, stdin, stdout)
}

func TestExamGoneBoxOnBaseReturnsError(t *testing.T) {
	for _, tc := range []struct {
		name        string
		failOnReset bool
		failOnBase  bool
	}{
		{name: "gone during git reset", failOnReset: true},
		{name: "gone during base command", failOnBase: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := setupExamRepo(t,
				map[string]string{"run_tests.sh": "echo '--- FAIL: TestOld (0.01s)'; exit 1\n"},
				map[string]string{"feature.txt": "ok\n"},
				Options{CheckTimeout: 30 * time.Second},
			)
			r.o.Provider = &goneOnBaseProvider{
				Local:       box.Local{Root: filepath.Join(t.TempDir(), "boxes")},
				failOnReset: tc.failOnReset,
				failOnBase:  tc.failOnBase,
			}
			checks := []Check{
				{ID: "k1", Text: "Existing tests pass", Command: "sh run_tests.sh", Existing: true},
			}
			err := r.exam(context.Background(), checks, nil, nil)
			if err == nil || !strings.Contains(err.Error(), "the exam could not run") {
				t.Fatalf("expected 'the exam could not run' error, got %v", err)
			}
		})
	}
}

func TestExamRerunDoesNotDuplicatePreExistingNote(t *testing.T) {
	failBoth := `#!/bin/sh
echo "--- FAIL: TestOld1 (0.01s)"
echo "--- FAIL: TestOld2 (0.02s)"
exit 1
`
	r := setupExamRepo(t,
		map[string]string{"run_tests.sh": failBoth},
		map[string]string{"feature.txt": "round1\n"},
		Options{CheckTimeout: 30 * time.Second},
	)
	checks := []Check{
		{ID: "k1", Text: "Existing tests pass", Command: "sh run_tests.sh", Existing: true},
	}

	if err := r.exam(context.Background(), checks, nil, nil); err != nil {
		t.Fatalf("round 1 error: %v", err)
	}
	want := "Existing tests pass (2 tests already failed on base)"
	if !checks[0].Passed || checks[0].Text != want {
		t.Fatalf("round 1: passed=%v text=%q, want passed=true text=%q", checks[0].Passed, checks[0].Text, want)
	}

	// Re-running on the same checks slice must not append the note twice.
	if err := r.exam(context.Background(), checks, nil, nil); err != nil {
		t.Fatalf("round 2 error: %v", err)
	}
	if !checks[0].Passed || checks[0].Text != want {
		t.Fatalf("round 2: passed=%v text=%q, want passed=true text=%q", checks[0].Passed, checks[0].Text, want)
	}

	// When a later round passes cleanly, the old pre-existing note is stripped.
	checks[0].Command = "true"
	if err := r.exam(context.Background(), checks, nil, nil); err != nil {
		t.Fatalf("round 3 error: %v", err)
	}
	if !checks[0].Passed || checks[0].Text != "Existing tests pass" {
		t.Fatalf("round 3: passed=%v text=%q, want clean text", checks[0].Passed, checks[0].Text)
	}
}

func TestExamBasePassAndBaseTimeoutStayFailed(t *testing.T) {
	t.Run("base passes cleanly while joined fails", func(t *testing.T) {
		r := setupExamRepo(t,
			map[string]string{"run_tests.sh": "#!/bin/sh\necho PASS\nexit 0\n"},
			map[string]string{"run_tests.sh": "#!/bin/sh\necho '--- FAIL: TestBrokenByAgent (0.01s)'\nexit 1\n"},
			Options{CheckTimeout: 30 * time.Second},
		)
		checks := []Check{
			{ID: "k1", Text: "Existing tests pass", Command: "sh run_tests.sh", Existing: true},
		}
		if err := r.exam(context.Background(), checks, nil, nil); err != nil {
			t.Fatalf("exam returned error: %v", err)
		}
		if checks[0].Passed {
			t.Fatal("check should stay failed when base passes cleanly")
		}
		if !strings.Contains(checks[0].Output, "TestBrokenByAgent") {
			t.Errorf("c.Output should name TestBrokenByAgent:\n%s", checks[0].Output)
		}
	})

	t.Run("base run times out", func(t *testing.T) {
		r := setupExamRepo(t,
			map[string]string{"run_tests.sh": "#!/bin/sh\nsleep 10\nexit 1\n"},
			map[string]string{"run_tests.sh": "#!/bin/sh\necho '--- FAIL: TestSlowOnBase (0.01s)'\nexit 1\n"},
			Options{CheckTimeout: 400 * time.Millisecond},
		)
		checks := []Check{
			{ID: "k1", Text: "Existing tests pass", Command: "sh run_tests.sh", Existing: true},
		}
		if err := r.exam(context.Background(), checks, nil, nil); err != nil {
			t.Fatalf("exam returned error: %v", err)
		}
		if checks[0].Passed {
			t.Fatal("check should stay failed when base comparison times out")
		}
	})
}
