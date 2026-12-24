package box

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/proc"
)

// Boat runs boxes on boat.dev through its CLI. Each box is forked from a base
// box that already has the repository's toolchain and the agent's login.
// The agent runs through `boat prompt`, so model usage is billed to the
// account connected to boat. GitHub credentials never enter a box.
type Boat struct {
	Bin         string // path to the boat CLI, default "boat"
	Base        string // box id to fork from
	Environment string // optional boat environment to pin forks to
	TTL         int    // box lifetime in seconds
	Poll        time.Duration
}

func (p *Boat) Name() string    { return "boat" }
func (p *Boat) Sandboxed() bool { return true }

// Agents are what boat prompt --provider accepts.
func (p *Boat) Agents() []string {
	return []string{"claude", "codex", "opencode", "antigravity", "pi", "prime", "kimi", "mistral"}
}

var (
	errNoBoat = errors.New("the boat CLI is not installed: get it from https://boat.dev, or use --provider docker")
	errNoBase = errors.New("no boat base box yet: run taskwing setup --provider boat")
)

func (p *Boat) Check(ctx context.Context) error {
	if _, err := exec.LookPath(p.bin()); err != nil {
		return errNoBoat
	}
	if p.Base == "" {
		return errNoBase
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := p.run(ctx, "info", p.Base); err != nil {
		low := strings.ToLower(err.Error())
		for _, gone := range []string{"not found", "404", "no sandbox", "expired", "deleted"} {
			if strings.Contains(low, gone) {
				return fmt.Errorf("boat base box %s is gone or expired: run taskwing setup --provider boat", p.Base)
			}
		}
		return fmt.Errorf("could not reach the boat base box %s (signed out? boat login): %w", p.Base, err)
	}
	return nil
}

func (p *Boat) bin() string { return cmp.Or(p.Bin, "boat") }

func (p *Boat) run(ctx context.Context, args ...string) ([]byte, error) {
	return runCLI(ctx, p.bin(), nil, args...)
}

// SetupEnv is the boat environment of the sandboxes: agent logins and nothing else.
const SetupEnv = "tw-agents"

// Setup makes sure the environment and a stopped base box exist, and returns
// the base box: p.Base itself while it is still there.
func (p *Boat) Setup(ctx context.Context, out io.Writer) (string, error) {
	if _, err := exec.LookPath(p.bin()); err != nil {
		return "", errNoBoat
	}
	if _, err := p.run(ctx, "whoami"); err != nil {
		return "", errors.New("boat is not signed in: boat login")
	}
	if _, err := p.run(ctx, "env", "info", SetupEnv); err != nil {
		fmt.Fprintf(out, "Creating the boat environment %q (agent logins only)...\n", SetupEnv)
		if _, err := p.run(ctx, "env", "new", SetupEnv); err != nil {
			return "", err
		}
	}
	// Without this the boxes hold the user's GitHub login and secrets. Every
	// time: an earlier setup may have been cut off right before it.
	if _, err := p.run(ctx, "env", "set", SetupEnv, "--agents-credentials=true", "--github=false", "--secrets=false"); err != nil {
		return "", err
	}
	if p.Base != "" {
		if _, err := p.run(ctx, "info", p.Base); err == nil {
			fmt.Fprintf(out, "Keeping the base box %s.\n", p.Base)
			return p.Base, nil
		}
	}
	fmt.Fprintln(out, "Creating a base box...")
	id, err := p.newBox(ctx, "new", "--environment", SetupEnv, "--name", "tw-agents-base", "--wait", "--json")
	if err == nil {
		// Stopped, it is a snapshot that copies in seconds. Left running, it costs money.
		_, err = p.run(ctx, "stop", id)
	}
	if err != nil {
		p.discard(id)
		return "", err
	}
	return id, nil
}

func (p *Boat) Create(ctx context.Context, name string) (*Box, error) {
	if p.Base == "" {
		return nil, errNoBase
	}
	args := []string{"fork", p.Base, "--ttl", strconv.Itoa(cmp.Or(p.TTL, 7200)), "--wait", "--json"}
	if p.Environment != "" {
		args = append(args, "--environment", p.Environment)
	}
	id, err := p.newBox(ctx, args...)
	if err == nil {
		// Without the taskwing name, doctor cannot find the box to clean it up.
		_, err = p.run(ctx, "rename", id, name)
	}
	if err != nil {
		p.discard(id)
		return nil, err
	}
	return &Box{ID: id, Name: name, RepoDir: "$HOME/tw/repo"}, nil
}

// newBox runs boat fork or boat new and returns the id of the box, also when
// the call failed after the box existed. --json prints one event per line; the
// id is in the last line that has one. Lines that are not JSON are skipped:
// stopping at the first one would lose the id of a box that exists.
func (p *Boat) newBox(ctx context.Context, args ...string) (id string, err error) {
	out, err := p.run(ctx, args...)
	for _, line := range strings.Split(string(out), "\n") {
		var ev struct {
			ID    string `json:"id"`
			Event string `json:"event"`
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		if ev.Event == "error" && err == nil {
			err = fmt.Errorf("boat %s: %s", args[0], cmp.Or(firstLine(ev.Error), "failed"))
		}
		// Never the box it is copied from: a failed copy is deleted.
		if ev.ID != p.Base && (strings.HasPrefix(ev.ID, "bx_") || !strings.HasPrefix(id, "bx_")) {
			id = cmp.Or(ev.ID, id)
		}
	}
	if err == nil && id == "" {
		err = fmt.Errorf("boat %s: no box id in output%s", args[0], detail(string(out)))
	}
	return id, err
}

// discard deletes a box that failed on the way, also after Ctrl-C: nobody
// would find it, and a running box costs money.
func (p *Boat) discard(id string) {
	if id != "" {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = p.Destroy(ctx, &Box{ID: id})
	}
}

// nonce returns 16 random hex characters.
func nonce() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b) // never fails on supported platforms
	return hex.EncodeToString(b)
}

