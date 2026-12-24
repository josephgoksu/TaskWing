package engine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRepoPrepare(t *testing.T) {
	dir := t.TempDir()
	if got := repoPrepare(dir); got != "" {
		t.Fatalf("an empty folder has prepare %q", got)
	}
	for line, want := range map[string]string{
		`prepare: make gen`:                                   "make gen",
		`prepare: make gen # codegen`:                         "make gen",
		`prepare: "make gen && npm ci"`:                       "make gen && npm ci",
		`prepare: "make gen" # codegen`:                       "make gen",
		`prepare: "echo \"hi\""`:                              `echo "hi"`,
		`prepare: "echo a\\b"`:                                `echo a\b`,
		`prepare: "echo \\"`:                                  `echo \`,
		`prepare: "echo \\\"hi\\\""`:                          `echo \"hi\"`,
		`prepare: "echo \"a # b\"" # note`:                    `echo "a # b"`,
		`prepare: "echo \"a\" # b" # note`:                    `echo "a" # b`,
		`prepare: "printf 'hi\n'"`:                            `printf 'hi\n'`,
		`prepare: 'echo "a # b"'`:                             `echo "a # b"`,
		`prepare: 'echo \"hi\" \\'`:                           `echo \"hi\" \\`,
		"# settings\nother: x\nprepare:   make gen  ":         "make gen",
		"prepare: |\n  npm ci\n\n  make gen\nother: x":        "npm ci\n\nmake gen",
		"prepare: >- # one long line\n  npm ci\n  --no-audit": "npm ci --no-audit",
	} {
		if err := os.WriteFile(filepath.Join(dir, ".taskwing.yaml"), []byte(line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := repoPrepare(dir); got != want {
			t.Errorf("%s\n got %q, want %q", line, got, want)
		}
	}
}
