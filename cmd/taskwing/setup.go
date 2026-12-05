package main

import (
	"context"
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
	provider := fs.String("provider", "docker", "sandbox provider to set up (docker or boat)")
	agentName := fs.String("agent", box.DefaultAgent, "coding agent CLI to install in the base image")
	baseImg := fs.String("image", "", "base OCI image (auto-detected from repo if empty)")
	dryRun := fs.Bool("dry-run", false, "print the generated Dockerfile without building")
	if _, err := parseAnywhere(fs, args); err != nil {
		return err
	}
	ag := strings.ToLower(strings.TrimSpace(*agentName))
	if !box.KnownAgent(ag) {
		return errUsage{fmt.Sprintf("unknown agent %q (use one of: %s)", *agentName, strings.Join(box.Agents, ", "))}
	}

	switch strings.ToLower(strings.TrimSpace(*provider)) {
	case "boat":
		fmt.Println("TaskWing boat setup:")
		if _, err := exec.LookPath(env("TASKWING_BOAT_BIN", "boat")); err != nil {
			fmt.Println("  1. Install the boat CLI first (https://boat.dev)")
		} else {
			fmt.Println("  1. boat CLI found on PATH")
		}
		fmt.Println("  2. Create a boat environment (e.g. tw-agents) with ONLY your agent login (GitHub and SSH off).")
		fmt.Println("  3. Create & stop a base box with your repo's toolchain:")
		fmt.Println("       boat new --environment tw-agents")
		fmt.Println("       boat ssh <box-id>    # install toolchain, do NOT log in to gh")
		fmt.Println("       boat stop <box-id>")
		fmt.Println("  4. Save it:  taskwing config boat-base <box-id>")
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
		if err := saveConfigField("docker-image", tag); err != nil {
			return err
		}
		fmt.Printf("\nReady! Saved docker-image = %s in %s\n", tag, configPath())
		fmt.Printf("Run your first sandboxed task (with host key proxy):\n")
		fmt.Printf("  taskwing run \"<your task>\" --provider docker --no-pr\n")
		return nil

	default:
		return errUsage{fmt.Sprintf("unknown provider %q (use docker or boat)", *provider)}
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
