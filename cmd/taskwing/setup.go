package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
	"github.com/josephgoksu/TaskWing/v2/internal/engine"
	"github.com/josephgoksu/TaskWing/v2/internal/proxy"
)

// settings are the defaults a user can save: a flag wins over the environment
// (TASKWING_BOAT_BASE for boat-base), which wins over ~/.taskwing/config.json.
var settings = []struct{ key, unset string }{
	{"provider", "(the one that is set up)"},
	{"agent", "(" + box.DefaultAgent + ")"},
	{"model", "(the agent's own)"},
	{"effort", "(the agent's own)"},
	{"routes", "(one agent for every piece)"},
	{"max-concurrent", "(unlimited)"},
	{"stall-timeout", "(10m)"},
	{"lead-agent", "(claude)"},
	{"lead-model", "(the agent's own)"},
	{"exam-model", "(the agent's own)"},
	{"boat-base", "(taskwing setup makes one)"},
	{"boat-env", "—"},
	{"docker-image", "(built for each repository)"},
}

// config is ~/.taskwing/config.json, with underscores in its keys.
type config map[string]string

func (c config) get(key string) string {
	key = strings.ReplaceAll(key, "-", "_")
	return env("TASKWING_"+strings.ToUpper(key), c[key])
}

func configPath() string { return filepath.Join(home(), "config.json") }

// loadConfig reads config.json. A missing file is an empty config; a file
// that cannot be read or parsed is an error, so that nothing overwrites it.
func loadConfig() (config, error) {
	b, err := os.ReadFile(configPath())
	if errors.Is(err, os.ErrNotExist) {
		return config{}, nil
	}
	if err == nil {
		var c config
		if err = json.Unmarshal(b, &c); err == nil {
			if c == nil {
				c = config{}
			}
			return c, nil
		}
	}
	return nil, fmt.Errorf("cannot read %s: %w (fix or delete the file)", configPath(), err)
}

// readConfig is loadConfig for callers that only read: a damaged file is
// reported and ignored.
func readConfig() config {
	c, err := loadConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "taskwing: ignoring the settings: %v\n", err)
		return config{}
	}
	return c
}

