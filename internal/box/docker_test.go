//go:build !windows

package box

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
  cp)
    exit 0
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
	if err := d.Check(); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if !d.Sandboxed() || !CapsOf(d).Copy || !CapsOf(d).HostNetwork {
		t.Fatalf("unexpected caps: %+v", CapsOf(d))
	}
	b, err := d.Create(context.Background(), "taskwing · tw-1 · 01 API")
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != "abcdef123456" || b.RepoDir != "/workspace/repo" {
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
	if !strings.Contains(string(calls), "--cap-drop ALL") || !strings.Contains(string(calls), "host.docker.internal:host-gateway") {
		t.Fatalf("expected hardened container flags in calls:\n%s", calls)
	}
}

func TestDetectImage(t *testing.T) {
	dir := t.TempDir()
	if img, stack := DetectImage(dir); img != "ubuntu:24.04" || stack != "generic" {
		t.Fatalf("empty dir: %s %s", img, stack)
	}
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o644)
	if img, stack := DetectImage(dir); img != "golang:1.24" || stack != "go" {
		t.Fatalf("go dir: %s %s", img, stack)
	}
}
