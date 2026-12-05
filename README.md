<p align="center">
  <img src="docs/assets/logo.svg" width="72" height="72" alt="TaskWing logo">
</p>

<h1 align="center">TaskWing</h1>

<p align="center">
  <b>The open source harness for your coding agents.</b><br>
  One task in. Many sandboxed agents in parallel. Verified by a hidden exam. One draft pull request out.
</p>

<p align="center">
  <a href="https://github.com/josephgoksu/TaskWing/actions/workflows/ci.yml?query=branch%3Amain+event%3Apush"><img alt="CI" src="https://github.com/josephgoksu/TaskWing/actions/workflows/ci.yml/badge.svg?branch=main&event=push"></a>
  <a href="LICENSE"><img alt="License: AGPL-3.0" src="https://img.shields.io/badge/license-AGPL--3.0-2f6bff?style=flat-square"></a>
  <a href="go.mod"><img alt="Go 1.24+" src="https://img.shields.io/badge/go-1.24%2B-4f74ec?style=flat-square"></a>
  <img alt="macOS, Linux, Windows" src="https://img.shields.io/badge/platforms-macOS%20%7C%20Linux%20%7C%20Windows-9ab7f9?style=flat-square">
  <img alt="Status: early" src="https://img.shields.io/badge/status-early-f59e0b?style=flat-square">
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#quickstart">Quickstart</a> ·
  <a href="#use-it-from-your-agent">From your agent</a> ·
  <a href="#how-it-works">How it works</a> ·
  <a href="#status">Status</a> ·
  <a href="CHANGELOG.md">Changelog</a> ·
  <a href="https://taskwing.app">taskwing.app</a>
</p>

<p align="center">
  <img src="docs/assets/board.svg" alt="A taskwing run in the terminal" width="100%">
</p>

## Install

```bash
brew install josephgoksu/tap/taskwing                       # macOS / Linux
go install github.com/josephgoksu/TaskWing/v2/cmd/taskwing@latest  # anywhere with Go 1.24+
```

Requires `bash`, `git`, `claude` (logged in for lead/exam), `gh` (logged in for PRs), and `docker` or `boat` for sandboxes. Archives and Linux packages live on the [releases page](https://github.com/josephgoksu/TaskWing/releases).

## Quickstart

```bash
cd your-repo                                                # clean working tree

# Try locally in 2 minutes (no isolation)
taskwing run "add a /health endpoint with a test" --provider local --no-pr

# Zero-config local Docker sandboxes + host key proxy
taskwing setup --provider docker
taskwing run "add discount codes at checkout, with tests" --provider docker --fast

# Cloud sandboxes (boat) + per-tier model routing
taskwing config boat-base bx_abc123
taskwing run "add billing retries" --route low=opencode:qwen/qwen3-coder,high=claude:opus-5-5

# Bug hunt: prove bugs with failing tests, then fix in parallel
taskwing hunt "the payment code"
```

```text
1/4 Plan          lead splits into disjoint paths · separate session writes hidden exam · you approve
2/4 Build         one sandbox and agent per piece, in parallel (e + Enter: exam now)
3/4 Exam          joined on one branch · hidden exam in a clean sandbox · 1 auto-repair round on failure
4/4 Pull request  pushed from your machine · draft PR with receipt · sandboxes deleted
```

## Use it from your agent

Paste into Claude Code, Codex, Cursor, Gemini CLI, Antigravity or Copilot:

```text
Read https://taskwing.app/skill.md and set up TaskWing in this repo.
```

Your agent installs the CLI, checks logins, adds [skills/taskwing/SKILL.md](skills/taskwing/SKILL.md), and drives runs with `--plan-only` → `taskwing approve <run id>` after your yes.

## How it works

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/swarm-dark.svg">
  <img src="docs/assets/swarm-light.svg" alt="Lead splits the task into disjoint pieces built in parallel sandboxes" width="100%">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/why-dark.svg">
  <img src="docs/assets/why-light.svg" alt="Why TaskWing: disjoint pieces, isolated boxes, hidden exam, your own agents" width="100%">
</picture>

| Rule | What breaks without it |
|---|---|
| Disjoint file ownership checked before dispatch | Merge conflicts erase parallel gains |
| Hidden exam written by a separate session before work starts | Agents edit tests until they pass |
| No GitHub login or real API key in any sandbox (host pushes; key proxy swaps keys) | A compromised box leaks keys or pushes to `main` |
| You approve the exam and you merge; TaskWing never merges | Misread tasks burn runs or land unreviewed |

## Status

| Area | Built today | Planned |
|---|---|---|
| **Runs** | `run`, `hunt`, `approve`, `resume`, `status`, `setup`, `doctor`, `engine --json`, lead conflict resolution, 1-round auto-repair | Trusted PR review feedback |
| **Sandboxes** | `boat`, `docker` (hardened local containers), `local` | E2B, AWS Nitro / Lambda |
| **Agents & models** | Decoupled `internal/agent` (`claude`, `codex`, `opencode`, `gemini`), `--route` per complexity tier, `--fast`, host Key Proxy | ACP streaming, per-step open-weight proofs |
| **Proof & safety** | Hidden exam, push-cred checks on worker + exam boxes, secret scan, pre-approval price tag, `receipt.json` | 30s replay GIF |

## Docs & Contributing

| Read | For |
|---|---|
| [docs/guide.md](docs/guide.md) | Flags, env vars, Docker/boat setup, exit codes |
| [CHANGELOG.md](CHANGELOG.md) | High-level outcomes per release |
| [PRINCIPLES.md](PRINCIPLES.md) · [SPEC.md](SPEC.md) | Design rules and v2 spec |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) · [docs/FEATURES.md](docs/FEATURES.md) | System map and feature tracker |
| [CONTRIBUTING.md](CONTRIBUTING.md) · [SECURITY.md](SECURITY.md) | Checks, house rules, security reports |

Licensed under [AGPL-3.0](LICENSE) with [NOTICE](NOTICE). Legacy v1 stays at tag [`v1.23.2`](https://github.com/josephgoksu/TaskWing/tree/v1.23.2).