// saveConfig checks and saves one setting; an empty value removes it.
func saveConfig(key, val string) error {
	val = strings.TrimSpace(val)
	if key == "provider" || key == "agent" {
		val = strings.ToLower(val)
	}
	_, routesErr := engine.ParseRoutes(val)
	switch {
	case !slices.ContainsFunc(settings, func(s struct{ key, unset string }) bool { return s.key == key }):
		return usagef("unknown setting %q (taskwing config lists them)", key)
	case val == "":
	case key == "provider" && !slices.Contains([]string{"boat", "docker", "local"}, val):
		return usagef("unknown provider %q (use boat, docker or local)", val)
	case key == "agent" && !box.KnownAgent(val):
		return usagef("unknown agent %q (use one of: %s)", val, strings.Join(box.Agents, ", "))
	case key == "lead-agent" && !box.KnownAgent(val):
		return usagef("unknown lead-agent %q (use one of: %s)", val, strings.Join(box.Agents, ", "))
	case key == "routes" && routesErr != nil:
		return errUsage{routesErr.Error()}
	case key == "max-concurrent":
		if _, err := engine.ParseMaxConcurrent(val); err != nil {
			return errUsage{err.Error()}
		}
	case key == "stall-timeout":
		if d, err := time.ParseDuration(val); err != nil || d < 0 {
			return usagef("invalid stall-timeout %q (use a duration like 10m or 5m)", val)
		}
	}
	c, err := loadConfig()
	if err != nil {
		return err
	}
	c[strings.ReplaceAll(key, "-", "_")] = val
	if val == "" {
		delete(c, strings.ReplaceAll(key, "-", "_"))
	}
	if err := os.MkdirAll(home(), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(configPath(), append(b, '\n'), 0o600)
}

func cmdConfig(args []string) error {
	switch len(args) {
	case 0:
		c := readConfig()
		for _, s := range settings {
			fmt.Printf("%-13s %s\n", s.key, cmp.Or(c.get(s.key), s.unset))
		}
		fmt.Printf("\nChange one: taskwing config <key> <value>   (saved in %s)\n", configPath())
		return nil
	case 2:
		if err := saveConfig(args[0], args[1]); err != nil {
			return err
		}
		fmt.Println("saved:", configPath())
		return nil
	}
	return errUsage{"usage: taskwing config [<key> <value>]"}
}

// cmdSetup prepares a sandbox provider and saves it as the default (FEATURES
// S8, C6): the base box for boat, this repository's image for Docker.
func cmdSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	provider := fs.String("provider", "", "boat or docker; found if omitted")
	agent := fs.String("agent", "", "coding agent to use")
	dryRun := fs.Bool("dry-run", false, "say what would be done, and do nothing")
	if _, err := parseAnywhere(fs, args); err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ag := strings.ToLower(strings.TrimSpace(cmp.Or(*agent, cfg.get("agent"), box.DefaultAgent)))
	if !box.KnownAgent(ag) {
		return usagef("unknown agent %q (use one of: %s)", ag, strings.Join(box.Agents, ", "))
	}
	agents := []string{ag}
	if rt, err := engine.ParseRoutes(cfg.get("routes")); err == nil {
		agents = rt.Agents(ag)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	boat := &box.Boat{Bin: env("TASKWING_BOAT_BIN", "boat"), Base: cfg.get("boat-base")}
	docker := &box.Docker{Bin: env("TASKWING_DOCKER_BIN", "docker")}
	docker.Image, docker.Dockerfile = box.RepoImage(cmp.Or(repoRoot(cwd), cwd), agents)

	chosen := strings.ToLower(strings.TrimSpace(*provider))
	if p := cfg.get("provider"); chosen == "" && p != "local" {
		chosen = p
	}
	if chosen == "" {
		switch {
		case misfit(boat, agents) == "" && exec.CommandContext(ctx, boat.Bin, "whoami").Run() == nil:
			chosen = "boat"
		case misfit(docker, agents) == "" && docker.Check(ctx) == nil:
			chosen = "docker"
		default:
			return errors.New("found neither: sign in to boat (https://boat.dev), or start Docker, then run taskwing setup again")
		}
		fmt.Printf("Found %s.\n", chosen)
	}
	prov, ok := map[string]box.Provider{"boat": boat, "docker": docker}[chosen]
	if !ok {
		return usagef("setup prepares boat or docker, not %q", chosen)
	}
	if a := misfit(prov, agents); a != "" {
		return usagef("%s does not run in %s (use one of: %s)", a, chosen, strings.Join(prov.Agents(), ", "))
	}
	saves := map[string]string{"provider": chosen}
	if *agent != "" {
		saves["agent"] = ag
	}
	switch {
	case *dryRun && chosen == "boat":
		fmt.Printf("Would make the boat environment %q (agent logins only: no GitHub, no secrets), a stopped base box in it, and save both in %s\n", box.SetupEnv, configPath())
		return nil
	case *dryRun:
		fmt.Printf("# Would build %s from:\n%s", docker.Image, docker.Dockerfile)
		return nil
	case chosen == "boat":
		base, err := boat.Setup(ctx, os.Stdout)
		if err != nil {
			return err
		}
		saves["boat-env"], saves["boat-base"] = box.SetupEnv, base
	default:
		// Before the image: without a key the minutes it takes are for nothing.
		keys, _ := proxy.KeysFromEnv()
		for _, a := range agents {
			if err := proxy.NeedKey(a, keys); err != nil {
				return err
			}
		}
		if err := docker.Check(ctx); err != nil {
			return err
		}
		if err := docker.Prepare(ctx, os.Stdout); err != nil {
			return err
		}
	}
	for key, val := range saves {
		if err := saveConfig(key, val); err != nil {
			return err
		}
	}
	fmt.Printf("\n%s is ready and saved as your default.\nNext: taskwing run \"<what you want built>\"\n", chosen)
	return nil
}

// prepareHint names a code generator's config in the repository and the
// command that runs it: a fresh sandbox has no generated files.
func prepareHint(root string) (file, cmd string) {
	for _, name := range []string{".taskwing.yaml", ".taskwing.yml"} {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil {
			return "", ""
		}
	}
	for _, g := range [][2]string{
		{"buf.gen.yaml", "buf generate"},
		{"prisma/schema.prisma", "npx prisma generate"},
		{"sqlc.yaml", "sqlc generate"},
		{"sqlc.yml", "sqlc generate"},
	} {
		if _, err := os.Stat(filepath.Join(root, g[0])); err == nil {
			return g[0], g[1]
		}
	}
	return "", ""
}
