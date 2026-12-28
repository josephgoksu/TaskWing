// Command taskwing runs one task with several coding agents in sandboxes and
// opens one draft pull request.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
	"github.com/josephgoksu/TaskWing/v2/internal/engine"
	"github.com/josephgoksu/TaskWing/v2/internal/proxy"
)

// version is set by GoReleaser (-X main.version=vX.Y.Z). Without it, a build
// from `go install ...@vX.Y.Z` reports its module version instead.
var version = ""

func versionString() string {
	if version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

const (
	defaultLead = `claude -p --strict-mcp-config --output-format text --allowedTools "Read,Glob,Grep,Bash(git log:*),Bash(git ls-files:*),Bash(taskwing validate-plan:*)"`
	defaultExam = `claude -p --strict-mcp-config --output-format text --allowedTools "Read,Glob,Grep,Write,Edit,Bash"`
	// The join session reads what untrusted agents wrote, on this machine: it
	// may edit files in its throwaway worktree and run nothing (PRINCIPLES.md #5).
	defaultJoin      = `claude -p --strict-mcp-config --output-format text --permission-mode acceptEdits --disallowedTools "Bash"`
	defaultFastModel = "sonnet"
)

// Exit codes: 0 done, 1 error or stopped, 2 usage, 3 the exam ran and some
// checks failed (so scripts can tell "it ran, the work is not right" apart
// from "it did not run").
const (
	exitError  = 1
	exitUsage  = 2
	exitFailed = 3
)

// errChecksFailed ends a run whose exam had failures. main turns it into
// exit 3 after every deferred cleanup has run.
var errChecksFailed = errors.New("some checks failed")

// errUsage marks a mistake in the command line (exit 2).
type errUsage struct{ msg string }

func (e errUsage) Error() string { return e.msg }

func usagef(format string, a ...any) error { return errUsage{fmt.Sprintf(format, a...)} }

var commands = map[string]func(args []string) error{
	"run":           func(a []string) error { return cmdRun("run", a) },
	"hunt":          func(a []string) error { return cmdRun("hunt", a) },
	"approve":       func(a []string) error { return cmdRun("approve", a) },
	"resume":        func(a []string) error { return cmdRun("resume", a) },
	"status":        cmdStatus,
	"setup":         cmdSetup,
	"init":          cmdSetup,
	"demo":          cmdDemo,
	"config":        cmdConfig,
	"doctor":        cmdDoctor,
	"engine":        cmdEngine,
	"validate-plan": cmdValidatePlan,
	"version": func([]string) error {
		fmt.Println("taskwing", versionString())
		warnShadowBinaries()
		return nil
	},
}

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return exitUsage
	}
	name := strings.TrimLeft(args[0], "-")
	switch name {
	case "help", "h":
		fmt.Print(usage)
		return 0
	case "v":
		name = "version"
	}
	cmd, ok := commands[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "taskwing: unknown command %q (taskwing help lists them)\n", args[0])
		return exitUsage
	}
	err := cmd(args[1:])
	var u errUsage
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		if slices.Contains([]string{"run", "hunt", "approve", "resume"}, name) {
			fmt.Print(runUsage)
		} else {
			fmt.Print(usage)
		}
		return 0
	case errors.Is(err, errChecksFailed):
		return exitFailed
	}
	fmt.Fprintln(os.Stderr, "taskwing:", err)
	if errors.As(err, &u) {
		return exitUsage
	}
	return exitError
}

