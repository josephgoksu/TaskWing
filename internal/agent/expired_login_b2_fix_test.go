package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// A CLI whose login expired says so and exits 1; the user must see why.
func TestExpiredLoginIsTheFailureReason(t *testing.T) {
	cases := []struct{ name, cmd, want string }{
		{"codex refresh", `echo 'Starting codex'; echo 'ERROR: Your access token could not be refreshed because your refresh token has expired. Please log out and sign in again.' >&2; exit 1`,
			"Your access token could not be refreshed"},
		{"failed refresh then warning", `echo 'Error: failed to refresh token: 401'; echo 'Warning: update available'; exit 1`,
			"failed to refresh token"},
		{"later real error wins", `echo 'Warning: this sign-in ends between 2026-12-11 and 2026-12-14'; echo 'Invalid API key'; exit 1`,
			"Invalid API key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			prov := &box.Local{Root: dir}
			b, _ := prov.Create(context.Background(), "t")
			_ = os.MkdirAll(b.RepoDir, 0o755)
			a, err := Start(context.Background(), prov, b, LaunchSpec{LogPath: filepath.Join(dir, "log"), CustomCmd: tc.cmd})
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for a.Status().Running && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			st := a.Status()
			if !st.Failed || !strings.Contains(st.Err, tc.want) || !strings.HasSuffix(st.Err, "(exit 1)") {
				t.Fatalf("Err = %q, want it to contain %q and end in (exit 1)", st.Err, tc.want)
			}
		})
	}
}

// While the agent is running the expiry line stays off the live board.
func TestExpiredLoginStaysNoiseWhileRunning(t *testing.T) {
	line := "Your access token could not be refreshed. Please sign in again."
	if !box.IsBannerNoise(line) || box.MeaningfulLine(line) != "" {
		t.Fatal("login-expiry line shown as live progress")
	}
	if box.FailureLine("working\n"+line+"\n---\n") != line {
		t.Fatal("FailureLine dropped the login-expiry line")
	}
	if box.FailureLine("Warning: this sign-in ends between 2026-12-11 and 2026-12-14\n") != "" {
		t.Fatal("an advance sign-in warning was taken as the failure")
	}
}
