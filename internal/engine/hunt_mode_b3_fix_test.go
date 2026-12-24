package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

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