const usage = `TaskWing: continuous self-improvement for your software
One task -> several coding agents in sandboxes -> exam, review, fixes -> one draft pull request

Start here, in a git repository
  taskwing doctor              what this machine still needs, if anything
  taskwing run "<task>"        plan, you approve the exam, agents build, exam, draft PR
  taskwing demo                watch the live board first (nothing real runs)

Commands
  run "<task>"                 one task, start to finish
  hunt ["<area>"]              find bugs, prove each with a failing test, fix them
  approve [run id]             start a saved plan; --check "<what must be true>" adds a check
  resume [run id]              finish an interrupted run, keeping the pieces already built
  status [run id]              how a run went or is going, and the next command
  setup                        prepare boat or Docker now, not on the first run (alias: init)
  config [<key> <value>]       show or save your defaults
  doctor [--clean]             check this machine; list (and delete) leftover sandboxes
  validate-plan                validate plan JSON from stdin with path-scoped errors
  engine --json                the same runs for scripts (docs/engine-protocol.md)
  version

Flags most people need
  --provider boat|docker|local where agents run (default: the one that is set up)
  --agent <name>               claude, codex, opencode, gemini, ... (default claude)
  --plan-only                  stop after the plan and the exam; start it with approve
  --no-pr                      stop after the exam and keep the branch on this machine
  --yes                        do not ask anything
All flags: taskwing run -h     Every setting: docs/guide.md
`

const runUsage = `taskwing run "<task>" [flags]       hunt ["<area>"], approve [run id] and resume [run id] take them too

Where and who
  --provider boat|docker|local where agents run (default: the one that is set up)
  --agent <name>               claude, codex, opencode, gemini, antigravity, pi, prime, kimi, mistral
  --model <name>               model of the agents (default: the agent's own)
  --effort <level>             low, medium, high, ...
  --route <rules>              agents per piece: 2xclaude,1xcodex or low=claude:haiku,high=claude:opus
  --boat-base <id>             boat box to copy for each agent
  --boat-env <name>            boat environment of the copies
  --docker-image <image>       your own image, with git and the agent's CLI in it (default: built for the repository)
  --prepare <command>          run in each sandbox before work starts (or prepare: in .taskwing.yaml)
  --key-proxy                  use the API key proxy in local mode too

How the run goes
  --plan-only                  stop after the plan and the exam; start it with taskwing approve
  --check "<sentence>"         a check of your own, tested in the exam (approve only; repeat for more)
  --max-cards <n>              most pieces, or bugs in a hunt (default 4; run and hunt only)
  --hunt-variations <n>        ensemble hunt runs across models/wordings (default 1; hunt only)
  --max-repairs <n>            tries to fix failed checks (default 1); 0 for none, and no fix round after the review
  --max-concurrent <rules>     per-provider concurrency caps (e.g. claude=2,codex=2,antigravity=2)
  --stall-timeout <dur>        max silence before stall watchdog triggers (default 10m)
  --no-resolve                 leave out a piece that conflicts instead of resolving it
  --no-review                  skip the review of the joined change after the exam
  --fast                       plan and write the exam with ` + defaultFastModel + `
  --lead-agent <name>          agent CLI for host stages: lead, exam, join (default claude)
  --lead-model <name>          model that plans
  --exam-model <name>          model that writes the exam
  --yes                        do not ask before starting, nor before a PR with failed checks
  --no-pr                      stop after the exam and keep the branch on this machine
  --keep                       keep the sandboxes afterwards

approve and resume repeat the settings of the run; a flag given again wins.
At the plan: y starts, n leaves it saved, r plans again, any other sentence adds a check of your own.
During the build: e + Enter runs the exam now with what the agents have so far.
Exit codes: 0 done, 1 error or stopped, 2 usage, 3 some exam checks failed.
`

func env(key, def string) string { return cmp.Or(os.Getenv(key), def) }

func home() string {
	if h := os.Getenv("TASKWING_HOME"); h != "" {
		return h
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ".taskwing"
	}
	return filepath.Join(h, ".taskwing")
}

