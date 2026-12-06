# Changelog

High-level outcomes for each release. Older v1 knowledge-layer releases stay at tag [`v1.23.2`](https://github.com/josephgoksu/TaskWing/releases/tag/v1.23.2).

## v2.0.0-alpha.8 (2026-12-06)

- **Duplicate binary detection:** `taskwing doctor`, `taskwing setup`, `taskwing version` (TTY), and `taskwing run` (TTY) now detect duplicate `taskwing` executables on `PATH` (such as an older `~/go/bin/taskwing` shadowing Homebrew) and print the exact cleanup command; added a Homebrew caveat reminder as well.

## v2.0.0-alpha.7 (2026-12-06)

- **Visual terminal swarm board:** Live framed swarm board with ASCII/Unicode fan-out sandbox pods (`1–6` agents, animated braille pulse on working pods, model tags, live elapsed clocks, progress bar `[██▓░]`), compact swarm matrix for `7–100+` agents, wing emblem banner, 4-stage pipeline bar, and flicker-free synchronized terminal redraws.
- **Zero-friction setup & preview:** `taskwing setup` (alias: `taskwing init`) auto-detects signed-in `boat` or running `docker`, saves `provider` defaults for both, and detects `buf`/`prisma`/`sqlc` repos to suggest `.taskwing.yaml` `prepare:`.
- **Instant swarm preview & visual status:** Added `taskwing demo [--agents n]` to preview the live swarm board with zero setup or logins, and upgraded `taskwing status` to render the same visual swarm card.

## v2.0.0-alpha.6 (2026-12-06)

- **Zero-friction setup & defaults:** `taskwing setup --provider boat` now automatically creates/reuses `tw-agents` and a base box and persists `provider`, `boat-base`, and `boat-env` in `~/.taskwing/config.json`. Detached git worktrees now resolve `origin/HEAD` automatically for PRs.
- **Per-repo bootstrap (`prepare:`):** Optional `.taskwing.yaml` (`prepare: make gen`) or `--prepare` runs inside worker and clean exam sandboxes right after upload so gitignored generated code is always ready.
- **Antigravity & exact fleet-mix routing:** Added `antigravity` to supported agents and `Nx...` slot routing (`--route "2xclaude:opus-5-5:high,2xantigravity:gemini-4-neon:high"`).
- **Sharper failure detection & cleaner UX:** Repair diagnoses now match by explicit `check_id` (never stamping passing checks); `boat` fails fast on `429`/executor errors and missing/expired base boxes; idle live-board redraws are deduplicated; polished `README.md`, `status`, and `config` output.

## v2.0.0-alpha.5 (2026-12-05)

- **2× faster planning & exam:** `--fast` (plus `--lead-model`, `--exam-model`), a small-task 1-card fast path, and parallel repo bundling cut upfront Plan + Exam overhead in half.
- **Zero-config Docker sandboxes:** `--provider docker` runs isolated, capability-dropped local containers; `taskwing setup` auto-detects your repo stack and builds the base image.
- **Decoupled Agent & Box adapters:** Any coding agent (`claude`, `codex`, `opencode`, `gemini`) now runs inside any box provider over `Exec`.
- **Multi-model routing & host Key Proxy:** `--route low=...,medium=...,high=...` sends routine cards to fast/open-weight models and hard cards to frontier models. Real API keys stay on the host behind per-card `tw-proxy-*` placeholders that also meter token usage.
- **Self-healing runs:** Failed exam checks trigger plain-words diagnosis (with hidden test paths scrubbed) and up to `--max-repairs` bounded retries; merge conflicts at join are resolved by the lead (`--no-resolve` disables).
- **Receipts & pre-approval price tag:** Every plan shows an estimated cost range before approval, and every run writes `receipt.json` (stage timings, models, repairs, metered tokens/cost) and includes it in the draft PR.
- **Durable resume & live status:** Write-ahead dispatch logging powers `taskwing resume [run id]` (skips completed pieces, cleans orphaned boxes) and `taskwing status [run id]`.
- **Reliability & safety fixes:** Fixed a concurrent `git fetch` lock race (`commit-graph-chain.lock`) when multiple cards finish simultaneously; added push-credential scanning to the exam sandbox; stopped silent/false-clean secret scan reports; filtered CLI startup warning banners from the live board.

## v2.0.0-alpha.4 (2026-11-24)

- **Pick any worker agent in boat:** `--agent` selects `claude`, `codex`, `opencode`, `pi`, `prime`, `kimi`, or `mistral` per run.
- **Drive runs from any coding agent:** Added the `taskwing` skill (`skills/taskwing/SKILL.md`), `--plan-only`, and `taskwing approve <run id> [--check ...]`.
- **Homebrew installs v2:** `brew install josephgoksu/tap/taskwing` now ships the v2 Go binary.

## v2.0.0-alpha.1 – v2.0.0-alpha.3 (2026-11-22)

- **Terminal-first v2 rewrite (AGPL-3.0):** One Go binary (`run`, `hunt`, `config`, `doctor`, `engine --json`) with a live one-line-per-agent terminal board, pinned interfaces, hidden exams in clean sandboxes, user-added checks, plan redo (`r`), and early exam (`e`).
- **Safety hardening:** Host git runs with hooks, fsmonitor, and `ext::` disabled; local mode strips GitHub/SSH/cloud tokens; boxes holding GitHub credentials are refused; draft PR output is escaped and `@mention`-safe.
- **Removed the desktop app:** Stays in git history at `e6f117d`; the terminal board and JSON stream cover all runs.
