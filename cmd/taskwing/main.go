// Command taskwing runs one task with several coding agents in sandboxes and
// opens one draft pull request.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
	"github.com/josephgoksu/TaskWing/v2/internal/engine"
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
	defaultLead      = `claude -p --output-format text --allowedTools "Read,Glob,Grep,Bash(git log:*),Bash(git ls-files:*)"`
	defaultExam      = `claude -p --output-format text --allowedTools "Read,Glob,Grep,Write,Edit,Bash"`
	defaultLocal     = `claude -p --dangerously-skip-permissions`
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

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		usage(os.Stderr)
		return exitUsage
	}
	var err error
	switch args[0] {
	case "run":
		err = cmdRun(args[1:], false)
	case "hunt":
		err = cmdRun(args[1:], true)
	case "approve":
		err = cmdApprove(args[1:])
	case "resume":
		err = cmdResume(args[1:])
	case "status":
		err = cmdStatus(args[1:])
	case "setup", "init":
		err = cmdSetup(args[1:])
	case "demo":
		err = cmdDemo(args[1:])
	case "config":
		err = cmdConfig(args[1:])
	case "doctor":
		err = cmdDoctor(args[1:])
	case "engine":
		err = cmdEngine(args[1:])
	case "version", "--version", "-v":
		fmt.Println("taskwing", versionString())
		warnShadowBinariesIfTTY(os.Stderr)
	case "help", "--help", "-h":
		usage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "taskwing: unknown command %q (taskwing help lists them)\n", args[0])
		return exitUsage
	}
	var u errUsage
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		usage(os.Stdout)
		return 0
	case errors.Is(err, errChecksFailed):
		return exitFailed
	case errors.As(err, &u):
		fmt.Fprintln(os.Stderr, "taskwing:", err)
		return exitUsage
	default:
		fmt.Fprintln(os.Stderr, "taskwing:", err)
		return exitError
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `  ╲╲ ╱╱  TaskWing: one task -> a swarm of sandboxed agents -> one tested PR
   ╲▼╱

Quick start
  taskwing setup                           auto-detect boat or Docker and save defaults
  taskwing run "add a /health endpoint"    plan · approve exam · swarm builds · exam · PR
  taskwing demo                            preview the live terminal swarm (no login needed)

Commands
  taskwing run "<task>" [flags]    plan · you approve the exam · agents build · exam · draft PR
  taskwing hunt ["<area>"] [flags] find bugs, prove each with a failing test, fix them
  taskwing approve <run id> [--check "<sentence>"]...
                                   build a plan saved by --plan-only (for coding agents)
  taskwing resume <run id> [flags] finish an interrupted run without re-running completed pieces
  taskwing status [run id]         show the swarm board and derived state of a run
  taskwing setup [--provider docker|boat] [--agent <name>] [--image <base>] [--dry-run]
                                   auto-detect and prepare boat or Docker for this repository (alias: init)
  taskwing demo [--agents <n>]     preview the live animated swarm board in your terminal
  taskwing config [key value]      show or save settings (~/.taskwing/config.json)
  taskwing doctor [--provider boat|docker|local] [--clean]
                                   find (and delete) leftover sandboxes and agent refs
  taskwing engine --json [--max-cards n] [--keep]
                                   the same runs for scripts: JSON lines on stdin and stdout
  taskwing version

Run flags
  --provider boat|docker|local     where agents run (default saved config, or boat)
  --boat-base <id>                 boat box to fork (or taskwing config boat-base <id>)
  --boat-env <name>                boat environment for the forks
  --docker-image <image>           Docker base image (or taskwing config docker-image <image>)
  --agent <name>                   coding agent in each box: `+strings.Join(box.Agents, ", ")+` (default `+box.DefaultAgent+`)
  --model <name>                   agent model (default `+box.DefaultModel+` for claude in boat, else provider default)
  --effort <level>                 agent effort (default `+box.DefaultEffort+` for claude in boat)
  --route <spec>                   per-tier or fleet-mix routing, e.g. 2xclaude:opus-5-5,2xantigravity:gemini-4-neon:high
  --prepare <cmd>                  command run in worker & exam boxes after upload (or set prepare: in .taskwing.yaml)
  --lead-model <name>              model override for the host lead agent (claude -p)
  --exam-model <name>              model override for the host exam writer (claude -p)
  --fast                           fast planning/exam tier (defaults lead & exam models to `+defaultFastModel+`)
  --max-cards <n>                  most agents the lead may plan, or bugs a hunt keeps (default 4)
  --max-repairs <n>                bounded repair rounds on exam failures (default 1; 0 disables)
  --no-resolve                     disable automatic lead conflict resolution at join
  --key-proxy                      force host API key proxy in local mode (always auto-on for docker when keys exist)
  --yes                            do not ask before starting or before the PR
  --plan-only                      stop after the plan and the exam; start later with taskwing approve
  --no-pr                          stop after the exam; keep the joined branch locally
  --keep                           keep the sandboxes after the run

At the plan: y starts, n stops, r asks for a new plan, any other sentence adds a check of your own.
During the build: e + Enter runs the exam now with what the agents have so far.

Exit codes: 0 done, 1 error or stopped, 2 usage, 3 some exam checks failed.
Every environment variable (TASKWING_*) and the agent commands: docs/guide.md
`)
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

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

