//go:build !windows

package box

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var _ interface {
	PrepareBrowser(context.Context, io.Writer) error
} = (*Docker)(nil)

// browserDocker is a docker CLI whose images are files in a folder: the name
// of the image with "/" and ":" as "_", its id on line one, its user on line
// two. pull brings the images of the "hub" folder; a "broken" file fails builds.
func browserDocker(t *testing.T, images map[string]string) (bin, dir string) {
	t.Helper()
	dir = t.TempDir()
	bin = filepath.Join(dir, "docker")
	script := `#!/usr/bin/env bash
cd "` + dir + `" || exit 1
echo "$*" >> calls.log
last="${!#}"; file="${last//[\/:]/_}"
case "$1" in
  image)
    [ -f "local/$file" ] || { echo "Error: No such image: $last" >&2; exit 1; }
    case "$4" in
      "{{.Id}}") sed -n 1p "local/$file" ;;
      "{{.Config.User}}") sed -n 2p "local/$file" ;;
      *) exit 1 ;;
    esac ;;
  pull)
    cp "hub/$file" "local/$file" 2>/dev/null || { echo "Error response from daemon: pull access denied for $last" >&2; exit 1; } ;;
  build)
    cat > Dockerfile
    [ ! -f broken ] || { echo "boom"; exit 1; }
    file="${3//[\/:]/_}"; echo "sha256:built" > "local/$file" ;;
  run) echo abcdef ;;
esac
`
	for _, sub := range []string{"local", "hub"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, body := range images {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return bin, dir
}

func readFile(t *testing.T, elem ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(elem...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPrepareBrowser(t *testing.T) {
	ctx := context.Background()
	bin, dir := browserDocker(t, map[string]string{"local/taskwing-base_shop-1a2b3c4d": "sha256:one\n\n"})
	d := &Docker{Bin: bin, Image: "taskwing-base:shop-1a2b3c4d", Dockerfile: "FROM node:22\n"}
	var out bytes.Buffer
	if err := d.PrepareBrowser(ctx, &out); err != nil {
		t.Fatal(err)
	}
	tag := d.Image
	if !regexp.MustCompile(`^taskwing-browser:shop-1a2b3c4d-[0-9a-f]{8}$`).MatchString(tag) {
		t.Fatalf("tag %q", tag)
	}
	df := readFile(t, dir, "Dockerfile")
	if !strings.HasPrefix(df, "FROM taskwing-base:shop-1a2b3c4d\nUSER root\n") {
		t.Errorf("the image does not start from the sandbox image:\n%s", df)
	}
	for _, want := range []string{"npm install -g agent-browser@0.45.1 ", "setup_22.x", "AGENT_BROWSER_ARGS=--no-sandbox\n", "AGENT_BROWSER_EXECUTABLE_PATH=/usr/local/bin/taskwing-browser "} {
		if !strings.Contains(df, want) {
			t.Errorf("no %q in:\n%s", want, df)
		}
	}
	// Ubuntu's chromium package cannot run in a container: only Debian gets it.
	for guard, want := range map[string]string{"^ID=debian$": "chromium && ", "^ID=ubuntu$": "agent-browser install --with-deps"} {
		if m := regexp.MustCompile(`(?m)^RUN .*`+regexp.QuoteMeta(want)).FindAllString(df, -1); len(m) != 1 || !strings.HasPrefix(m[0], "RUN ! grep -q '"+guard+"' /etc/os-release || (") {
			t.Errorf("%q must be installed once, behind %s: %q", want, guard, m)
		}
	}
	if strings.Contains(df, "WORKDIR") || strings.Count(df, "USER ") != 1 {
		t.Errorf("the working folder or a user that the image never had was set:\n%s", df)
	}
	if calls := readFile(t, dir, "calls.log"); !strings.Contains(calls, "build -t "+tag+" -\n") || strings.Contains(calls, "pull") {
		t.Errorf("calls:\n%s", calls)
	}

	// Every box after that has the browser.
	if _, err := d.Create(ctx, "taskwing · tw-1 · 01"); err != nil {
		t.Fatal(err)
	}
	if calls := readFile(t, dir, "calls.log"); !strings.Contains(calls, " "+tag+" sleep infinity\n") {
		t.Errorf("the box does not run %s:\n%s", tag, calls)
	}

	// A second call asks docker nothing.
	before := readFile(t, dir, "calls.log")
	if err := d.PrepareBrowser(ctx, &out); err != nil || d.Image != tag || readFile(t, dir, "calls.log") != before {
		t.Errorf("a second call: %v, image %s", err, d.Image)
	}

	// The next run finds the image and builds nothing.
	next := &Docker{Bin: bin, Image: "taskwing-base:shop-1a2b3c4d"}
	if err := next.PrepareBrowser(ctx, &out); err != nil || next.Image != tag {
		t.Errorf("the next run: %v, image %s; want %s", err, next.Image, tag)
	}
	if n := strings.Count(readFile(t, dir, "calls.log"), "build -t "); n != 1 {
		t.Errorf("%d builds, want 1", n)
	}

	// The same tag on a rebuilt base image: the old browser image is stale.
	if err := os.WriteFile(filepath.Join(dir, "local", "taskwing-base_shop-1a2b3c4d"), []byte("sha256:two\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	moved := &Docker{Bin: bin, Image: "taskwing-base:shop-1a2b3c4d"}
	if err := moved.PrepareBrowser(ctx, &out); err != nil || moved.Image == tag {
		t.Errorf("another base image kept the browser image %s (%v)", moved.Image, err)
	}

	// If the browser image goes away, Prepare must build that one again, not
	// the image without a browser under its name.
	if err := os.Remove(filepath.Join(dir, "local", strings.Replace(tag, ":", "_", 1))); err != nil {
		t.Fatal(err)
	}
	if err := d.Prepare(ctx, &out); err != nil || readFile(t, dir, "Dockerfile") != df {
		t.Errorf("Prepare after PrepareBrowser: %v", err)
	}
}

// The user's own image may not be on this machine yet, and its user must come
// back after the installs.
func TestPrepareBrowserOwnImage(t *testing.T) {
	bin, dir := browserDocker(t, map[string]string{"hub/ghcr.io_acme_dev_1.2": "sha256:own\nnode:node\n"})
	d := &Docker{Bin: bin, Image: "ghcr.io/acme/dev:1.2"}
	if err := d.PrepareBrowser(context.Background(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d.Image, "taskwing-browser:dev-1-2-") {
		t.Errorf("tag %q", d.Image)
	}
	df := readFile(t, dir, "Dockerfile")
	users := regexp.MustCompile(`(?m)^USER (.*)$`).FindAllString(df, -1)
	if !strings.HasPrefix(df, "FROM ghcr.io/acme/dev:1.2\n") || !slices.Equal(users, []string{"USER root", "USER node:node"}) {
		t.Errorf("users %q in:\n%s", users, df)
	}
	// The browser is started as that user, or the image is not made.
	if !strings.HasSuffix(df, "USER node:node\n"+browserTry) {
		t.Errorf("the browser is not tried as the image's user:\n%s", df)
	}
}

func TestPrepareBrowserFails(t *testing.T) {
	ctx := context.Background()
	bin, _ := browserDocker(t, map[string]string{"local/node_22": "sha256:n\n\n", "broken": ""})
	var out bytes.Buffer
	d := &Docker{Bin: bin, Image: "node:22"}
	if err := d.PrepareBrowser(ctx, &out); err == nil || !strings.Contains(err.Error(), "node:22") || !strings.Contains(out.String(), "boom") {
		t.Errorf("a failed build: %v, output:\n%s", err, out.String())
	}
	if d.Image != "node:22" || d.Dockerfile != "" {
		t.Errorf("a failed build left image %q, dockerfile %q", d.Image, d.Dockerfile)
	}
	gone := &Docker{Bin: bin, Image: "gone:1"}
	if err := gone.PrepareBrowser(ctx, &out); err == nil || !strings.Contains(err.Error(), "pull access denied") || gone.Image != "gone:1" {
		t.Errorf("an image nobody has: %v, image %s", err, gone.Image)
	}
}

// Prepare itself has not changed: nothing for the user's own image, one build
// for a generated one, and quiet when the output is a file.
func TestPrepareStillBuildsOnlyTheSandboxImage(t *testing.T) {
	ctx := context.Background()
	bin, dir := browserDocker(t, map[string]string{"calls.log": ""})
	if err := (&Docker{Bin: bin, Image: "node:22"}).Prepare(ctx, io.Discard); err != nil || readFile(t, dir, "calls.log") != "" {
		t.Errorf("the user's own image: %v", err)
	}
	f, err := os.Create(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d := &Docker{Bin: bin, Image: "taskwing-base:x-1", Dockerfile: "FROM node:22\n"}
	for range 2 {
		if err := d.Prepare(ctx, f); err != nil || d.Image != "taskwing-base:x-1" {
			t.Fatalf("%v, image %s", err, d.Image)
		}
	}
	inspect := "image inspect --format {{.Id}} taskwing-base:x-1\n"
	if calls := readFile(t, dir, "calls.log"); calls != inspect+"build -t taskwing-base:x-1 - -q\n"+inspect {
		t.Errorf("calls:\n%s", calls)
	}
	if err := d.PrepareBrowser(ctx, f); err != nil || !strings.Contains(readFile(t, dir, "calls.log"), "build -t "+d.Image+" - -q\n") {
		t.Errorf("the browser build is not quiet: %v", err)
	}
}