// repoRoot is the top folder of the repository dir is in, or "" outside one.
func repoRoot(dir string) string {
	out, _ := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	return strings.TrimSpace(string(out))
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// runFlags are the flags of every command that runs agents or looks at a run.
type runFlags struct {
	*flag.FlagSet
	checks stringList
	// given are the flags the user gave on this command line, before restore
	// filled in the run's saved ones; nil until first asked for.
	given map[string]bool
	// savedFor is the agent that a saved model and effort were picked for.
	savedFor map[string]string
}

// userGiven are the flags given on the command line (or set by the caller
// before restore), not the ones restore repeated from the run.
func (f *runFlags) userGiven() map[string]bool {
	if f.given == nil {
		f.given = map[string]bool{}
		f.Visit(func(x *flag.Flag) { f.given[x.Name] = true })
	}
	return f.given
}

// stringList is a flag that may be given more than once.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, "; ") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func newRunFlags(cmd string) *runFlags {
	f := &runFlags{FlagSet: flag.NewFlagSet(cmd, flag.ContinueOnError)}
	cfg := readConfig()
	f.savedFor = map[string]string{}
	for _, k := range []string{"model", "effort"} {
		f.savedFor[k] = agentName(cfg["agent"])
		if os.Getenv("TASKWING_"+strings.ToUpper(k)) != "" { // set next to TASKWING_AGENT
			f.savedFor[k] = agentName(cfg.get("agent"))
		}
	}
	for _, s := range settings {
		f.String(strings.TrimSuffix(s.key, "s"), cfg.get(s.key), "") // "routes" is --route
	}
	f.String("prepare", os.Getenv("TASKWING_PREPARE"), "")
	f.Int("max-repairs", 1, "")
	for _, name := range []string{"no-resolve", "no-review", "fast", "key-proxy", "yes", "no-pr", "keep"} {
		f.Bool(name, false, "")
	}
	switch cmd {
	case "run":
		f.Int("max-cards", 4, "")
		f.Bool("plan-only", false, "")
	case "hunt":
		f.Int("max-cards", 4, "")
		f.Int("hunt-variations", 1, "")
		f.Bool("plan-only", false, "")
	case "approve":
		f.Var(&f.checks, "check", "")
	}
	return f
}

func (f *runFlags) str(name string) string {
	x := f.Lookup(name)
	if x == nil {
		return ""
	}
	return strings.TrimSpace(x.Value.String())
}

func (f *runFlags) on(name string) bool { return f.str(name) == "true" }

func (f *runFlags) num(name string) (n int) {
	_, _ = fmt.Sscan(f.str(name), &n)
	return n
}

// saved are the settings a later approve or resume repeats. Answers to this
// run's questions are not among them.
func (f *runFlags) saved() map[string]string {
	m := map[string]string{}
	f.VisitAll(func(x *flag.Flag) {
		if v := x.Value.String(); v != "" && v != "false" && !slices.Contains([]string{"yes", "plan-only", "check"}, x.Name) {
			m[x.Name] = v
		}
	})
	return m
}

// restore repeats the settings run id was started with, except where the user
// gave a flag again. So approve and resume need no flags.
func (f *runFlags) restore(id string) error {
	saved, err := engine.RunFlags(home(), id)
	if err != nil {
		return err
	}
	given := f.userGiven()
	// What the run left at its default stays so, whatever the config says now:
	// otherwise the model saved for claude is back when a codex run is approved,
	// or an image saved for another project is used.
	// (alpha.9 saved only the provider.)
	if saved["max-repairs"] != "" {
		for _, s := range settings {
			saved[strings.TrimSuffix(s.key, "s")] += "" // present, so it is set below
		}
	}
	for name := range f.savedFor {
		if _, ok := saved[name]; ok {
			f.savedFor[name] = agentName(saved["agent"])
		}
	}
	for name, v := range saved {
		// A new --agent replaces the saved routes too.
		if !given[name] && !(name == "route" && given["agent"]) {
			_ = f.Set(name, v) // one this command does not have is skipped
		}
	}
	return nil
}

// misfit names an agent that does not run in p, or "".
func misfit(p box.Provider, agents []string) string {
	for _, a := range agents {
		if !slices.Contains(p.Agents(), a) {
			return a
		}
	}
	return ""
}