type providerFlags struct {
	provider, base, boatEnv, dockerImage, agent, model, effort, route *string
}

func addProviderFlags(fs *flag.FlagSet) providerFlags {
	cfg := readConfig()
	defProv := cfg.Provider
	if defProv == "" {
		if cfg.DockerImage != "" && cfg.BoatBase == "" {
			defProv = "docker"
		} else {
			defProv = "boat"
		}
	}
	return providerFlags{
		provider:    fs.String("provider", env("TASKWING_PROVIDER", defProv), "boat, docker or local"),
		base:        fs.String("boat-base", env("TASKWING_BOAT_BASE", cfg.BoatBase), "boat box to fork"),
		boatEnv:     fs.String("boat-env", env("TASKWING_BOAT_ENV", cfg.BoatEnv), "boat environment"),
		dockerImage: fs.String("docker-image", env("TASKWING_DOCKER_IMAGE", cfg.DockerImage), "docker base image"),
		agent:       fs.String("agent", env("TASKWING_AGENT", box.DefaultAgent), "coding agent in each box"),
		model:       fs.String("model", os.Getenv("TASKWING_MODEL"), "agent model"),
		effort:      fs.String("effort", os.Getenv("TASKWING_EFFORT"), "agent effort"),
		route:       fs.String("route", env("TASKWING_ROUTES", cfg.Routes), "per-tier model routing"),
	}
}

func (p providerFlags) router() (engine.Router, error) {
	if p.route == nil || strings.TrimSpace(*p.route) == "" {
		return engine.Router{}, nil
	}
	rt, err := engine.ParseRoutes(*p.route)
	if err != nil {
		return engine.Router{}, errUsage{err.Error()}
	}
	return rt, nil
}

func (p providerFlags) build() (box.Provider, error) {
	agentName := strings.ToLower(strings.TrimSpace(*p.agent))
	if !box.KnownAgent(agentName) {
		return nil, errUsage{fmt.Sprintf("unknown agent %q (use one of: %s)", *p.agent, strings.Join(box.Agents, ", "))}
	}
	switch strings.ToLower(strings.TrimSpace(*p.provider)) {
	case "boat":
		return &box.Boat{Bin: env("TASKWING_BOAT_BIN", "boat"), Base: *p.base, Environment: *p.boatEnv, Agent: agentName, Model: *p.model, Effort: *p.effort}, nil
	case "docker":
		img := strings.TrimSpace(*p.dockerImage)
		if img == "" {
			if cwd, err := os.Getwd(); err == nil {
				img, _ = box.DetectImage(cwd)
			}
		}
		return &box.Docker{Bin: env("TASKWING_DOCKER_BIN", "docker"), Image: img}, nil
	case "local":
		// Local agents are a shell command on this machine, not a boat agent.
		if agentName != box.DefaultAgent && os.Getenv("TASKWING_LOCAL_AGENT") == "" {
			return nil, errUsage{fmt.Sprintf("agent %s runs only in boat or docker; for local folders set TASKWING_LOCAL_AGENT to the %s command (prompt on stdin, see docs/guide.md)", agentName, agentName)}
		}
		return &box.Local{Root: filepath.Join(home(), "boxes"), AgentCmd: env("TASKWING_LOCAL_AGENT", defaultLocal)}, nil
	}
	return nil, errUsage{fmt.Sprintf("unknown provider %q (use boat, docker or local)", *p.provider)}
}

