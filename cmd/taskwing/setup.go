package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// cmdSetup prepares a sandbox base for the current repository (FEATURES S8, C6).
// For Docker (default), it detects the repo toolchain, generates a clean
// Dockerfile with git, bash and the selected agent CLI, builds the base image
// and saves docker_image in ~/.taskwing/config.json.
func cmdSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	provider := fs.String("provider", "", "sandbox provider to set up (docker or boat; auto-detected if omitted)")
	agentName := fs.String("agent", box.DefaultAgent, "coding agent CLI to install in the base image")
	baseImg := fs.String("image", "", "base OCI image (auto-detected from repo if empty)")
	dryRun := fs.Bool("dry-run", false, "print the setup plan without building")
	if _, err := parseAnywhere(fs, args); err != nil {
		return err
	}
	ag := strings.ToLower(strings.TrimSpace(*agentName))
	if !box.KnownAgent(ag) {
		return errUsage{fmt.Sprintf("unknown agent %q (use one of: %s)", *agentName, strings.Join(box.Agents, ", "))}
	}

	chosen := strings.ToLower(strings.TrimSpace(*provider))
	if chosen == "" {
		var reason string
		chosen, reason = autoDetectProvider()
		if chosen == "" {
			return errors.New("could not find a running sandbox provider.\n" +
				"  Option 1 (cloud sandboxes): install boat from https://boat.dev, log in, then run: taskwing setup\n" +
				"  Option 2 (local containers): start Docker Desktop, then run: taskwing setup --provider docker\n" +
				"  Option 3 (try right now, no sandbox): taskwing run \"<your task>\" --provider local --no-pr")
		}
		fmt.Printf("Auto-selected provider: %s (%s)\n", chosen, reason)
	}

	switch chosen {
	case "boat":
		boatBin := env("TASKWING_BOAT_BIN", "boat")
		if _, err := exec.LookPath(boatBin); err != nil {
			return errors.New("boat CLI not found on PATH; install it from https://boat.dev first")
		}
		envName := "tw-agents"
		if *dryRun {
			fmt.Printf("# Boat setup plan:\n# 1. Ensure environment %q (agents credentials only; GitHub/secrets/boat creds off)\n# 2. Create or reuse a stopped base box on %q\n# 3. Save provider=boat, boat-env=%s, boat-base=<id> in %s\n", envName, envName, envName, configPath())
			return nil
		}
		// Ensure tw-agents environment exists (or create it safely).
		if err := exec.Command(boatBin, "env", "info", envName).Run(); err != nil {
			fmt.Printf("Creating clean boat environment %q (agent logins only, no GitHub/secrets)...\n", envName)
			if out, cerr := exec.Command(boatBin, "env", "new", envName).CombinedOutput(); cerr != nil {
				return fmt.Errorf("boat env new %s: %w (%s)", envName, cerr, strings.TrimSpace(string(out)))
			}
			_ = exec.Command(boatBin, "env", "set", envName, "--agents-credentials=true", "--github=false", "--secrets=false").Run()
		} else {
			fmt.Printf("Using existing boat environment %q.\n", envName)
		}
		// Reuse existing configured base box if still present, else find or create one.
		cfg := readConfig()
		baseID := cfg.BoatBase
		if baseID != "" && exec.Command(boatBin, "info", baseID).Run() == nil {
			fmt.Printf("Keeping existing boat base box %s.\n", baseID)
		} else {
			fmt.Printf("Creating new boat base box on %q...\n", envName)
			out, cerr := exec.Command(boatBin, "new", "--environment", envName, "--name", "tw-agents-base", "--wait", "--json").CombinedOutput()
			if cerr != nil {
				return fmt.Errorf("boat new failed: %w (%s)", cerr, strings.TrimSpace(string(out)))
			}
			for _, line := range strings.Split(string(out), "\n") {
				var ev struct {
					ID string `json:"id"`
				}
				if json.Unmarshal([]byte(line), &ev) == nil && strings.HasPrefix(ev.ID, "bx_") {
					baseID = ev.ID
				}
			}
			if baseID == "" {
				return fmt.Errorf("boat new returned no box id")
			}
			fmt.Printf("Stopping base box %s to snapshot it for fast forks...\n", baseID)
			if out, serr := exec.Command(boatBin, "stop", baseID).CombinedOutput(); serr != nil {
				return fmt.Errorf("boat stop %s: %w (%s)", baseID, serr, strings.TrimSpace(string(out)))
			}
		}
		_ = saveConfigField("provider", "boat")
		_ = saveConfigField("boat-env", envName)
		if err := saveConfigField("boat-base", baseID); err != nil {
			return err
		}
		fmt.Printf("\nReady! Saved provider=boat, boat-env=%s, boat-base=%s in %s\n", envName, baseID, configPath())
		printPrepareHint()
		warnShadowBinaries(os.Stderr)
		fmt.Println("From now on, run any task with zero flags:")
		fmt.Println(`  taskwing run "<your task>"`)
		return nil

	case "docker":
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		root := cwd
		if out, gerr := exec.Command("git", "rev-parse", "--show-toplevel").Output(); gerr == nil {
			root = strings.TrimSpace(string(out))
		}
		detected, stack := box.DetectImage(root)
		img := strings.TrimSpace(*baseImg)
		if img == "" {
			img = detected
		}
		repoSlug := sanitizeTag(filepath.Base(root))
		tag := fmt.Sprintf("taskwing-base:%s-%s", repoSlug, ag)
		df := dockerBasefile(img, stack, ag)
		if *dryRun {
			fmt.Printf("# Target image: %s (detected stack: %s)\n%s", tag, stack, df)
			return nil
		}
		dockerBin := env("TASKWING_DOCKER_BIN", "docker")
		if _, err := exec.LookPath(dockerBin); err != nil {
			return fmt.Errorf("docker CLI not found on PATH; install Docker or run with --dry-run")
		}
		tmpDir, err := os.MkdirTemp("", "taskwing-setup-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmpDir)
		dfPath := filepath.Join(tmpDir, "Dockerfile")
		if err := os.WriteFile(dfPath, []byte(df), 0o600); err != nil {
			return err
		}
		fmt.Printf("Building %s (base: %s, stack: %s, agent: %s)...\n", tag, img, stack, ag)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, dockerBin, "build", "-t", tag, "-f", dfPath, tmpDir)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("docker build failed: %w", err)
		}
		_ = saveConfigField("provider", "docker")
		if err := saveConfigField("docker-image", tag); err != nil {
			return err
		}
		fmt.Printf("\nReady! Saved provider=docker, docker-image=%s in %s\n", tag, configPath())
		printPrepareHint()
		warnShadowBinaries(os.Stderr)
		fmt.Println("From now on, run any task with zero flags:")
		fmt.Println(`  taskwing run "<your task>"`)
		return nil

	default:
		return errUsage{fmt.Sprintf("unknown provider %q (use docker or boat)", chosen)}
	}
}