// sandbox makes the provider for a run in dir with these agents.
func (f *runFlags) sandbox(dir string, agents []string) (box.Provider, error) {
	boat := &box.Boat{Bin: env("TASKWING_BOAT_BIN", "boat"), Base: f.str("boat-base"), Environment: f.str("boat-env")}
	docker := &box.Docker{Bin: env("TASKWING_DOCKER_BIN", "docker"), Image: f.str("docker-image")}
	if docker.Image == "" || strings.HasPrefix(docker.Image, "taskwing-base:") {
		// Setup in alpha.9 saved one repository's image for all of them.
		docker.Image, docker.Dockerfile = box.RepoImage(cmp.Or(repoRoot(dir), dir), agents)
	}
	if f.str("provider") == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		keys, _ := proxy.KeysFromEnv()
		key := ""
		for _, a := range agents {
			key = cmp.Or(key, proxy.MissingKey(a, keys))
		}
		switch {
		case misfit(boat, agents) == "" && boat.Base != "" && boat.Check(ctx) == nil:
			_ = f.Set("provider", "boat")
		// Containers have no login of their own: without a key nothing works there.
		case misfit(docker, agents) == "" && key == "" && docker.Check(ctx) == nil:
			_ = f.Set("provider", "docker")
		default:
			return nil, fmt.Errorf(`no sandbox to run agents in yet. Pick one:
  - just try it now, with your own login and no isolation: add --provider local --no-pr
  - Docker on this machine, with an API key: start Docker, export %s=...
  - boat.dev in the cloud, with your subscription: install boat (https://boat.dev), then taskwing setup`, cmp.Or(key, "ANTHROPIC_API_KEY"))
		}
	}
	switch strings.ToLower(f.str("provider")) {
	case "boat":
		return boat, nil
	case "docker":
		return docker, nil
	case "local":
		return &box.Local{Root: filepath.Join(home(), "boxes")}, nil
	}
	return nil, usagef("unknown provider %q (use boat, docker or local)", f.str("provider"))
}

// options turns the flags into a run in dir. Everything that starts a run
// comes through here, so a setting works the same way everywhere.
func (f *runFlags) options(dir string) (engine.Options, error) {
	o := engine.Options{
		Dir:              dir,
		Home:             home(),
		Agent:            strings.ToLower(f.str("agent")),
		LeadAgent:        strings.ToLower(f.str("lead-agent")),
		MaxCards:         f.num("max-cards"),
		MaxRepairs:       f.num("max-repairs"),
		HuntVariations:   f.num("hunt-variations"),
		ResolveConflicts: !f.on("no-resolve"),
		UseProxy:         f.on("key-proxy"),
		PrepareCmd:       f.str("prepare"),
		Yes:              f.on("yes"),
		PlanOnly:         f.on("plan-only"),
		Checks:           f.checks,
		NoPR:             f.on("no-pr"),
		NoReview:         f.on("no-review"),
		Keep:             f.on("keep"),
		Out:              os.Stdout,
		In:               os.Stdin,
	}
	o.Agent = cmp.Or(o.Agent, box.DefaultAgent)
	if !box.KnownAgent(o.Agent) {
		return o, usagef("unknown agent %q (use one of: %s)", o.Agent, strings.Join(box.Agents, ", "))
	}
	if o.LeadAgent == "agy" {
		o.LeadAgent = "antigravity"
	}
	if o.LeadAgent != "" && !box.KnownAgent(o.LeadAgent) {
		return o, usagef("unknown lead-agent %q (use one of: %s)", o.LeadAgent, strings.Join(box.Agents, ", "))
	}
	if s := f.str("stall-timeout"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d < 0 {
			return o, usagef("invalid --stall-timeout %q (use a duration like 10m or 5m)", s)
		}
		o.StallTimeout = d
	}
	// --agent alone means that agent everywhere, whatever routes are saved.
	given := f.userGiven()
	if given["agent"] && !given["route"] {
		_ = f.Set("route", "")
	}
	// A model or effort saved for one agent means nothing to another.
	for name, agent := range f.savedFor {
		if v := f.str(name); v != "" && !given[name] && o.Agent != agent {
			fmt.Fprintf(os.Stderr, "taskwing: %s %s was set for %s, so %s runs with its own (add --%s %s to use it)\n", name, v, agent, o.Agent, name, v)
			_ = f.Set(name, "") // nor is it saved for a later approve or resume
		}
	}
	o.Model, o.Effort = f.str("model"), f.str("effort")
	var err error
	if o.Router, err = engine.ParseRoutes(f.str("route")); err != nil {
		return o, errUsage{err.Error()}
	}
	if o.MaxConcurrent, err = engine.ParseMaxConcurrent(f.str("max-concurrent")); err != nil {
		return o, errUsage{err.Error()}
	}
	lead, exam := f.str("lead-model"), f.str("exam-model")
	if f.on("fast") {
		lead, exam = cmp.Or(lead, defaultFastModel), cmp.Or(exam, defaultFastModel)
	}
	leadAgent := cmp.Or(o.LeadAgent, box.DefaultAgent)
	o.LeadAgent = leadAgent
	baseLead := env("TASKWING_LEAD_CMD", defaultHostCmd(leadAgent, "lead"))
	baseExam := env("TASKWING_EXAM_CMD", defaultHostCmd(leadAgent, "exam"))
	baseHunt := env("TASKWING_HUNT_CMD", baseExam)
	// Never the exam's command: that one has a shell.
	baseJoin := env("TASKWING_JOIN_CMD", defaultHostCmd(leadAgent, "join"))
	o.LeadCmd = withHostModel(baseLead, lead)
	o.ExamCmd = withHostModel(baseExam, exam)
	o.HuntCmd = withHostModel(baseHunt, exam)
	o.JoinCmd = withHostModel(baseJoin, exam)
	if o.Provider, err = f.sandbox(dir, o.Router.Agents(o.Agent)); err != nil {
		return o, err
	}
	if o.Provider.Name() == "local" {
		o.AgentCmd = os.Getenv("TASKWING_LOCAL_AGENT")
	}
	o.Flags = f.saved() // now that the provider is known
	return o, nil
}