// withClaudeModel appends --model <m> to a claude -p host command when model
// is non-empty and the command doesn't already specify --model.
func withClaudeModel(cmd, model string) string {
	model = strings.TrimSpace(model)
	if model == "" || !strings.HasPrefix(strings.TrimSpace(cmd), "claude ") || strings.Contains(cmd, "--model") {
		return cmd
	}
	return cmd + " --model '" + strings.ReplaceAll(model, "'", `'\''`) + "'"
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
			fmt.Fprintln(os.Stderr, "\nStopping: cleaning up sandboxes. Press Ctrl-C again to quit at once.")
			signal.Stop(sig) // a second Ctrl-C kills the process
			cancel()
		case <-done:
		}
	}()
	return ctx, func() { close(done); signal.Stop(sig); cancel() }
}

var errStopped = errors.New("stopped; every sandbox was cleaned up")

func cmdRun(args []string, hunt bool) error {
	name := "run"
	if hunt {
		name = "hunt"
	}
	cfg := readConfig()
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	pf := addProviderFlags(fs)
	maxCards := fs.Int("max-cards", 4, "most pieces")
	maxRepairs := fs.Int("max-repairs", 1, "bounded repair rounds on exam failures")
	noResolve := fs.Bool("no-resolve", false, "disable lead conflict resolution at join")
	leadModel := fs.String("lead-model", env("TASKWING_LEAD_MODEL", cfg.LeadModel), "host lead model")
	examModel := fs.String("exam-model", env("TASKWING_EXAM_MODEL", cfg.ExamModel), "host exam model")
	fast := fs.Bool("fast", false, "fast planning/exam tier")
	useProxy := fs.Bool("key-proxy", false, "force host API key proxy")
	prepare := fs.String("prepare", os.Getenv("TASKWING_PREPARE"), "command run in boxes after upload (overrides .taskwing.yaml)")
	yes := fs.Bool("yes", false, "do not ask")
	planOnly := fs.Bool("plan-only", false, "stop after the plan and the exam")
	noPR := fs.Bool("no-pr", false, "no pull request")
	keep := fs.Bool("keep", false, "keep sandboxes")
	words, err := parseAnywhere(fs, args)
	if err != nil {
		return err
	}
	task := strings.TrimSpace(strings.Join(words, " "))
	if task == "" && !hunt {
		return errUsage{`give the task in quotes: taskwing run "add a retry schedule to failed payments"`}
	}
	prov, err := pf.build()
	if err != nil {
		return err
	}
	router, err := pf.router()
	if err != nil {
		return err
	}
	lm, em := *leadModel, *examModel
	if *fast {
		if lm == "" {
			lm = defaultFastModel
		}
		if em == "" {
			em = defaultFastModel
		}
	}
	leadCmd := withClaudeModel(env("TASKWING_LEAD_CMD", defaultLead), lm)
	examCmd := withClaudeModel(env("TASKWING_EXAM_CMD", defaultExam), em)
	huntCmd := withClaudeModel(env("TASKWING_HUNT_CMD", env("TASKWING_EXAM_CMD", defaultExam)), em)

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	warnShadowBinariesIfTTY(os.Stderr)
	res, err := engine.Run(ctx, engine.Options{
		Task:             task,
		Dir:              cwd,
		Provider:         prov,
		Home:             home(),
		LeadCmd:          leadCmd,
		ExamCmd:          examCmd,
		HuntCmd:          huntCmd,
		Hunt:             hunt,
		Router:           router,
		MaxCards:         *maxCards,
		MaxRepairs:       *maxRepairs,
		ResolveConflicts: !*noResolve,
		UseProxy:         *useProxy,
		PrepareCmd:       *prepare,
		Yes:              *yes,
		PlanOnly:         *planOnly,
		NoPR:             *noPR,
		Keep:             *keep,
		Out:              os.Stdout,
		In:               os.Stdin,
	})
	return runResult(res, err)
}

