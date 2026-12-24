//go:build !windows

package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// TestRepairLoopFixesFailedExamWithoutLeakingHiddenTests proves E6/E7:
// 1. Initial worker writes buggy code, hidden exam fails.
// 2. Exam session diagnoses in plain words (attempting to mention taskwing_exam, which is scrubbed).
// 3. Blamed worker repairs without ever seeing the hidden test.
// 4. Clean re-exam passes 100% and receipt records the repair round.
func TestRepairLoopFixesFailedExamWithoutLeakingHiddenTests(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	home := t.TempDir()
	scripts := t.TempDir()

	leadScript := filepath.Join(scripts, "lead.sh")
	_ = os.WriteFile(leadScript, []byte(`#!/usr/bin/env bash
cat <<'EOF'
{"task":"add greeting","interface":"greet.sh prints hello","cards":[{"id":"c1","title":"Greet script","complexity":"low","owns":["greet.sh"],"prompt":"Create greet.sh that prints hello"}]}
EOF
`), 0o755)

	examScript := filepath.Join(scripts, "exam.sh")
	_ = os.WriteFile(examScript, []byte(`#!/usr/bin/env bash
prompt=$(cat)
if echo "$prompt" | grep -q "Some hidden exam checks failed"; then
  # Diagnosis mode: intentionally mention taskwing_exam to verify scrubber removes it.
  cat <<'EOF'
{"diagnoses":[{"check":1,"card":"c1","ruling":"work","explanation":"In taskwing_exam_greet.sh, greet.sh printed wrong text instead of hello"}]}
EOF
  exit 0
fi
cat <<'SH' > taskwing_exam_greet.sh
#!/usr/bin/env bash
[ "$(bash greet.sh)" = "hello" ]
SH
chmod +x taskwing_exam_greet.sh
cat <<'EOF'
{"checks":[{"text":"greet prints hello","command":"bash taskwing_exam_greet.sh"}]}
EOF
`), 0o755)

	agentScript := filepath.Join(scripts, "agent.sh")
	_ = os.WriteFile(agentScript, []byte(`#!/usr/bin/env bash
prompt=$(cat)
if echo "$prompt" | grep -q "taskwing_exam_greet"; then
  echo "LEAKED_EXAM_PATH"
  exit 1
fi
if echo "$prompt" | grep -q "TaskWing repair round"; then
  echo 'echo hello' > greet.sh
  git add greet.sh && git commit -q -m "fix greeting"
  echo "PROOF: fixed greeting to print hello"
else
  echo 'echo wrong' > greet.sh
  git add greet.sh && git commit -q -m "initial greeting"
  echo "PROOF: wrote initial greeting"
fi
`), 0o755)

	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Task:       "add greeting",
		Dir:        repo,
		Provider:   &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd:   "bash " + agentScript,
		Home:       home,
		LeadCmd:    "bash " + leadScript,
		ExamCmd:    "bash " + examScript,
		MaxRepairs: 1,
		Yes:        true,
		NoPR:       true,
		Out:        &out,
		In:         strings.NewReader(""),
	})
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	if res.Passed != 1 || res.Total != 1 || res.Repairs != 1 {
		t.Fatalf("got passed=%d/%d repairs=%d, want 1/1 repairs=1", res.Passed, res.Total, res.Repairs)
	}
	// Verify receipt.json was written with initial_passed=0, passed=1, repair_rounds=1.
	raw, err := os.ReadFile(filepath.Join(res.RunDir, "receipt.json"))
	if err != nil {
		t.Fatalf("receipt.json missing: %v", err)
	}
	var rec Receipt
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.InitialPassed != 0 || rec.Passed != 1 || rec.RepairRounds != 1 {
		t.Fatalf("unexpected receipt: %+v", rec)
	}
}