// agentName is the agent a saved agent setting names, the default when empty.
func agentName(s string) string {
	return cmp.Or(strings.ToLower(strings.TrimSpace(s)), box.DefaultAgent)
}

// defaultHostCmd returns the default host-stage shell command for agent and
// role ("lead", "exam", or "join").
func defaultHostCmd(agent, role string) string {
	switch agent {
	case "", "claude":
		switch role {
		case "lead":
			return defaultLead
		case "join":
			return defaultJoin
		default:
			return defaultExam
		}
	case "codex":
		if role == "exam" {
			return `codex exec --sandbox workspace-write -`
		}
		return `codex exec --sandbox read-only -`
	case "antigravity":
		return `agy -p --no-server --disable-slash-commands --output-format text`
	case "opencode":
		return `opencode run --standalone`
	case "gemini":
		return `gemini -p ""`
	default:
		return defaultExam
	}
}

// withHostModel appends the model flag to a host command when model is
// non-empty and the command doesn't already specify one.
func withHostModel(cmd, model string) string {
	if model == "" {
		return cmd
	}
	trimmed := strings.TrimSpace(cmd)
	if strings.Contains(trimmed, "--model") || strings.Contains(trimmed, " -m ") {
		return cmd
	}
	switch {
	case strings.HasPrefix(trimmed, "claude "),
		strings.HasPrefix(trimmed, "codex "),
		strings.HasPrefix(trimmed, "agy "),
		strings.HasPrefix(trimmed, "opencode "),
		strings.HasPrefix(trimmed, "gemini "):
		return cmd + " --model " + shq(model)
	default:
		return cmd
	}
}

// cmdValidatePlan validates plan JSON read from stdin and prints path-scoped
// errors to stderr (exit 1) or "OK" to stdout (exit 0).
func cmdValidatePlan(args []string) error {
	fs := flag.NewFlagSet("validate-plan", flag.ContinueOnError)
	maxCards := fs.Int("max-cards", 0, "maximum allowed cards (0 = unlimited)")
	if _, err := parseAnywhere(fs, args); err != nil {
		return err
	}
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	if _, errs := engine.ValidatePlanJSON(raw, *maxCards); len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(os.Stderr, e)
		}
		return fmt.Errorf("plan invalid (%d %s)", len(errs), map[bool]string{true: "error", false: "errors"}[len(errs) == 1])
	}
	fmt.Println("OK")
	return nil
}

