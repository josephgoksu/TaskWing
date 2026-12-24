//go:build !windows

package box

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A docker CLI that loses its daemon exits 1 without running the script. That
// is an error, never a script that ran and failed.
func TestDockerExecLostDaemonIsAnError(t *testing.T) {
	msgs := []string{
		"Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?",
		"error during connect: Post \"http://%2Fvar%2Frun%2Fdocker.sock/v1.47/containers/b/exec\": EOF",
		"failed to connect to the docker API at unix:///var/run/docker.sock; check if the path is correct and if the daemon is running: dial unix /var/run/docker.sock: connect: no such file or directory",
		"request returned 500 Internal Server Error for API route and version http://%2Fvar%2Frun%2Fdocker.sock/v1.47/containers/b/json, check if the server supports the requested API version",
		"Got permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock",
		"permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock",
	}
	for _, msg := range msgs {
		bin := filepath.Join(t.TempDir(), "docker")
		script := "#!/bin/sh\ncat <<'X' >&2\n" + msg + "\nX\nexit 1\n"
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		rc, err := (&Docker{Bin: bin}).Exec(context.Background(), &Box{ID: "b"}, "true", nil, nil)
		if err == nil || rc != -1 {
			t.Errorf("%q: rc %d, err %v; want an error", msg, rc, err)
			continue
		}
		if !strings.Contains(err.Error(), msg[:20]) {
			t.Errorf("%q: the error hides docker's words: %v", msg, err)
		}
	}

	// A script that really fails keeps its exit code, even when it later
	// prints the same words.
	bin := filepath.Join(t.TempDir(), "docker")
	_ = os.WriteFile(bin, []byte("#!/bin/sh\necho 'check failed' >&2\necho 'Cannot connect to the Docker daemon' >&2\nexit 1\n"), 0o755)
	if rc, err := (&Docker{Bin: bin}).Exec(context.Background(), &Box{ID: "b"}, "false", nil, nil); rc != 1 || err != nil {
		t.Errorf("a failing script: rc %d, %v; want 1, nil", rc, err)
	}
}
