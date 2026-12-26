package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
	"github.com/josephgoksu/TaskWing/v2/internal/proc"
)

// quotedRe is a quoted value, with or without a comment after it.
var quotedRe = regexp.MustCompile(`^(?:"((?:\\.|[^\\])*?)"|'(.*?)')\s*(?:#.*)?$`)

// unescapeDouble decodes \" and \\ in a double-quoted prepare value in one pass.
var unescapeDouble = strings.NewReplacer(`\"`, `"`, `\\`, `\`)

// repoPrepare reads "prepare: <command>" from .taskwing.yaml (or .yml) in the
// user's own checkout, never from worker output (PRINCIPLES.md #5).
// ponytail: one key needs no YAML parser; take one in when a second key comes.
func repoPrepare(root string) string {
	data, err := os.ReadFile(filepath.Join(root, ".taskwing.yaml"))
	if err != nil {
		data, _ = os.ReadFile(filepath.Join(root, ".taskwing.yml"))
	}
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		v, ok := strings.CutPrefix(line, "prepare:")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if m := quotedRe.FindStringSubmatch(v); m != nil {
			if strings.HasPrefix(v, `"`) {
				return unescapeDouble.Replace(m[1])
			}
			return m[2]
		}
		v, _, _ = strings.Cut(v, " #")
		v = strings.TrimSpace(v)
		if v != "" && strings.Trim(v, "|>-+") == "" { // a block: the indented lines below
			sep := "\n"
			if v[0] == '>' {
				sep = " "
			}
			v = ""
			for _, l := range lines[i+1:] {
				if l = strings.TrimRight(l, " \t\r"); l != "" && l == strings.TrimLeft(l, " \t") {
					break
				}
				v += strings.TrimSpace(l) + sep
			}
		}
		return strings.TrimSpace(v)
	}
	return ""
}

// freshCopyNote tells a session that writes tests what their sandbox lacks. An
// exam that passes only next to someone's node_modules fails every agent.
func (r *runner) freshCopyNote() string {
	note := "\nYour folder, and the sandbox your commands run in later, hold only what is committed: no node_modules, no virtual environment, no generated files. "
	if r.prepareCmd == "" {
		return note + "Start each command with the install or generate step it needs, for example \"npm ci && npx vitest run tests/taskwing_exam.spec.ts\".\n"
	}
	return note + "In the sandbox this has run before your commands, so run it here once too:\n" + r.prepareCmd + "\n"
}

// prepareBox runs the prepare command in b right after upload, so gitignored
// generated code exists before the agent or the hidden exam runs.
func (r *runner) prepareBox(ctx context.Context, b *box.Box) error {
	if r.prepareCmd == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(proc.KeepBackground(ctx), 10*time.Minute)
	defer cancel()
	// It runs code that agents wrote, which may print without end.
	out := &capped{left: 64 << 10}
	rc, err := r.o.Provider.Exec(ctx, b, fmt.Sprintf("cd \"$TW_REPO\" || exit 3\n(\nset -e\n%s\n) >\"$TW_REPO.prepare.log\" 2>&1 </dev/null\nrc=$?\ntail -n 5 \"$TW_REPO.prepare.log\"\nexit $rc\n", r.prepareCmd), nil, out)
	if err != nil {
		return fmt.Errorf("prepare command failed: %w", err)
	}
	if rc != 0 {
		why := out.buf.String()
		if out.left == 0 { // cut, and nobody finds half a credential in it
			why = "its last lines are too long to show"
		}
		return fmt.Errorf("prepare command exited %d: %s", rc, strings.TrimRight(why, "\n"))
	}
	r.ev.log("box.prepared", map[string]any{"box": b.ID})
	return nil
}