// parseAnywhere lets flags come before or after the positional words.
// Everything after "--" is words, even if it looks like a flag.
func parseAnywhere(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard) // errors are printed once, by main
	var rest []string
	for i, a := range args {
		if a == "--" {
			args, rest = args[:i], args[i+1:]
			break
		}
	}
	var words []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			if name, ok := strings.CutPrefix(err.Error(), "flag provided but not defined: -"); ok {
				return nil, errUsage{"unknown flag --" + strings.TrimPrefix(name, "-") + " (taskwing help lists them)"}
			}
			return nil, errUsage{err.Error()}
		}
		if fs.NArg() == 0 {
			return append(words, rest...), nil
		}
		words = append(words, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func signalContext() (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	sig := make(chan os.Signal, 1)
	// SIGHUP too: agents run in process groups of their own, so a closed
	// terminal no longer reaches them; only this cleanup stops them. Under
	// nohup (how a coding agent starts a long run in the background) SIGHUP
	// stays ignored: catching it would undo nohup and stop the run.
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		sigs = append(sigs, syscall.SIGHUP)
	}
	signal.Notify(sig, sigs...)
	done := make(chan struct{})
	go func() {
		select {
		case <-sig:
			fmt.Fprintln(os.Stderr, "\nStopping and deleting the sandboxes. Ctrl-C again quits at once and leaves them (taskwing doctor finds them).")
			signal.Stop(sig) // a second Ctrl-C kills the process
			cancel()
		case <-done:
		}
	}()
	return ctx, func() { close(done); signal.Stop(sig); cancel() }
}

// cmdRun is run, hunt, approve and resume. A coding agent uses run --plan-only
// and approve: its shell cannot answer the prompt of a plain run, so it shows
// the user the plan and approves on their yes.
func cmdRun(cmd string, args []string) error {
	f := newRunFlags(cmd)
	words, err := parseAnywhere(f.FlagSet, args)
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	id := ""
	switch cmd {
	case "run":
		if len(words) == 0 {
			return errUsage{`give the task in quotes: taskwing run "add a retry schedule to failed payments"`}
		}
	case "approve", "resume":
		want := engine.RunPlanned
		if cmd == "resume" {
			want = engine.RunInterrupted
		}
		if id, err = pickRun(cmd, words, cwd, want); err != nil {
			return err
		}
		if err := f.restore(id); err != nil {
			return err
		}
	}
	ctx, stop := signalContext()
	defer stop()
	o, err := f.options(cwd)
	if errors.As(err, new(errUsage)) {
		return err
	} else if err != nil {
		// No sandbox: say what else is missing in the same go.
		return engine.Problems(ctx, append([]engine.Need{{Err: err}}, engine.Preflight(ctx, o)...))
	}
	switch cmd {
	case "approve":
		o.Approve = id
	case "resume":
		o.Resume = id
	default:
		o.Task, o.Hunt = strings.TrimSpace(strings.Join(words, " ")), cmd == "hunt"
	}
	warnShadowBinaries()
	return runResult(engine.Run(ctx, o))
}

// pickRun is the run id the user gave, or the latest run of this repository
// in one of the wanted states.
func pickRun(cmd string, words []string, cwd string, states ...string) (string, error) {
	switch len(words) {
	case 0:
		return engine.LatestRun(home(), repoRoot(cwd), states...)
	case 1:
		return words[0], nil
	}
	return "", usagef("give one run id: taskwing %s tw-20261122-143005-a1b2", cmd)
}

// runResult turns a run's outcome into the command's error (and exit code).
func runResult(res *engine.Result, err error) error {
	switch {
	case err == nil && res.Total > 0 && res.Passed < res.Total:
		return errChecksFailed
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		err = errors.New("stopped")
	}
	if res == nil || res.RunDir == "" {
		return err
	}
	if res.Approved {
		err = fmt.Errorf("%w\n  continue: taskwing resume %s", err, res.RunID)
	}
	return fmt.Errorf("%w\n  run log:  %s", err, res.RunDir)
}

// cmdStatus shows the latest or named run (FEATURES C2).
func cmdStatus(args []string) error {
	f := newRunFlags("status")
	words, err := parseAnywhere(f.FlagSet, args)
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	id, err := pickRun("status", words, cwd)
	if err != nil {
		return err
	}
	if err := f.restore(id); err != nil {
		return err
	}
	prov, _ := f.sandbox(cwd, nil) // without one the live sandboxes are not counted
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := engine.InspectRun(ctx, home(), id, prov)
	if err != nil {
		return err
	}
	engine.RenderStatus(os.Stdout, st)
	return nil
}