// stringList is a flag that may be given more than once.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, "; ") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// cmdApprove builds a plan that `taskwing run --plan-only` saved, after the
// user approved it. A coding agent uses it: its shell cannot answer the
// prompt of a plain run, so it shows the user the plan and runs this on a yes.
func cmdApprove(args []string) error {
	cfg := readConfig()
	fs := flag.NewFlagSet("approve", flag.ContinueOnError)
	pf := addProviderFlags(fs)
	var checks stringList
	fs.Var(&checks, "check", "a check of your own (repeat for more)")
	maxRepairs := fs.Int("max-repairs", 1, "bounded repair rounds on exam failures")
	noResolve := fs.Bool("no-resolve", false, "disable lead conflict resolution at join")
	examModel := fs.String("exam-model", env("TASKWING_EXAM_MODEL", cfg.ExamModel), "host exam model")
	fast := fs.Bool("fast", false, "fast exam tier")
	useProxy := fs.Bool("key-proxy", false, "force host API key proxy")
	prepare := fs.String("prepare", os.Getenv("TASKWING_PREPARE"), "command run in boxes after upload (overrides .taskwing.yaml)")
	yes := fs.Bool("yes", false, "open the PR even when checks fail")
	noPR := fs.Bool("no-pr", false, "no pull request")
	keep := fs.Bool("keep", false, "keep sandboxes")
	words, err := parseAnywhere(fs, args)
	if err != nil {
		return err
	}
	if len(words) != 1 {
		return errUsage{"give the run id from taskwing run --plan-only: taskwing approve tw-20261122-143005-a1b2"}
	}
	prov, err := pf.build()
	if err != nil {
		return err
	}
	router, err := pf.router()
	if err != nil {
		return err
	}
	em := *examModel
	if *fast && em == "" {
		em = defaultFastModel
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	warnShadowBinariesIfTTY(os.Stderr)
	res, err := engine.Run(ctx, engine.Options{
		Approve:          words[0],
		Checks:           checks,
		Dir:              cwd,
		Provider:         prov,
		Home:             home(),
		ExamCmd:          withClaudeModel(env("TASKWING_EXAM_CMD", defaultExam), em),
		Router:           router,
		MaxRepairs:       *maxRepairs,
		ResolveConflicts: !*noResolve,
		UseProxy:         *useProxy,
		PrepareCmd:       *prepare,
		Yes:              *yes,
		NoPR:             *noPR,
		Keep:             *keep,
		Out:              os.Stdout,
		In:               os.Stdin,
	})
	return runResult(res, err)
}

// cmdResume continues an interrupted run without redoing completed pieces (FEATURES R10).
func cmdResume(args []string) error {
	cfg := readConfig()
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	pf := addProviderFlags(fs)
	maxRepairs := fs.Int("max-repairs", 1, "bounded repair rounds on exam failures")
	noResolve := fs.Bool("no-resolve", false, "disable lead conflict resolution at join")
	examModel := fs.String("exam-model", env("TASKWING_EXAM_MODEL", cfg.ExamModel), "host exam model")
	useProxy := fs.Bool("key-proxy", false, "force host API key proxy")
	prepare := fs.String("prepare", os.Getenv("TASKWING_PREPARE"), "command run in boxes after upload (overrides .taskwing.yaml)")
	yes := fs.Bool("yes", false, "open the PR even when checks fail")
	noPR := fs.Bool("no-pr", false, "no pull request")
	keep := fs.Bool("keep", false, "keep sandboxes")
	words, err := parseAnywhere(fs, args)
	if err != nil {
		return err
	}
	var id string
	if len(words) == 0 {
		id, err = engine.LatestRunID(home())
		if err != nil {
			return err
		}
	} else if len(words) == 1 {
		id = words[0]
	} else {
		return errUsage{"usage: taskwing resume [run id] [flags]"}
	}
	prov, err := pf.build()
	if err != nil {
		return err
	}
	router, err := pf.router()
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	warnShadowBinariesIfTTY(os.Stderr)
	res, err := engine.Run(ctx, engine.Options{
		Resume:           id,
		Dir:              cwd,
		Provider:         prov,
		Home:             home(),
		ExamCmd:          withClaudeModel(env("TASKWING_EXAM_CMD", defaultExam), *examModel),
		Router:           router,
		MaxRepairs:       *maxRepairs,
		ResolveConflicts: !*noResolve,
		UseProxy:         *useProxy,
		PrepareCmd:       *prepare,
		Yes:              *yes,
		NoPR:             *noPR,
		Keep:             *keep,
		Out:              os.Stdout,
		In:               os.Stdin,
	})
	return runResult(res, err)
}

// cmdStatus prints the derived status of the latest or named run (FEATURES C2).
func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	pf := addProviderFlags(fs)
	words, err := parseAnywhere(fs, args)
	if err != nil {
		return err
	}
	if len(words) > 1 {
		return errUsage{"usage: taskwing status [run id]"}
	}
	id := ""
	if len(words) == 1 {
		id = words[0]
	}
	*pf.agent = box.DefaultAgent
	prov, _ := pf.build()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := engine.InspectRun(ctx, home(), id, "", prov)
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
	ctx, stop := signalContext()
	defer stop()
	return engine.RunDemo(ctx, os.Stdout, *agents)
}