// autoDetectProvider picks the best ready sandbox provider when --provider is
// omitted: existing configured provider, logged-in boat CLI, or running Docker.
func autoDetectProvider() (string, string) {
	cfg := readConfig()
	if cfg.Provider == "boat" || cfg.Provider == "docker" {
		return cfg.Provider, "from " + configPath()
	}
	boatBin := env("TASKWING_BOAT_BIN", "boat")
	if _, err := exec.LookPath(boatBin); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if exec.CommandContext(ctx, boatBin, "whoami").Run() == nil {
			return "boat", "boat CLI is signed in"
		}
	}
	dockerBin := env("TASKWING_DOCKER_BIN", "docker")
	if _, err := exec.LookPath(dockerBin); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if exec.CommandContext(ctx, dockerBin, "info").Run() == nil {
			return "docker", "Docker daemon is running"
		}
	}
	return "", ""
}

// printPrepareHint checks whether the current repo uses common codegen tools
// without a .taskwing.yaml and prints a one-line tip for sandbox bootstrap.
func printPrepareHint() {
	cwd, err := os.Getwd()
	if err != nil {
		return
	}
	root := cwd
	if out, gerr := exec.Command("git", "rev-parse", "--show-toplevel").Output(); gerr == nil {
		root = strings.TrimSpace(string(out))
	}
	if _, err := os.Stat(filepath.Join(root, ".taskwing.yaml")); err == nil {
		return
	}
	if hint := detectPrepareHint(root); hint != "" {
		fmt.Printf("Tip: detected %s. Add a .taskwing.yaml with `prepare: %s` so sandboxes run codegen automatically.\n", hint, suggestedPrepareCmd(hint))
	}
}

func detectPrepareHint(root string) string {
	for _, f := range []string{"buf.gen.yaml", "prisma/schema.prisma", "sqlc.yaml", "sqlc.yml"} {
		if _, err := os.Stat(filepath.Join(root, f)); err == nil {
			return f
		}
	}
	return ""
}

func suggestedPrepareCmd(marker string) string {
	switch marker {
	case "buf.gen.yaml":
		return "buf generate"
	case "prisma/schema.prisma":
		return "npx prisma generate"
	case "sqlc.yaml", "sqlc.yml":
		return "sqlc generate"
	default:
		return "make gen"
	}
}

func dockerBasefile(baseImg, stack, agentName string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "FROM %s\n", baseImg)
	b.WriteString("ENV DEBIAN_FRONTEND=noninteractive\n")
	b.WriteString("RUN apt-get update && apt-get install -y --no-install-recommends git bash curl ca-certificates && rm -rf /var/lib/apt/lists/*\n")
	// Node is needed for npm-distributed agent CLIs (claude, codex, gemini).
	needsNode := agentName == "claude" || agentName == "codex" || agentName == "gemini"
	if needsNode && stack != "node" {
		b.WriteString("RUN curl -fsSL https://deb.nodesource.com/setup_22.x | bash - && apt-get install -y --no-install-recommends nodejs && rm -rf /var/lib/apt/lists/*\n")
	}
	switch agentName {
	case "claude":
		b.WriteString("RUN npm install -g @anthropic-ai/claude-code\n")
	case "codex":
		b.WriteString("RUN npm install -g @openai/codex\n")
	case "gemini":
		b.WriteString("RUN npm install -g @google/gemini-cli\n")
	case "opencode":
		b.WriteString("RUN curl -fsSL https://opencode.ai/install | bash\n")
		b.WriteString("ENV PATH=\"/root/.opencode/bin:${PATH}\"\n")
	}
	b.WriteString("WORKDIR /workspace\n")
	return b.String()
}

func sanitizeTag(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "repo"
	}
	return out
}