// cmdDemo previews the live animated swarm board with zero setup or logins.
func cmdDemo(args []string) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	agents := fs.Int("agents", 4, "number of simulated agents (1-24)")
	if _, err := parseAnywhere(fs, args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := engine.RunDemo(ctx, os.Stdout, *agents); err != nil {
		return errors.New("stopped")
	}
	return nil
}

// cmdEngine serves the JSON lines protocol (docs/engine-protocol.md). The
// client picks the repository, the sandbox and the agent for each run; the rest
// comes from the same environment and config as `run`.
func cmdEngine(args []string) error {
	fs := flag.NewFlagSet("engine", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "JSON lines on stdin and stdout")
	maxCards := fs.Int("max-cards", 4, "most pieces")
	keep := fs.Bool("keep", false, "keep sandboxes")
	if _, err := parseAnywhere(fs, args); err != nil {
		return err
	}
	if !*jsonOut {
		return errUsage{"the engine only speaks JSON lines for now: taskwing engine --json"}
	}
	// The client closes stdin to stop; Ctrl-C works too when run by hand.
	ctx, stop := signalContext()
	defer stop()
	start := func(ctx context.Context, c engine.Command) (engine.Options, error) {
		f := newRunFlags("run")
		set := map[string]string{"max-cards": fmt.Sprint(*maxCards), "keep": fmt.Sprint(*keep)}
		if s := strings.ToLower(strings.TrimSpace(c.Sandbox)); s != "" {
			set["provider"] = strings.TrimSuffix(s, " folders") // "Local folders", an older client's label
		}
		if c.Models != "" {
			set["agent"] = c.Models
		}
		for name, v := range set {
			if err := f.Set(name, v); err != nil {
				return engine.Options{}, fmt.Errorf("%s: %w", name, err)
			}
		}
		if strings.TrimSpace(c.Task) == "" {
			return engine.Options{}, errors.New("no task given")
		}
		dir, err := engine.ResolveRepo(ctx, home(), c.Repo)
		if err != nil {
			return engine.Options{}, err
		}
		o, err := f.options(dir)
		if err != nil {
			engine.ReleaseRepo(dir)
			return engine.Options{}, err
		}
		o.Task, o.Out = strings.TrimSpace(c.Task), os.Stderr
		return o, nil
	}
	if err := engine.Serve(ctx, os.Stdin, os.Stdout, versionString(), start); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return errors.New("stopped") // Ctrl-C, not the client closing stdin
	}
	return nil
}

var runIDIn = regexp.MustCompile(`tw-\d{8}-\d{6}-[0-9a-f]{4}`)

// running reports whether name belongs to a run that is still going: its
// sandboxes and refs are in use, not left over.
func running(name string) bool {
	id := runIDIn.FindString(name)
	return id != "" && engine.Running(filepath.Join(home(), "runs", id))
}