// runResult turns a run's outcome into the command's error (and exit code).
func runResult(res *engine.Result, err error) error {
	if errors.Is(err, context.Canceled) {
		err = errStopped
	}
	if err != nil {
		if res != nil && res.RunDir != "" {
			return fmt.Errorf("%v\n  run log: %s", err, res.RunDir)
		}
		return err
	}
	if res.Total > 0 && res.Passed < res.Total {
		return errChecksFailed
	}
	return nil
}

// cmdEngine serves the JSON lines protocol (docs/engine-protocol.md). The
// client picks the repository, the sandbox and the models for each run; the
// commands and boat settings come from the same environment and config as `run`.
func cmdEngine(args []string) error {
	fs := flag.NewFlagSet("engine", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "JSON lines on stdin and stdout")
	maxCards := fs.Int("max-cards", 4, "most pieces")
	keep := fs.Bool("keep", false, "keep sandboxes")
	if _, err := parseAnywhere(fs, args); err != nil {
		return err
	}
	if !*jsonOut {
		return errors.New("the engine only speaks JSON lines for now: taskwing engine --json")
	}
	// The client closes stdin to stop; Ctrl-C works too when run by hand.
	ctx, stop := signalContext()
	defer stop()
	h := home()
	start := func(ctx context.Context, c engine.Command) (engine.Options, error) {
		if strings.TrimSpace(c.Task) == "" {
			return engine.Options{}, errors.New("no task given")
		}
		// Canonical values are lower case; the desktop app's labels
		// ("Claude", "Local folders") are still accepted.
		agent := strings.ToLower(strings.TrimSpace(c.Models))
		if agent == "" {
			agent = strings.ToLower(env("TASKWING_AGENT", box.DefaultAgent))
		}
		if !box.KnownAgent(agent) {
			return engine.Options{}, fmt.Errorf("%s is not ready yet: use one agent for every box, one of %s", c.Models, strings.Join(box.Agents, ", "))
		}
		provider := "boat"
		switch strings.ToLower(c.Sandbox) {
		case "", "boat":
		case "docker":
			provider = "docker"
		case "local", "local folders":
			provider = "local"
		default:
			return engine.Options{}, fmt.Errorf("unknown sandbox %q (use boat, docker or local)", c.Sandbox)
		}
		pf := addProviderFlags(flag.NewFlagSet("engine run", flag.ContinueOnError))
		*pf.provider = provider
		*pf.agent = agent
		prov, err := pf.build()
		if err != nil {
			return engine.Options{}, err
		}
		dir, err := engine.ResolveRepo(ctx, h, c.Repo)
		if err != nil {
			return engine.Options{}, err
		}
		return engine.Options{
			Task:     strings.TrimSpace(c.Task),
			Dir:      dir,
			Provider: prov,
			Home:     h,
			LeadCmd:  env("TASKWING_LEAD_CMD", defaultLead),
			ExamCmd:  env("TASKWING_EXAM_CMD", defaultExam),
			MaxCards: *maxCards,
			Keep:     *keep,
			Out:      os.Stderr,
		}, nil
	}
	if err := engine.Serve(ctx, os.Stdin, os.Stdout, versionString(), start); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return errStopped // Ctrl-C, not the client closing stdin
	}
	return nil
}

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	pf := addProviderFlags(fs)
	clean := fs.Bool("clean", false, "delete what is found")
	if _, err := parseAnywhere(fs, args); err != nil {
		return err
	}
	// Doctor starts no agent: an agent setting it cannot use (a typo in
	// TASKWING_AGENT, or codex with --provider local) must not stop the cleanup.
	*pf.agent = box.DefaultAgent
	prov, err := pf.build()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	cfg := readConfig()
	all, err := prov.List(ctx, engine.RunBoxPrefix)
	var boxes []box.Box
	for _, b := range all {
		// Never a base box: the flag's, the environment's or the saved one,
		// since --boat-base can name a different box than the others.
		if b.ID != *pf.base && b.ID != os.Getenv("TASKWING_BOAT_BASE") && b.ID != cfg.BoatBase {
			boxes = append(boxes, b)
		}
	}
	var missing *exec.Error
	if errors.As(err, &missing) {
		fmt.Printf("%s: not installed, nothing to check\n", prov.Name())
	} else if err != nil {
		fmt.Printf("%s sandboxes: could not list (%v)\n", prov.Name(), err)
	} else if len(boxes) == 0 {
		fmt.Printf("%s sandboxes: none left over\n", prov.Name())
	} else {
		fmt.Printf("%s sandboxes left over: %d\n", prov.Name(), len(boxes))
		for _, b := range boxes {
			line := "  " + b.ID + "  " + b.Name
			if *clean {
				if err := prov.Destroy(ctx, &b); err != nil {
					line += "  (delete failed: " + err.Error() + ")"
				} else {
					line += "  deleted"
				}
			}
			fmt.Println(line)
		}
	}

	if out, err := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel").Output(); err == nil {
		root := strings.TrimSpace(string(out))
		_ = exec.CommandContext(ctx, "git", "-C", root, "worktree", "prune").Run()
		refs, _ := exec.CommandContext(ctx, "git", "-C", root, "for-each-ref", "--format=%(refname)", engine.AgentRefPrefix).Output()
		branches, _ := exec.CommandContext(ctx, "git", "-C", root, "for-each-ref", "--format=%(refname:short)", "refs/heads/"+engine.BranchPrefix).Output()
		list := strings.Fields(string(refs))
		fmt.Printf("agent refs in this repository: %d\n", len(list))
		for _, r := range list {
			line := "  " + r
			if *clean {
				if err := exec.CommandContext(ctx, "git", "-C", root, "update-ref", "-d", r).Run(); err == nil {
					line += "  deleted"
				}
			}
			fmt.Println(line)
		}
		if bs := strings.Fields(string(branches)); len(bs) > 0 {
			fmt.Printf("joined branches (kept; delete with git branch -D): %s\n", strings.Join(bs, ", "))
		}
	}
	if !*clean {
		fmt.Println("Run with --clean to delete the sandboxes and agent refs above.")
	}
	if shadows := shadowBinaries(); len(shadows) > 0 {
		self, _ := os.Executable()
		fmt.Printf("\n! Duplicate taskwing binaries on PATH (running %s):\n", self)
		for _, p := range shadows {
			fmt.Printf("  %s\n", p)
		}
		fmt.Printf("  Remove stale copies to prevent version shadowing: rm %s && hash -r\n", strings.Join(shadows, " "))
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

func warnShadowBinaries(w io.Writer) {
	shadows := shadowBinaries()
	if len(shadows) == 0 {
		return
	}
	self, _ := os.Executable()
	fmt.Fprintf(w, "\n! Another taskwing binary is on PATH (running %s): %s\n", self, strings.Join(shadows, ", "))
	fmt.Fprintf(w, "  Remove stale copies to avoid version shadowing: rm %s && hash -r\n", strings.Join(shadows, " "))
}

func warnShadowBinariesIfTTY(w *os.File) {
	if st, err := w.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
		warnShadowBinaries(w)
	}
}

