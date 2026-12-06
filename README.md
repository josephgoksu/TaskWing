<p align="center">
  <img src="docs/assets/logo.svg" width="72" height="72" alt="TaskWing logo">
</p>

<h1 align="center">TaskWing</h1>

<p align="center">
  <b>One coding task in. Parallel sandboxed agents. Verified by a hidden exam. One draft PR out.</b>
</p>

<p align="center">
  <a href="https://github.com/josephgoksu/TaskWing/actions/workflows/ci.yml?query=branch%3Amain+event%3Apush"><img alt="CI" src="https://github.com/josephgoksu/TaskWing/actions/workflows/ci.yml/badge.svg?branch=main&event=push"></a>
  <a href="LICENSE"><img alt="License: AGPL-3.0" src="https://img.shields.io/badge/license-AGPL--3.0-2f6bff?style=flat-square"></a>
  <a href="go.mod"><img alt="Go 1.24+" src="https://img.shields.io/badge/go-1.24%2B-4f74ec?style=flat-square"></a>
  <img alt="macOS, Linux, Windows" src="https://img.shields.io/badge/platforms-macOS%20%7C%20Linux%20%7C%20Windows-9ab7f9?style=flat-square">
  <img alt="Status: early" src="https://img.shields.io/badge/status-early-f59e0b?style=flat-square">
</p>

<p align="center">
  <a href="#why">Why</a> ·
  <a href="#how-it-works">How</a> ·
  <a href="#when-to-use-it">When</a> ·
  <a href="#install">Install</a> ·
  <a href="#quickstart">Quickstart</a> ·
  <a href="#use-it-from-your-agent">From your agent</a> ·
  <a href="CHANGELOG.md">Changelog</a> ·
  <a href="https://taskwing.app">taskwing.app</a>
</p>

<p align="center">
  <img src="docs/assets/board.svg" alt="A taskwing run in the terminal" width="100%">
</p>

## Why

- **No stepping on each other:** files are split into non-overlapping paths before any agent starts.
- **No cheating on tests:** a separate session writes hidden acceptance tests before work starts — workers never see them.
- **No secrets in sandboxes:** GitHub logins stay on your machine; real API keys stay behind a host-side proxy.
- **One PR to review:** N parallel agents collapse into a single tested draft pull request. You review and merge.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/why-dark.svg">
  <img src="docs/assets/why-light.svg" alt="Why TaskWing: disjoint pieces, isolated boxes, hidden exam, your own agents" width="100%">
</picture>

## How it works

1. **Plan & hidden exam:** your lead agent splits the task into disjoint paths and pins public names; a fresh session writes plain-English checks + hidden tests. You approve (or add your own checks).
2. **Parallel build:** one isolated sandbox (`boat` or `docker`) and one agent (`claude`, `codex`, `opencode`, `gemini`) per piece, with optional per-tier model routing (`--route`).
3. **Join & clean exam:** commits merge onto one branch (lead resolves conflicts), hidden tests run in a brand-new clean sandbox, and failures trigger plain-words feedback + 1 bounded retry.
4. **One draft PR:** your machine pushes the branch, opens one draft PR with exam results and a cost/timing receipt, and deletes all sandboxes.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/swarm-dark.svg">
  <img src="docs/assets/swarm-light.svg" alt="Lead splits the task into disjoint pieces built in parallel sandboxes" width="100%">
</picture>

## When to use it

- **Use it when:** a task splits across multiple files/packages (multi-module features, refactors, parallel bug hunts with `taskwing hunt`), or when you want independent hidden-test verification before reviewing a PR.
- **Skip it when:** it's a quick 1-file tweak — a single agent finishes faster than the ~1 minute plan + exam setup.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/harness-dark.svg">
  <img src="docs/assets/harness-light.svg" alt="The TaskWing harness: plan, hidden exam, parallel sandboxes, join, clean exam, draft PR" width="100%">
</picture>

## Install

```bash
brew install josephgoksu/tap/taskwing                              # macOS / Linux
go install github.com/josephgoksu/TaskWing/v2/cmd/taskwing@latest  # anywhere with Go 1.24+
```

- **Needs:** `bash`, `git`, `claude` (logged in for lead/exam), `gh` (for PRs), and `docker` or `boat` for sandboxes.
- **Packages & binaries:** [releases page](https://github.com/josephgoksu/TaskWing/releases).

## Quickstart

```bash
cd your-repo                                                # clean working tree

# Try locally in 2 minutes (no isolation)
taskwing run "add a /health endpoint with tests" --provider local --fast --no-pr

# Isolated local Docker sandboxes + host key proxy
taskwing setup --provider docker
taskwing run "add discount codes at checkout, with tests" --provider docker --fast

# Cloud sandboxes (boat) + per-tier model routing
taskwing config boat-base bx_abc123
taskwing run "add billing retries" --route low=opencode:qwen/qwen3-coder,high=claude:opus-5-5

# Bug hunt: prove bugs with failing tests, then fix in parallel
taskwing hunt "the payment code"
```

## Use it from your agent

Paste into Claude Code, Codex, Cursor, Gemini CLI, Antigravity or Copilot:

```text
Read https://taskwing.app/skill.md and set up TaskWing in this repo.
```

- Installs the CLI, checks logins, adds [skills/taskwing/SKILL.md](skills/taskwing/SKILL.md), and runs `--plan-only` → `taskwing approve <run id>` after your yes.

## Docs & License

| Doc | What's in it |
|---|---|
| [docs/guide.md](docs/guide.md) | Flags, env vars, Docker/boat setup, `resume`, `status`, exit codes |
| [CHANGELOG.md](CHANGELOG.md) | High-level outcomes per release |
| [PRINCIPLES.md](PRINCIPLES.md) · [SPEC.md](SPEC.md) | Design rules and v2 spec |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) · [docs/FEATURES.md](docs/FEATURES.md) | System map and feature status |
| [CONTRIBUTING.md](CONTRIBUTING.md) · [SECURITY.md](SECURITY.md) | Checks, house rules, security reports |

Licensed under [AGPL-3.0](LICENSE) with [NOTICE](NOTICE). Legacy v1 stays at tag [`v1.23.2`](https://github.com/josephgoksu/TaskWing/tree/v1.23.2).