// Exec sends the script as base64 in the ssh command, so stdin stays free for data.
// The exit code comes back as a marker on stderr, because boat ssh may not
// pass the remote exit code through.
func (p *Boat) Exec(ctx context.Context, b *Box, script string, stdin io.Reader, stdout io.Writer) (int, error) {
	enc := base64.StdEncoding.EncodeToString([]byte("export TW_REPO=\"" + b.RepoDir + "\"\n" + script))
	// A fresh nonce per call: with a fixed marker, code under test could print
	// "rc=0" itself and hang until the timeout, and its failure would pass.
	marker := "__TW_RC_" + nonce() + "="
	// Killed here, the script would run on in the box and disturb the next one:
	// the box ends it too, a second later. (Not with stdin: timeout moves the
	// script to the background, where it may not read a terminal.)
	limit := ""
	if end, ok := ctx.Deadline(); ok && stdin == nil {
		limit = fmt.Sprintf("$(command -v timeout >/dev/null && echo timeout -k 1 %d) ", int(time.Until(end).Seconds())+2)
	}
	remote := "f=$(mktemp); echo " + enc + " | base64 -d > $f; " + limit + "bash $f; rc=$?; rm -f $f; echo " + marker + "$rc >&2" // boat reports a failed command inside its output
	cmd := exec.CommandContext(ctx, p.bin(), "ssh", b.ID, "--", remote)
	proc.Group(cmd)
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	cmd.Stdin = stdin
	if stdout == nil {
		stdout = io.Discard
	}
	var errb bytes.Buffer
	cmd.Stdout = stdout
	cmd.Stderr = &errb
	err := cmd.Run()
	// A killed call has no trustworthy exit code, whatever stderr says.
	if ctx.Err() != nil {
		return -1, fmt.Errorf("boat ssh %s: %w", b.ID, ctx.Err())
	}
	// The wrapper prints its marker last, so the last match wins.
	rcLine := regexp.MustCompile(regexp.QuoteMeta(marker) + `(\d+)`)
	if m := rcLine.FindAllStringSubmatch(errb.String(), -1); len(m) > 0 {
		rc, _ := strconv.Atoi(m[len(m)-1][1])
		return rc, nil
	}
	if err != nil {
		return -1, fmt.Errorf("boat ssh %s: %v%s", b.ID, err, detail(errb.String()))
	}
	return -1, fmt.Errorf("boat ssh %s: no exit code from the box%s", b.ID, detail(errb.String()))
}