// config is ~/.taskwing/config.json: settings the user would otherwise export.
type config struct {
	Provider    string `json:"provider,omitempty"`
	BoatBase    string `json:"boat_base,omitempty"`
	BoatEnv     string `json:"boat_env,omitempty"`
	DockerImage string `json:"docker_image,omitempty"`
	Routes      string `json:"routes,omitempty"`
	LeadModel   string `json:"lead_model,omitempty"`
	ExamModel   string `json:"exam_model,omitempty"`
}

func configPath() string { return filepath.Join(home(), "config.json") }

func readConfig() config {
	var c config
	if b, err := os.ReadFile(configPath()); err == nil {
		if err := json.Unmarshal(b, &c); err != nil {
			fmt.Fprintf(os.Stderr, "taskwing: ignoring %s: %v\n", configPath(), err)
		}
	}
	return c
}

func saveConfigField(key, val string) error {
	c := readConfig()
	val = strings.TrimSpace(val)
	switch key {
	case "boat-base":
		c.BoatBase = val
	case "boat-env":
		c.BoatEnv = val
	case "docker-image":
		c.DockerImage = val
	case "provider":
		c.Provider = val
	case "routes":
		c.Routes = val
	case "lead-model":
		c.LeadModel = val
	case "exam-model":
		c.ExamModel = val
	default:
		return errUsage{"usage: taskwing config [boat-base|boat-env|docker-image|provider|routes|lead-model|exam-model <value>]"}
	}
	if err := os.MkdirAll(home(), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(configPath(), append(b, '\n'), 0o600)
}

func cmdConfig(args []string) error {
	switch {
	case len(args) == 0:
		c := readConfig()
		show := func(v, def string) string {
			if v != "" {
				return v
			}
			return def
		}
		fmt.Printf("provider      %s\n", show(c.Provider, "(default: boat)"))
		fmt.Printf("boat-base     %s\n", show(c.BoatBase, "—"))
		fmt.Printf("boat-env      %s\n", show(c.BoatEnv, "—"))
		fmt.Printf("docker-image  %s\n", show(c.DockerImage, "(auto-detect)"))
		fmt.Printf("routes        %s\n", show(c.Routes, "—"))
		fmt.Printf("lead-model    %s\n", show(c.LeadModel, "(default)"))
		fmt.Printf("exam-model    %s\n", show(c.ExamModel, "(default)"))
		fmt.Printf("  (%s)\n", configPath())
		return nil
	case len(args) == 2:
		if err := saveConfigField(args[0], args[1]); err != nil {
			return err
		}
		fmt.Println("saved:", configPath())
		return nil
	default:
		return errUsage{"usage: taskwing config [boat-base|boat-env|docker-image|provider|routes|lead-model|exam-model <value>]"}
	}
}
