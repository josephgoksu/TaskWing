# Changelog

High-level outcomes for each release. Older v1 knowledge-layer releases stay at tag [`v1.23.2`](https://github.com/josephgoksu/TaskWing/releases/tag/v1.23.2).

## Unreleased

**Added**

- **Normalized multi-harness execution & real receipts:** `stream-json` parsing across `claude`, `codex`, `opencode`, `gemini`, and `antigravity` (`agy`), populating per-card tokens, cost, turns, and tool call counts in `receipt.json` even when the key proxy is not used.
- **Stall watchdog & typed same-session retry:** `--stall-timeout` (default `10m`) resets on every stdout line. Workers sleep until rate-limit reset (`RateLimited`), compact at 150k tokens and resume the same session in-box on `Stalled` or `ContextPressure` (up to 3 tries), and fail fast on non-retryable auth or missing-binary errors.
- **Antigravity (`agy`) on Docker and local:** added `antigravity` to CLI adapters alongside `claude`, `codex`, `opencode` (`--standalone` with explicit `PWD`, avoiding `ARG_MAX`), and `gemini`; `--autocompact 150000` on Claude workers; graceful `SIGTERM` -> 2s -> `SIGKILL` process-group termination.
- **Dependency waves (`Card.after`) & concurrency caps:** plans can declare card dependencies validated for unknown IDs and cycles; Wave 0 builds and joins onto an intermediate ref before Wave 1 starts; `--max-concurrent` caps parallel workers per provider (for example `claude=2,codex=2,antigravity=2`).
- **Hardened host stages & self-validating plans:** `--lead-agent` switches host stages off `claude`, defaults pass `--strict-mcp-config`, pure-JSON diagnosis and review pass 2 use single-shot `--tools "" --json-schema`, and `taskwing validate-plan` validates plan JSON from stdin with path-scoped errors (plus same-session `--resume` on plan refusal).
- **Multi-model ensemble bug hunting:** `taskwing hunt --hunt-variations <n>` runs independent read-only hunter passes across models/routes and prompt wordings, merges equivalent findings by ID with deterministic repair and non-circular duplicate checks, and proves every unique bug with a failing test.
- **Split review findings:** post-exam review separates `code_findings` (dispatched to the fix round) from `test_findings` (reported in `receipt.json` and the PR for human review only, never sent to workers).
- **Native plugins for Claude Code, Antigravity, and Codex:** added `.claude-plugin/`, `.antigravity-plugin/`, `.codex-plugin/`, and `.agents/plugins/marketplace.json`, all sharing `skills/taskwing/SKILL.md` as the single source of truth.

## v2.0.0-alpha.15 (2026-12-26)

**Changed**

- A sandbox gets the base commit and the work on top of it, not the whole history: 132 MB instead of 463 MB in one large repository. Agents can no longer read older commits with `git log` or `git blame`.
- A hunt keeps several bugs that share a file and gives them to one agent. Each keeps its own hidden test. Each test suite is a check of its own, so one that fails does not hide the next.

**Fixed**

- A copy into a sandbox that stands still for 60 seconds is stopped and tried again, 3 times in all. It used to hang for hours.
- Tests that already failed before the work no longer fail the exam. When an existing suite fails, it runs again on the base commit in the same sandbox, and only new failures count.

## v2.0.0-alpha.14 (2026-12-26)

**Fixed**

- Screenshots: a login in an address (`user:password@`), a private key, or a key of Stripe, Slack, GitLab or AWS on the page or in the app's log now keeps it out of the pull request. The text of SVG pages and frames is checked too.
- Screenshots: a very long or photo-heavy page, an app that takes more than 3 seconds to answer, and the desktop size of a page with a `#/route` now come out right.
- When there is no picture of a page after the fix round, the second review session is told so, and keeps a finding about how it looks open unless the code proves the fix.
- The plan says that TaskWing starts the app and puts screenshots of it into the pull request.
- `receipt.json` says why screenshots are missing (`no_screenshots`), also with `--no-pr`.
- A resumed run that gets no screenshots deletes the ones it pushed before.
- A sandbox whose `prepare:` command, or any script's stderr, prints without end no longer fills this machine's memory.

## v2.0.0-alpha.13 (2026-12-26)

**Added**

- Screenshots in the pull request. When a piece changes a web page, TaskWing starts the joined app in a clean sandbox after the exam and takes a screenshot of each page at phone and desktop width. The review looks at them too, and what it finds broken goes back to the agent that built the page. They are also in `shots/` in the run's folder. In a public repository they are public; `git push origin --delete refs/taskwing/shots/<run id>` takes them off your repository; an address somebody already has can work until GitHub cleans up. Without pictures the run goes on, and says why.

**Changed**

- TaskWing describes itself as continuous self-improvement for your software, in the CLI help and the docs. The README now covers notes between agents, the browser, the screenshots and the review.
- `plan.ready` of `taskwing engine --json` has a `page` when TaskWing will start the app and take screenshots.

## v2.0.0-alpha.12 (2026-12-25)

**Added**

- Two agents that share a contract can send each other short notes while they build: a change, a question or an answer. TaskWing carries and checks them. They are in `receipt.json` and in the pull request, which marks a change the other side never read.
- A piece that changes a web page gets a real browser, so its agent can look at the result. The lead asks for it and the plan shows it. Boat boxes have Chrome already, Docker builds a second image once, and local mode uses an `agent-browser` you installed. Without one the run goes on, and says so.

**Fixed**

- The last lines of an agent on Docker or in local mode, its proof or the reason it failed, could be missing.
- Agent text with `\|` in it, such as a `grep` pattern, broke its table row in the pull request.

## v2.0.0-alpha.11 (2026-12-25)

**Added**

- Every run now reviews the joined change after the exam: a session lists bugs the change adds, the pieces it names get one fix round (undone if it costs a passing check or a joined piece), and a second session confirms which are fixed. The findings are in the pull request, the summary and `receipt.json`; `--no-review` turns it off.

**Fixed**

- `--effort` now reaches codex with `--provider docker` and `local`; it was dropped without a word.
- `approve` and `resume` keep every setting the run left at its default, whatever `taskwing config` saved since; a later `docker-image`, `lead-model` or `exam-model` used to slip in.
- The key proxy passes an escaped slash in a path on as it came, so a model named `meta-llama%2FLlama-3` is found.
- On boat, the secret scan no longer reports the login of an agent that is not in the run as a leak.
- The pull request now gives the real reason a piece was left out, in git's own words when it could not be merged, instead of always blaming a conflict.
- When a sandbox held an agent's login, the pull request says so instead of "nothing found".
- Escaped quotes (`\"`) and backslashes (`\\`) in a double-quoted `prepare:` value are now unescaped.
- `taskwing config <key> <value>` and `taskwing setup` now refuse to save over a damaged `config.json`, naming the file and parse error while leaving the file untouched.
- When Docker or a sandbox goes away during the exam, the run stops with the reason and can be resumed. It used to count every check as failed and could open a pull request saying so.
- An agent that fails because its login expired says that, not just "exit 1".
- With `--provider local`, programs that an agent or a check leaves in the background are stopped when it ends, except ones that detach into their own session. What `prepare:` starts keeps running, as before.
- A piece whose conflict was already resolved is no longer dropped when the pieces are joined again and git's `rerere.autoupdate` is on.
- Gemini's thinking tokens count as output tokens in the receipt.
- The hint to add a `prepare:` line no longer shows when the repository has a `.taskwing.yml`.

## v2.0.0-alpha.10 (2026-12-24)

**Easier to use**

- **No setup needed for Docker:** the first run builds an image for the repository's own toolchain. An image made for one repository is no longer used for all of them.
- **Everything missing, at once:** a run, and `taskwing doctor`, list every missing login, key and setting together, before anything is spent.
- **`approve` and `resume` need no flags and no id:** they take the latest run of this repository and repeat its settings.
- **A "no" is not the end:** the plan stays saved, and `taskwing approve` starts it later.
- **`taskwing status`** says whether a run waits, runs, was interrupted or is done, why it stopped, and what to run next.
- `taskwing config agent`, `model` and `effort`; settings are checked when saved. Shorter `help`; every flag under `taskwing run -h`.

**Fixed**

- Docker sandboxes never worked with Claude Code, which refuses to skip permission prompts as root.
- A failed repair threw away the piece's first, working version.
- `resume` built plans nobody had approved, forgot the checks you added, and could delete the sandboxes of a run that was still going.
- Something typed while the plan was still being made counted as the answer to it: an early "y" approved a plan nobody had seen.
- Checks you typed at the plan were lost when you then answered "n".
- After a `taskwing setup` cut off halfway, every later boat sandbox got your GitHub login. Setup now sets the environment every time.
- Ctrl-C while pieces were joined again made `resume` refuse for good.
- A secret scan that could not run in Docker was reported as "nothing found".
- In JavaScript and Python repositories the exam could fail every piece, because its sandbox has no `node_modules` or virtual environment. The exam writer now knows.
- An expired login in boat was reported as "finished without changing anything".
- Work an agent left uncommitted was lost when the repository's commit hook failed.
- A conflict could be joined with its `<<<<<<<` markers still in the file; file names with spaces could not be resolved.
- Folders named `[id]` (Next.js, SvelteKit) made every plan overlap and be refused.
- `hunt` took a missing tool or a test that hangs for a proven bug.
- A commit or branch switch made while the plan was being made or shown ended up in the agents' sandboxes and in the pull request. The lead now reads the same commit as the agents.
- A model or effort saved for one agent was given to another one picked with `--agent` or `TASKWING_AGENT`. The run now says so and uses the agent's own.
- `hunt` threw away a bug whose test is an executable script.
- An agent on boat that ran out of quota was reported as "the turn failed", and failed checks there showed an ssh message instead of their own output.
- `taskwing status` showed finished pieces as waiting after `taskwing doctor --clean`, and says `taskwing resume` when a piece is missing.
- After `resume`, the pull request forgot who built the pieces kept from before, their proof, and that one was cut off.
- An answer through the key proxy could, rarely, be cut off when a local model server replied at once.
- Token counts were zero for compressed answers and wrong for long ones; Claude prices were up to four times too high.
- Agent text could hide parts of the pull request description with HTML.

**Safer**

- The session on your machine that resolves conflicts and explains failed checks reads agents' work, so it no longer has a shell. It never uses `TASKWING_EXAM_CMD` for that; set `TASKWING_JOIN_CMD` for one of your own.
- On macOS and Windows the key proxy no longer listens on the network.
- The secret scan knows today's OpenAI, OpenRouter and Gemini keys.

**Changed**

- `taskwing setup --image` is gone: put your own image in `taskwing config docker-image`, with the agent's CLI in it.
- `.taskwing.yaml` has one key, `prepare:`, also as a block of several lines. The others were read but never used.
- Without `--provider`, a run uses the sandbox that is set up instead of always boat.

## v2.0.0-alpha.9 (2026-12-06)

- Fixed the escaped quotes in the `taskwing demo` hint.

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