func (p *Boat) StartAgent(ctx context.Context, b *Box, agent, model, effort, prompt, logPath string) (Agent, error) {
	// Each agent has its own models and effort levels. Claude keeps the
	// defaults it always had; the others use what the boat dashboard picked
	// for them unless the run named a model or an effort.
	if agent == DefaultAgent {
		if model == "" {
			model = DefaultModel
		}
		if effort == "" {
			effort = DefaultEffort
		}
	}
	args := []string{"prompt", b.ID, "--new", "--provider", agent}
	if model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "--reasoning-effort", effort)
	}
	logf, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}
	// The agent outlives this call but not the run: actx ends with ctx or
	// when the agent finishes, and either way the whole boat prompt tree dies.
	actx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(actx, p.bin(), append(args, prompt)...)
	proc.Group(cmd)
	pr, pw := io.Pipe()
	cmd.Stdout = io.MultiWriter(logf, pw)
	cmd.Stderr = logf
	if err := cmd.Start(); err != nil {
		cancel()
		logf.Close()
		return nil, err
	}
	a := &boatAgent{p: p, box: b, ctx: actx, cancel: cancel, runDone: ctx.Done(), done: make(chan struct{})}
	// Killed right after Wait, while its process number is still its own: a child
	// may outlive boat prompt.
	go func() { _ = cmd.Wait(); _ = proc.Kill(cmd); pw.Close(); logf.Close() }()
	go a.read(pr)
	go a.watch(cmp.Or(p.Poll, 15*time.Second))
	return a, nil
}

// maxFailedChecks is how many failed conversation checks in a row end an agent
// whose boat prompt already exited. Without it a lost conversation id or a
// broken boat conversations keeps the agent "running" until the run timeout.
const maxFailedChecks = 5

type boatAgent struct {
	p       *Boat
	box     *Box
	ctx     context.Context // ends when the agent finishes; bounds boat calls made for it
	cancel  context.CancelFunc
	runDone <-chan struct{} // the run's ctx
	done    chan struct{}
	once    sync.Once

	mu       sync.Mutex
	convID   string
	response bool
	errText  string
	thought  string
	final    string
	finished bool
	exited   bool
	// sawFinished: the stream said the turn is over, so there is nothing to wait for.
	sawFinished bool
	limited     bool // the turn failed: login missing or expired, plan spent
	guess       bool // errText is only the last thing it said before failing
}

