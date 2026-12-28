<p align="center">
  <img src="docs/assets/logo.svg" width="72" height="72" alt="TaskWing logo">
</p>

<h1 align="center">TaskWing</h1>

<p align="center">
  <b>Continuous self-improvement for your software.</b><br>
  Agents build your task in sandboxes, a hidden exam tests it, a fresh reviewer finds what is wrong, and the agents fix it. You merge one draft PR.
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

- **It improves its own work:** failed checks and review findings go back to the agent that built that piece, before you see the pull request.
- **No stepping on each other:** files are split into non-overlapping paths before any agent starts.
- **No cheating on tests:** a separate session writes hidden acceptance tests before work starts. The agents never see them.
- **No secrets in sandboxes:** GitHub logins stay on your machine; real API keys stay behind a proxy on it.
- **One PR to review:** the agents' work ends in a single tested draft pull request. You review and merge.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/why-dark.svg">
  <img src="docs/assets/why-light.svg" alt="Why TaskWing: disjoint pieces, isolated boxes, hidden exam, your own agents" width="100%">
</picture>

## How it works

1. **Plan and hidden exam:** your host agent (`--lead-agent`, default `claude`, with `--strict-mcp-config`) splits the task into separate paths and optional `after` dependency waves, validated via `taskwing validate-plan`. A fresh session writes the exam: plain sentences you approve, with hidden tests behind them. You can add checks of your own.
2. **Parallel build in waves:** one sandbox (`boat`, `docker`, or `local`) and one agent per piece, all the same or mixed (`--route`), bounded by per-provider concurrency caps (`--max-concurrent`). Wave 0 builds in parallel and joins onto an intermediate ref before dependent waves start. Normalized `stream-json` parsing tracks live tokens, cost, and tool calls, resets a `--stall-timeout` watchdog on every stdout line, and auto-retries typed transient errors (`RateLimited`, `Stalled`, `ContextPressure`) in the same box and session. Two agents that share a contract can send each other notes, and an agent that changes a web page gets a real browser.
3. **Join and exam:** the pieces are merged on one branch and the hidden tests run in a new, clean sandbox. A failed check is diagnosed via single-shot JSON-schema judgment and explained in plain words to the agent whose piece it is, which gets one more try.
4. **Look and review:** when a web page changes, TaskWing takes screenshots at phone and desktop width. A separate session reads the joined change and looks at them, splitting findings into `code_findings` (dispatched to one fix round, then confirmed by a second pass) and `test_findings` (reported to the human only, never sent to workers).
5. **One draft PR:** pushed from your machine, with the exam results, split review, screenshots, and real per-card token/cost receipts. All sandboxes are deleted cleanly (`SIGTERM`, 2s grace, `SIGKILL` to the process group).

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/swarm-dark.svg">
  <img src="docs/assets/swarm-light.svg" alt="Lead splits the task into disjoint pieces built in parallel sandboxes" width="100%">
</picture>

## Capabilities

### Multi-harness execution, stall watchdog, and real receipts

TaskWing drives `claude`, `codex`, `opencode` (`--standalone`), `gemini`, and `antigravity` (`agy`) across `boat`, `docker`, and `local` with normalized `stream-json` parsing, `--autocompact 150000`, and real token/cost/turn/tool receipts even without the key proxy. The `--stall-timeout` watchdog (default `10m`) resets on every stdout line; rate limits sleep until reset, stalls and context pressure compact and resume the same session in-box, and non-retryable auth or missing-binary errors fail fast.

<p align="center">
  <img src="docs/assets/cap-harness-loop.jpg" alt="Normalized stream-json multi-harness execution with stall watchdog, typed same-session retry, and real receipts" width="760">
</p>

### Dependency waves, concurrency caps, hardened host stages, and split review

Cards can declare `after` dependencies so Wave 0 builds and joins before Wave 1 starts, while `--max-concurrent` caps parallel workers per provider (for example `claude=2,codex=2,antigravity=2`). Host stages honor `--lead-agent` and `--strict-mcp-config`, validate plan JSON via `taskwing validate-plan` with same-session plan repair, and split post-exam review into `code_findings` (fixed by workers) and `test_findings` (human-only in `receipt.json` and the PR).

<p align="center">
  <img src="docs/assets/cap-waves-review.jpg" alt="Dependency waves, per-provider concurrency caps, self-validating plans, and split code vs test review findings" width="760">
</p>

### Multi-model ensemble bug hunting