// TestLeadResolvesJoinConflict proves R9: when two cards modify the same line
// and conflict at join, the conflict resolver merges them cleanly instead of
// dropping the second card.
func TestLeadResolvesJoinConflict(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sh(t, repo, "git", "add", "shared.txt")
	sh(t, repo, "git", "commit", "-q", "-m", "add shared")

	home := t.TempDir()
	scripts := t.TempDir()

	leadScript := filepath.Join(scripts, "lead.sh")
	_ = os.WriteFile(leadScript, []byte(`#!/usr/bin/env bash
cat <<'EOF'
{"task":"two pieces","cards":[
  {"id":"c1","title":"Piece one","owns":["a.txt"],"prompt":"write a"},
  {"id":"c2","title":"Piece two","owns":["b.txt"],"prompt":"write b"}
]}
EOF
`), 0o755)

	examScript := filepath.Join(scripts, "exam.sh")
	_ = os.WriteFile(examScript, []byte(`#!/usr/bin/env bash
prompt=$(cat)
if echo "$prompt" | grep -q "resolving a git merge conflict"; then
  printf "one\ntwo\n" > shared.txt
  echo "resolved"
  exit 0
fi
cat <<'SH' > taskwing_exam_both.sh
#!/usr/bin/env bash
grep -q "one" shared.txt && grep -q "two" shared.txt
SH
chmod +x taskwing_exam_both.sh
cat <<'EOF'
{"checks":[{"text":"both pieces kept in shared.txt","command":"bash taskwing_exam_both.sh"}]}
EOF
`), 0o755)

	agentScript := filepath.Join(scripts, "agent.sh")
	_ = os.WriteFile(agentScript, []byte(`#!/usr/bin/env bash
prompt=$(cat)
if echo "$prompt" | grep -q "Piece one"; then
  echo "one" > shared.txt
  git add shared.txt && git commit -q -m "piece one"
  echo "PROOF: one"
else
  echo "two" > shared.txt
  git add shared.txt && git commit -q -m "piece two"
  echo "PROOF: two"
fi
`), 0o755)

	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Task:             "two pieces",
		Dir:              repo,
		Provider:         &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd:         "bash " + agentScript,
		Home:             home,
		LeadCmd:          "bash " + leadScript,
		ExamCmd:          "bash " + examScript,
		ResolveConflicts: true,
		Yes:              true,
		NoPR:             true,
		Out:              &out,
		In:               strings.NewReader(""),
	})
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	if res.Passed != 1 || res.Total != 1 {
		t.Fatalf("expected conflict-resolved join to pass exam, got %d/%d", res.Passed, res.Total)
	}
}