// read parses boat's JSONL stream: the first event carries the conversation id,
// chat events carry tool calls and text, an error event means the prompt failed.
func (a *boatAgent) read(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		var ev struct {
			Event  string `json:"event"`
			Status string `json:"status"`
			Error  string `json:"error"`
			Data   struct {
				Status         string `json:"status"`
				ConversationID string `json:"conversationId"`
				Type           string `json:"type"`
				Message        string `json:"message"`
				Data           struct {
					Summary any    `json:"summary"` // text in a usage_limit event
					Content string `json:"content"`
					Tools   []struct {
						Use struct {
							Name  string                     `json:"name"`
							Input map[string]json.RawMessage `json:"input"`
						} `json:"use"`
					} `json:"tools"`
				} `json:"data"`
			} `json:"data"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		a.mu.Lock()
		if a.convID == "" && ev.Data.ConversationID != "" {
			a.convID = ev.Data.ConversationID
		}
		if why := firstLine(ev.Data.Message + ev.Error); ev.Event == "error" && (a.errText == "" || a.guess && why != "" && why != "prompt failed") {
			a.errText, a.guess = "boat: "+cmp.Or(why, "prompt failed"), false
		}
		if ev.Event == "done" && ev.Data.Status == "failed" {
			// The reason is in the error event that follows, or, when that says
			// only "prompt failed", in the answer ("Your Claude subscription
			// session has expired").
			a.limited = true
			if a.errText == "" {
				a.errText, a.guess = "boat: "+cmp.Or(firstLine(a.final), "the turn failed"), true
			}
		}
		if ev.Data.Type == "usage_limit" {
			// e.g. "Claude login required" or a spent plan: the agent never ran.
			a.limited = true
			summary, _ := ev.Data.Data.Summary.(string)
			a.errText = "boat: " + cmp.Or(summary, firstLine(sc.Text()))
		}
		if ev.Status == "finished" || ev.Data.Status == "finished" {
			a.sawFinished = true
		}
		if ev.Data.Type == "response" {
			a.response = true
			if c := strings.TrimSpace(ev.Data.Data.Content); c != "" {
				if isExecutorError(c) {
					a.limited = true
					a.errText = "boat: " + firstLine(c)
				} else {
					a.final = c
					if line := MeaningfulLine(c); line != "" {
						a.thought = line
					}
				}
			}
			for _, t := range ev.Data.Data.Tools {
				a.thought = describeTool(t.Use.Name, t.Use.Input)
			}
		}
		a.mu.Unlock()
	}
	// After a scan error (an oversized line) keep draining, or boat prompt
	// blocks on its stdout and cmd.Wait never returns.
	_, _ = io.Copy(io.Discard, r)
	// Only now: exited with an answer still unread would look like no answer.
	a.mu.Lock()
	a.exited = true
	a.mu.Unlock()
}

// watch asks boat whether the conversation still runs. boat prompt never exits
// on its own: done = a response arrived and the conversation stopped.
func (a *boatAgent) watch(every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	fails, waited := 0, false
	for {
		select {
		case <-a.done:
			return
		case <-a.runDone:
			a.mu.Lock()
			if a.errText == "" && !a.response {
				a.errText = "stopped"
			}
			a.mu.Unlock()
			a.finish()
			return
		case <-t.C:
		}
		a.mu.Lock()
		if !a.response && a.errText == "" {
			if a.exited {
				a.errText = "boat prompt exited before the agent answered"
			} else if a.sawFinished {
				a.errText = "the agent stopped without answering"
			}
		}
		conv, resp, exited, guess := a.convID, a.response, a.exited, a.guess
		// limited arrives as an answer (a spent quota), so it ends the agent
		// even after one; waiting on would last until the run's timeout.
		over := a.limited || a.sawFinished || (a.errText != "" && !resp)
		a.mu.Unlock()
		if over && guess && !exited && !waited {
			waited = true // once: the reason may be the next line
			continue
		}
		if over {
			a.finish()
			return
		}
		if !resp {
			continue
		}
		running, ok := false, false
		if conv != "" {
			running, ok = a.conversationRunning(conv)
		}
		if ok && !running {
			a.finish()
			return
		}
		if ok || !exited {
			fails = 0
			continue
		}
		// boat prompt is gone and the conversation cannot be checked: keep
		// the answer it already gave.
		if fails++; fails >= maxFailedChecks {
			a.finish()
			return
		}
	}
}

func (a *boatAgent) conversationRunning(conv string) (running, ok bool) {
	// a.ctx, so stopping the agent also stops a check in flight.
	ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
	defer cancel()
	out, err := a.p.run(ctx, "conversations", a.box.ID, "--json")
	if err != nil {
		return false, false
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var c struct {
			Data struct {
				ID      string `json:"id"`
				Running bool   `json:"running"`
			} `json:"data"`
		}
		if dec.Decode(&c) != nil {
			return false, false
		}
		if c.Data.ID == conv {
			return c.Data.Running, true
		}
	}
}

func (a *boatAgent) finish() {
	a.once.Do(func() {
		a.mu.Lock()
		a.finished = true
		a.mu.Unlock()
		close(a.done)
		a.cancel() // kills the boat prompt process group
	})
}

func (a *boatAgent) Status() AgentStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.finished {
		return AgentStatus{Running: true, Thought: a.thought}
	}
	st := AgentStatus{Thought: a.thought, Final: a.final}
	if a.limited || (a.errText != "" && !a.response) {
		st.Failed, st.Err = true, a.errText
	}
	return st
}

func (a *boatAgent) Stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, _ = a.p.run(ctx, "interrupt", a.box.ID)
	a.finish()
}

func (p *Boat) Destroy(ctx context.Context, b *Box) error {
	_, err := p.run(ctx, "delete", "--yes", b.ID)
	return err
}

func (p *Boat) List(ctx context.Context, prefix string) ([]Box, error) {
	out, err := p.run(ctx, "list", "--all", "--json")
	if err != nil {
		return nil, err
	}
	var l struct {
		Sandboxes []struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"sandboxes"`
	}
	if err := json.Unmarshal(out, &l); err != nil {
		return nil, fmt.Errorf("boat list: %v", err)
	}
	var res []Box
	for _, s := range l.Sandboxes {
		if strings.HasPrefix(s.Name, prefix) {
			res = append(res, Box{ID: s.ID, Name: s.Name + " (" + s.State + ")"})
		}
	}
	return res, nil
}

func describeTool(name string, in map[string]json.RawMessage) string {
	for _, k := range []string{"command", "file_path", "path", "pattern", "description"} {
		if raw, ok := in[k]; ok {
			var s string
			if json.Unmarshal(raw, &s) == nil && s != "" {
				return name + ": " + firstLine(s)
			}
		}
	}
	return name
}

// isExecutorError spots a provider or quota error that boat sends as an
// ordinary answer. A 429 only at its start: an agent may well write about one.
func isExecutorError(content string) bool {
	low := strings.ToLower(content)
	return strings.HasPrefix(low, "⚠ agent executor error") || strings.HasPrefix(low, "error 429") || strings.Contains(low, "provider_not_configured")
}