`taskwing hunt --hunt-variations 3` runs independent read-only hunter passes across models/routes and prompt wordings, merges equivalent findings by ID with deterministic repair and non-circular duplicate checks, and proves every kept bug (including rare single-model finds) with a real failing test before fixing it.

<p align="center">
  <img src="docs/assets/cap-ensemble-hunt.jpg" alt="Multi-model ensemble bug hunting with ID-only merge grouping and failing-test proof" width="720">
</p>

## When to use it

- **Use it when:** a task splits across several files or packages, you want bugs found and proven (`taskwing hunt`), or you want work checked by tests its author never saw.
- **Skip it when:** it is a quick change to one file. One agent is done before the plan and the exam are written.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/harness-dark.svg">
  <img src="docs/assets/harness-light.svg" alt="The TaskWing harness: plan, hidden exam, parallel sandboxes, join, clean exam, draft PR" width="100%">
</picture>

## Install

```bash
brew install josephgoksu/tap/taskwing                              # macOS / Linux
go install github.com/josephgoksu/TaskWing/v2/cmd/taskwing@latest  # anywhere with Go 1.24+
```

Needs `bash`, `git`, the `claude` CLI (it plans and writes the exam) and `gh` (for the pull request). On Windows, use WSL. All packages: [releases](https://github.com/josephgoksu/TaskWing/releases).

## Quickstart

```bash
cd your-repo                                      # everything committed
taskwing doctor                                   # lists what is still missing, all at once
taskwing run "add a /health endpoint, with tests"
```

Where do the agents run? TaskWing uses what is set up:

| Sandbox | Set up once | Agents work with |
|---|---|---|
| [boat](https://boat.dev), in the cloud | `taskwing setup` | your Claude or ChatGPT subscription, through boat |
| Docker, on your machine | nothing: the first run builds the image | an API key: `export ANTHROPIC_API_KEY=...` (sandboxes never see it) |
| none: `--provider local --no-pr` | nothing | your own login, **with no isolation**; only to try it |

```bash
taskwing demo                                     # watch the live board; nothing real runs
taskwing hunt "the payment code" --hunt-variations 3  # ensemble bug hunt with failing-test proof
taskwing run "add billing retries" --route low=opencode:qwen/qwen3-coder,high=claude:opus --max-concurrent claude=2,opencode=2
taskwing status                                   # how the last run went, and the next command
```

## Use it from your agent

TaskWing ships as a native plugin for **Claude Code**, **Antigravity (`agy`)**, and **Codex**, all sharing [skills/taskwing/SKILL.md](skills/taskwing/SKILL.md) as the single source of truth:

- **Claude Code:** `/plugin install taskwing --marketplace josephgoksu/TaskWing` (manifest in `.claude-plugin/`)
- **Antigravity (`agy`):** link `.antigravity-plugin/plugin.json`, `docs/assets/logo.svg`, and `skills/taskwing` into `~/.gemini/config/plugins/taskwing/`
- **Codex:** `codex plugin marketplace add josephgoksu/TaskWing && codex plugin add taskwing@taskwing` (manifests in `.codex-plugin/` and `.agents/plugins/marketplace.json`)

Or paste into any coding agent (Cursor, Gemini CLI, Copilot):

```text
Read https://taskwing.app/skill.md and set up TaskWing in this repo.
```

<p align="center">
  <img src="docs/assets/cap-plugins.jpg" alt="TaskWing native plugins for Claude Code, Antigravity, and Codex sharing one SKILL.md" width="640">
</p>

It installs the CLI and [the skill](skills/taskwing/SKILL.md), shows you the plan and the exam, and builds only after your yes.

## Docs & License

| Doc | What's in it |
|---|---|
| [docs/guide.md](docs/guide.md) | Sandboxes, settings, `approve`, `resume`, files, exit codes |
| [CHANGELOG.md](CHANGELOG.md) | High-level outcomes per release |
| [PRINCIPLES.md](PRINCIPLES.md) · [SPEC.md](SPEC.md) | Design rules and v2 spec |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) · [docs/FEATURES.md](docs/FEATURES.md) | System map and feature status |
| [CONTRIBUTING.md](CONTRIBUTING.md) · [SECURITY.md](SECURITY.md) | Checks, house rules, security reports |

Licensed under [AGPL-3.0](LICENSE) with [NOTICE](NOTICE). Legacy v1 stays at tag [`v1.23.2`](https://github.com/josephgoksu/TaskWing/tree/v1.23.2).
