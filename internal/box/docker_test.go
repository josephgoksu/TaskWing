//go:build !windows

package box

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func fakeDocker(t *testing.T) (bin string, logFile string) {
	t.Helper()
	dir := t.TempDir()
	logFile = filepath.Join(dir, "calls.log")
	bin = filepath.Join(dir, "docker")
	script := `#!/usr/bin/env bash
echo "$*" >> ` + logFile + `
cmd="$1"; shift
case "$cmd" in
  info)
    echo "27.0.0"
    ;;
  run)
    echo "abcdef1234567890"
    ;;
  exec)
    # Find the script after "bash -c"
    while [ "$#" -gt 0 ]; do
      if [ "$1" = "bash" ] && [ "$2" = "-c" ]; then
        shift 2
        bash -c "$1"
        exit $?
      fi
      shift
    done
    exit 0
    ;;
  image)
    exit 1
    ;;
  build)
    cat >> ` + logFile + `
    ;;
  ps)
    printf "abcdef123456\ttaskwing · tw-1 · 01 API\tUp 5 seconds\n"
    printf "999999999999\tother-box\tUp 5 seconds\n"
    ;;
  rm)
    exit 0
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, logFile
}

func TestDockerProviderLifecycle(t *testing.T) {
	bin, logFile := fakeDocker(t)
	d := &Docker{Bin: bin, Image: "golang:1.24"}
	if err := d.Check(context.Background()); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	b, err := d.Create(context.Background(), "taskwing · tw-1 · 01 API")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(b.ID, "taskwing-") || b.RepoDir != "/workspace/repo" {
		t.Fatalf("unexpected box: %+v", b)
	}
	var out bytes.Buffer
	rc, err := d.Exec(context.Background(), b, "echo hello-docker", nil, &out)
	if err != nil || rc != 0 || strings.TrimSpace(out.String()) != "hello-docker" {
		t.Fatalf("Exec got rc=%d err=%v out=%q", rc, err, out.String())
	}
	list, err := d.List(context.Background(), "taskwing · tw-")
	if err != nil || len(list) != 1 || list[0].ID != "abcdef123456" {
		t.Fatalf("List got %+v, %v", list, err)
	}
	if err := d.Destroy(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(logFile)
	if !strings.Contains(string(calls), "--cap-drop ALL") || !strings.Contains(string(calls), "host.docker.internal:host-gateway") || !strings.Contains(string(calls), "IS_SANDBOX=1") {
		t.Fatalf("expected hardened container flags in calls:\n%s", calls)
	}
}

func TestDetectImage(t *testing.T) {
	dir := t.TempDir()
	if img, stack := DetectImage(dir); img != "ubuntu:24.04" || stack != "generic" {
		t.Fatalf("empty dir: %s %s", img, stack)
	}
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o644)
	if img, stack := DetectImage(dir); img != "golang:1" || stack != "go" {
		t.Fatalf("go dir: %s %s", img, stack)
	}
	// An older image than go.mod asks for cannot build the repository.
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n\ngo 1.27.3\n"), 0o644)
	if img, _ := DetectImage(dir); img != "golang:1.27" {
		t.Fatalf("go 1.27.3 repository got %s", img)
	}
}

// One image per repository, toolchain and set of agents: an image saved for
// one repository must never be used for another.
func TestRepoImage(t *testing.T) {
	bin, logFile := fakeDocker(t)
	dir := t.TempDir()
	node, _ := RepoImage(dir, []string{"claude"})
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o644)
	tag, df := RepoImage(dir, []string{"codex", "claude"})
	if tag == node || !strings.Contains(df, "FROM golang:1\n") || !strings.Contains(df, "npm install -g @anthropic-ai/claude-code @openai/codex\n") {
		t.Fatalf("tag %s (before %s), dockerfile:\n%s", tag, node, df)
	}
	var out bytes.Buffer
	if err := (&Docker{Bin: bin, Image: tag, Dockerfile: df}).Prepare(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if calls, _ := os.ReadFile(logFile); !strings.Contains(string(calls), "build -t "+tag+" -\nFROM golang:1") {
		t.Fatalf("the image was not built from its Dockerfile:\n%s", calls)
	}
}

// Cut off by Ctrl-C, docker run may still have started its container, and
// nobody would find it. A script that never started has no exit code.
func TestDockerFailures(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "docker")
	log := bin + ".log"
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$*\" >> "+log+"\necho 'OCI runtime exec failed: exec: \"bash\": not found' >&2\nexit 126\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &Docker{Bin: bin, Image: "x"}
	if _, err := d.Create(context.Background(), "taskwing · tw-1 · 01"); err == nil {
		t.Fatal("no error")
	}
	calls, _ := os.ReadFile(log)
	if m := regexp.MustCompile(`--name (taskwing-\w+)`).FindSubmatch(calls); m == nil || !strings.Contains(string(calls), "rm -f "+string(m[1])) {
		t.Errorf("the container was left behind:\n%s", calls)
	}
	ok := filepath.Join(t.TempDir(), "docker")
	_ = os.WriteFile(ok, []byte("#!/bin/sh\necho 'Error: No such container: x' >&2\n"), 0o755)
	if rc, err := (&Docker{Bin: ok}).Exec(context.Background(), &Box{ID: "b"}, "true", nil, nil); rc != 0 || err != nil {
		t.Errorf("a script that passed but printed docker's words: rc %d, %v", rc, err)
	}
	if rc, err := d.Exec(context.Background(), &Box{ID: "b"}, "true", nil, nil); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("an image without bash: rc %d, %v", rc, err)
	}
}

// When a command in a container runs over, only the docker CLI on this machine
// dies by itself: what runs inside must be stopped too.
func TestDockerExecTimeoutStopsTheContainersProcesses(t *testing.T) {
	bin, logFile := fakeDocker(t)
	d := &Docker{Bin: bin, Image: "x"}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := d.Exec(ctx, &Box{ID: "abc"}, "sleep 30", nil, nil); err == nil {
		t.Fatal("no error after the timeout")
	}
	if calls, _ := os.ReadFile(logFile); !strings.Contains(string(calls), "restart -t 0 abc") {
		t.Fatalf("nothing stopped the container's processes:\n%s", calls)
	}
}