// TestResumeSkipsCompletedCardAndFinishesRun proves R10: if c1 already landed
// its git ref before a crash, resume builds ONLY c2, joins both, and passes.
func TestResumeSkipsCompletedCardAndFinishesRun(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	home := t.TempDir()
	id := "tw-20261205-221500-beef"
	runDir := filepath.Join(home, "runs", id)
	if err := os.MkdirAll(filepath.Join(runDir, "exam"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(runDir, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	base := sh(t, repo, "git", "rev-parse", "HEAD")

	// Pre-populate c1's completed commit ref on the host repo (simulating c1 finished before crash).
	c1Clone := filepath.Join(t.TempDir(), "c1")
	sh(t, repo, "git", "clone", "-q", repo, c1Clone)
	sh(t, c1Clone, "git", "config", "user.name", "Test")
	sh(t, c1Clone, "git", "config", "user.email", "t@example.com")
	_ = os.WriteFile(filepath.Join(c1Clone, "a.txt"), []byte("from-c1\n"), 0o644)
	sh(t, c1Clone, "git", "add", "a.txt")
	sh(t, c1Clone, "git", "commit", "-q", "-m", "c1 done")
	sh(t, repo, "git", "fetch", "-q", c1Clone, "HEAD:"+AgentRefPrefix+id+"/c1")

	// Save plan, exam, and run.meta.json as an interrupted run would have.
	// As alpha.9 saved it: it had no version, and only approved runs had one.
	r := &runner{dir: runDir}
	r.saveJSON(runMetaFile, runMeta{Task: "resume two cards", Repo: repo, Base: base, Provider: "local"})
	r.saveJSON("plan.json", &Plan{
		Task: "resume two cards",
		Cards: []Card{
			{ID: "c1", Title: "Card one", Owns: []string{"a.txt"}, Prompt: "write a.txt"},
			{ID: "c2", Title: "Card two", Owns: []string{"b.txt"}, Prompt: "write b.txt"},
		},
	})
	checks := []Check{{ID: "k1", Text: "both a.txt and b.txt exist", Command: "test -f a.txt && test -f b.txt"}}
	bChecks, _ := json.Marshal(checks)
	_ = os.WriteFile(filepath.Join(runDir, "exam", "checks.json"), bChecks, 0o600)
	_ = os.WriteFile(filepath.Join(runDir, "exam", "exam.patch"), nil, 0o600)

	// Agent fails if c1 is mistakenly re-dispatched!
	scripts := t.TempDir()
	agentScript := filepath.Join(scripts, "agent.sh")
	_ = os.WriteFile(agentScript, []byte(`#!/usr/bin/env bash
prompt=$(cat)
if echo "$prompt" | grep -q "Card one"; then
  echo "SHOULD_NOT_RERUN_C1"
  exit 1
fi
echo "from-c2" > b.txt
git add b.txt && git commit -q -m "c2 done"
echo "PROOF: wrote b.txt"
`), 0o755)

	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Resume:   id,
		Dir:      repo,
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd: "bash " + agentScript,
		Home:     home,
		NoPR:     true,
		Out:      &out,
		In:       strings.NewReader(""),
	})
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	if res.Passed != 1 || res.Total != 1 {
		t.Fatalf("resumed run exam got %d/%d, want 1/1", res.Passed, res.Total)
	}
	if !strings.Contains(out.String(), "Restored 1 completed piece") {
		t.Errorf("expected restore message in output:\n%s", out.String())
	}
}

// fakeScanProvider simulates a sandboxed provider whose scan either leaks a
// GitHub token (for X1) or fails on destroy (for X2).
type fakeScanProvider struct {
	box.Local
	examLeak   bool
	scanErrBox string
}

func (f *fakeScanProvider) Sandboxed() bool { return true }
func (f *fakeScanProvider) Exec(ctx context.Context, b *box.Box, script string, stdin io.Reader, stdout io.Writer) (int, error) {
	if strings.Contains(script, "TW_SSH_KEY") {
		if f.examLeak && strings.Contains(b.Name, "exam") {
			if stdout != nil {
				_, _ = io.WriteString(stdout, "GH_TOKEN=ghp_123456789012345678901234567890\n")
			}
			return 0, nil
		}
		if f.scanErrBox != "" && strings.Contains(b.Name, f.scanErrBox) {
			return -1, errors.New("box unreachable")
		}
		return 0, nil
	}
	return f.Local.Exec(ctx, b, script, stdin, stdout)
}

func TestExamBoxRefusesPushCredentials(t *testing.T) {
	repo := newRepo(t)
	home := t.TempDir()
	prov := &fakeScanProvider{Local: box.Local{Root: filepath.Join(home, "boxes")}, examLeak: true}
	r := &runner{
		o:    Options{Provider: prov, Home: home},
		ui:   newUI(&bytes.Buffer{}, nil),
		root: repo,
		id:   "tw-test",
		dir:  t.TempDir(),
	}
	// Make a join worktree so exam() reaches box creation + pushCreds check.
	sh(t, repo, "git", "worktree", "add", "-q", "--detach", filepath.Join(r.dir, "join"), "HEAD")
	defer sh(t, repo, "git", "worktree", "remove", "--force", filepath.Join(r.dir, "join"))

	err := r.exam(context.Background(), []Check{{Text: "ok", Command: "true"}}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "exam sandbox has") {
		t.Fatalf("expected exam sandbox to refuse push credentials, got: %v", err)
	}
}

func TestPRBodyReportsIncompleteSecretScan(t *testing.T) {
	plan, cards, checks, res := reportFixture()
	res.Scanned = true
	res.ScanWarnings = []string{"box-02"}
	body := prBody(plan, cards, checks, res, 0)
	if strings.Contains(body, "nothing found in any sandbox") {
		t.Fatalf("incomplete scan must never claim nothing found in any sandbox:\n%s", body)
	}
	if !strings.Contains(body, "Secret scan: incomplete (could not scan: box-02)") {
		t.Fatalf("missing incomplete scan warning:\n%s", body)
	}
}

// TestPrepareCmdRunsInWorkerAndExamBoxes verifies that .taskwing.yaml prepare:
// runs in both worker and clean exam sandboxes so gitignored generated files
// exist before tests execute.
func TestPrepareCmdRunsInWorkerAndExamBoxes(t *testing.T) {
	quietSecrets(t)
	repo := newRepo(t)
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("gen.txt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".taskwing.yaml"), []byte("prepare: echo generated-ok > gen.txt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sh(t, repo, "git", "add", ".gitignore", ".taskwing.yaml")
	sh(t, repo, "git", "commit", "-q", "-m", "add prepare config")

	home := t.TempDir()
	scripts := t.TempDir()
	leadScript := filepath.Join(scripts, "lead.sh")
	_ = os.WriteFile(leadScript, []byte(`#!/usr/bin/env bash
cat <<'EOF'
{"task":"use gen","cards":[{"id":"c1","title":"Check gen","owns":["work.txt"],"prompt":"verify gen.txt exists and write work.txt"}]}
EOF
`), 0o755)
	examScript := filepath.Join(scripts, "exam.sh")
	_ = os.WriteFile(examScript, []byte(`#!/usr/bin/env bash
cat <<'SH' > taskwing_exam_prepare.sh
#!/usr/bin/env bash
grep -q generated-ok gen.txt && test -f work.txt
SH
chmod +x taskwing_exam_prepare.sh
cat <<'EOF'
{"checks":[{"text":"generated file and work.txt both exist in clean exam box","command":"bash taskwing_exam_prepare.sh"}]}
EOF
`), 0o755)
	agentScript := filepath.Join(scripts, "agent.sh")
	_ = os.WriteFile(agentScript, []byte(`#!/usr/bin/env bash
grep -q generated-ok gen.txt || { echo "MISSING_GEN_IN_WORKER"; exit 1; }
echo ok > work.txt
git add work.txt && git commit -q -m "add work"
echo "PROOF: gen.txt present in worker and work.txt committed"
`), 0o755)

	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Task:     "use gen",
		Dir:      repo,
		Provider: &box.Local{Root: filepath.Join(home, "boxes")},
		AgentCmd: "bash " + agentScript,
		Home:     home,
		LeadCmd:  "bash " + leadScript,
		ExamCmd:  "bash " + examScript,
		Yes:      true,
		NoPR:     true,
		Out:      &out,
		In:       strings.NewReader(""),
	})
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	if res.Passed != 1 || res.Total != 1 {
		t.Fatalf("expected 1/1 exam checks passing with prepare hook, got %d/%d", res.Passed, res.Total)
	}
}
