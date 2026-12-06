package box

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Check finds a setup problem before a run spends time and tokens on a plan:
// a missing boat CLI, no base box to fork, or an expired/missing base box.
func (p *Boat) Check() error {
	if _, err := exec.LookPath(p.bin()); err != nil {
		return errors.New("the boat CLI is not installed (or not on PATH). Run `taskwing setup` to auto-configure Docker or boat, or try locally: --provider local --no-pr")
	}
	if p.Base == "" {
		return errors.New("no boat base box set: run `taskwing setup` (auto-creates one), or `taskwing config boat-base <id>`")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, p.bin(), "info", p.Base).CombinedOutput()
	if err != nil {
		low := strings.ToLower(string(out))
		if strings.Contains(low, "not found") || strings.Contains(low, "404") || strings.Contains(low, "no sandbox") {
			return fmt.Errorf("boat base box %s was not found: run taskwing setup --provider boat or taskwing config boat-base <id>", p.Base)
		}
		if strings.Contains(low, "expired") || strings.Contains(low, "deleted") {
			return fmt.Errorf("boat base box %s has expired: create a fresh base box with taskwing setup --provider boat", p.Base)
		}
	}
	return nil
}

// Check has nothing to find for local folders.
func (p *Local) Check() error { return nil }