// cmdDoctor says what a run here still needs, then lists (and with --clean
// deletes) what earlier runs left behind.
func cmdDoctor(args []string) error {
	f := newRunFlags("doctor")
	clean := f.Bool("clean", false, "delete what is left over")
	if _, err := parseAnywhere(f.FlagSet, args); err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	ready := true
	show := func(what string, err error) {
		if err != nil {
			ready = false
			fmt.Printf("  ✗ %s: %v\n", what, err)
			return
		}
		fmt.Printf("  ✓ %s\n", what)
	}
	fmt.Println("Ready to run here?")
	o, err := f.options(cwd)
	if err != nil {
		show("settings", err)
	}
	for _, n := range engine.Preflight(ctx, o) {
		show(n.What, n.Err)
	}
	if file, cmd := prepareHint(cmp.Or(repoRoot(cwd), cwd)); file != "" {
		fmt.Printf("  ! this repository has a %s: unless what it generates is committed, put this in .taskwing.yaml:  prepare: %s\n", file, cmd)
	}
	for _, p := range shadowBinaries() {
		self, _ := os.Executable()
		fmt.Printf("  ! this is %s, but PATH also has %s, maybe an older one: rm %s && hash -r\n", self, p, shq(p))
	}

	fmt.Println("\nLeft over from earlier runs")
	left := 0
	item := func(line string, remove func() error) {
		left++
		if *clean {
			if err := remove(); err != nil {
				line += "  (delete failed: " + err.Error() + ")"
			} else {
				line += "  deleted"
			}
		}
		fmt.Println("  " + line)
	}
	// Asked again without agents: a wrong --agent must not stop the cleanup.
	if prov, _ := f.sandbox(cwd, nil); prov != nil {
		boxes, err := prov.List(ctx, engine.RunBoxPrefix)
		var missing *exec.Error
		if err != nil && !errors.As(err, &missing) {
			fmt.Printf("  could not list %s sandboxes: %v\n", prov.Name(), err)
		}
		cfg := readConfig()
		for _, b := range boxes {
			// Never a base box, whichever setting names it.
			if b.ID != f.str("boat-base") && b.ID != cfg["boat_base"] && !running(b.Name) {
				item(prov.Name()+" sandbox "+b.ID+"  "+b.Name, func() error { return prov.Destroy(ctx, &b) })
			}
		}
	}
	if root := repoRoot(cwd); root != "" {
		git := func(args ...string) (string, error) {
			out, err := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...).Output()
			return string(out), err
		}
		refs, _ := git("for-each-ref", "--format=%(refname)", engine.AgentRefPrefix)
		for _, r := range strings.Fields(refs) {
			if !running(r) {
				item("agent's work "+r, func() error { _, err := git("update-ref", "-d", r); return err })
			}
		}
		branches, _ := git("for-each-ref", "--format=%(refname:short)", "refs/heads/"+engine.BranchPrefix)
		if bs := strings.Fields(branches); len(bs) > 0 {
			fmt.Printf("  joined branches, always kept (git branch -D deletes them): %s\n", strings.Join(bs, ", "))
		}
	}
	switch {
	case left == 0:
		fmt.Println("  nothing")
	case !*clean:
		fmt.Println("  Delete them: taskwing doctor --clean (an interrupted run can then no longer be resumed)")
	}
	if !ready {
		return errors.New("not ready yet, see ✗ above")
	}
	return nil
}

// shadowBinaries returns other distinct taskwing executables found on PATH.
// Prevents a stale `go install` binary in ~/go/bin from silently shadowing a
// Homebrew install (or vice versa).
func shadowBinaries() []string {
	self, err := os.Executable()
	if err != nil {
		return nil
	}
	return findShadowBinaries(self, os.Getenv("PATH"))
}

func findShadowBinaries(selfPath, pathEnv string) []string {
	if selfPath == "" || pathEnv == "" {
		return nil
	}
	selfReal, err := filepath.EvalSymlinks(selfPath)
	if err != nil {
		selfReal = filepath.Clean(selfPath)
	}
	name := "taskwing"
	if runtime.GOOS == "windows" {
		name = "taskwing.exe"
	}
	seen := map[string]bool{selfReal: true}
	var out []string
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, name)
		st, err := os.Stat(cand)
		if err != nil || st.IsDir() {
			continue
		}
		if runtime.GOOS != "windows" && st.Mode()&0o111 == 0 {
			continue
		}
		real, err := filepath.EvalSymlinks(cand)
		if err != nil {
			real = filepath.Clean(cand)
		}
		if seen[real] {
			continue
		}
		seen[real] = true
		out = append(out, cand)
	}
	return out
}

// warnShadowBinaries tells someone at a terminal that another taskwing is on
// PATH: after an update the old one may still be the one that runs.
func warnShadowBinaries() {
	if st, err := os.Stderr.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return
	}
	self, _ := os.Executable()
	for _, p := range shadowBinaries() {
		fmt.Fprintf(os.Stderr, "! Another taskwing is on PATH (this is %s): rm %s && hash -r\n", self, shq(p))
	}
}
