---
name: taskwing
description: Run one coding task as a team of coding agents with TaskWing, each agent in its own sandbox, ending in one draft pull request checked by a hidden exam. Use when the user mentions TaskWing, wants a feature built by several agents in parallel, wants a swarm or team of agents on one task, or wants bugs found and each proven with a failing test. Also use to install or set up TaskWing in a repository.
---

# TaskWing

Continuous self-improvement for your software: TaskWing turns one task into parallel sandboxed agents, checks their joined work with a hidden exam, reviews it, sends the problems back to the agents, and opens one draft pull request. You drive the CLI from chat: plan, show the user the plan and the exam, build only after their yes, report the result.

## Set up (once per machine and repo)

If the current folder is **not a git repository**, ask the user which repository they want to run TaskWing in (or finish the global CLI + plugin install below first, then `cd` into the target repo).

1. **CLI:** run `taskwing version`. If it is missing or older than `v2.0.0-alpha.15`:
   - Homebrew: `brew install josephgoksu/tap/taskwing` (or `brew upgrade taskwing`)
   - Go 1.24+: `go install github.com/josephgoksu/TaskWing/v2/cmd/taskwing@latest`
2. **Preflight & auth check:** run `taskwing doctor` in the repository before planning. It checks git, sandbox availability, and sandbox auth (for example, `boat` sign-in or API keys) in one call so expired auth fails before spending planning tokens. Each `✗` says how to fix it. Logins and keys are the user's to enter: never ask for a token, and never store one.
3. **Sandbox,** if `taskwing doctor` finds none, is the user's choice:
   | Choice | They need |
   |---|---|
   | `boat` (cloud, recommended default) | the `boat` CLI, signed in (`boat login`), then `taskwing setup` |
   | `docker` (local isolation) | Docker running and an API key exported (e.g. `ANTHROPIC_API_KEY`) |
   | `--provider local --no-pr` | nothing, but say it plainly: agents run on this machine with **no isolation** |
4. **Skill / plugin (single source of truth):** prefer the global plugin install so skill text never drifts across copies (Claude Code plugin via `.claude-plugin/`, Antigravity plugin in `~/.gemini/config/plugins/taskwing/`, Codex plugin via `.codex-plugin/`, or global `~/.agents/skills/taskwing`). Only copy `SKILL.md` into a repo (`.agents/skills/taskwing/SKILL.md`) when sharing with a team, and add this to the repo's `AGENTS.md` (ask before committing; a run needs a clean working tree):
   ```md
   <!-- taskwing:start -->
   For a task that several agents could build in parallel, load the skill named `taskwing`.
   <!-- taskwing:end -->
   ```

## Pick models & cost

TaskWing separates **host stages** (lead planner, exam writer, join/review) from **sandbox workers**. Pick models before planning; `taskwing approve` automatically repeats the plan's saved flags.

| Role | Flags | Notes |
|---|---|---|
| Workers | `--agent <name>`, `--model <name>`, `--effort <level>` | CLI agents on `boat`, `docker`, and `local`: `claude`, `codex`, `opencode`, `gemini`, `antigravity` (plus `pi`, `prime`, `kimi`, `mistral` on `boat`). |
| Multi-model / tier routing | `--route <rules>` | Per tier (`low=claude:haiku,high=claude:opus`) or fleet mix (`2xclaude,1xcodex`). |
| Host stages (lead / exam / review) | `--lead-agent <name>`, `--lead-model <name>`, `--exam-model <name>`, `--fast` | `--fast` uses cheaper/faster defaults for planning and exam writing. `--lead-agent` switches host stages off `claude`. |
| Concurrency & watchdog | `--max-concurrent <rules>`, `--stall-timeout <dur>` | Per-provider cap (e.g. `claude=2,codex=2,antigravity=2`). `--stall-timeout` defaults to `10m` and resets on every stdout line. |

The plan output prints the piece count and a cost estimate before approval. Always show both to the user before asking for approval.

## Run a task

1. **Plan** (1 to 10 minutes; run it in the background if your tool stops earlier). State the task in one or two sentences, without pasted code:
   ```bash
   taskwing run "<task>" --plan-only
   ```
   - **Bug hunting:** `taskwing hunt "<area>" --plan-only` (add `--hunt-variations 3` and optionally `--route` for multi-model/multi-wording ensemble hunting; every kept bug is proven with a failing test).
   - **Dependency waves:** the lead can declare `after` dependencies between cards; TaskWing builds wave 0 in parallel, joins onto an intermediate ref, then starts dependent waves.
   - **Validate a plan manually:** `taskwing validate-plan` checks plan JSON from stdin with path-scoped errors.
   - **Faster planning / skip review:** `--fast` speeds up planning; only skip the post-exam review with `--no-review` when the user asks.
2. **Ask the user.** Show the pieces (including any `after` waves), the cost estimate, and every exam check word for word. If the plan has a `page:` line, show it too and say that TaskWing will start that app and put screenshots of it into the pull request (in a public repository they are public). Then wait:
   | They say | You do |
   |---|---|
   | yes | step 3 |
   | yes, and it must also ... | step 3 with `--check "<sentence>"` for each addition |
   | plan again, or stop | delete the plan so its hidden exam does not stay on disk: `rm -rf "${TASKWING_HOME:-$HOME/.taskwing}/runs/<run id>"` |
3. **Build** (5 to 60 minutes, in the background). It repeats the settings of the plan (`--model`, `--route`, `--agent`, `--max-concurrent`, `--stall-timeout`, etc.), so it needs no other flags:
   ```bash
   run=<run id>
   nohup taskwing approve "$run" > "${TASKWING_HOME:-$HOME/.taskwing}/runs/$run/approve.log" 2>&1 &
   ```
   Check progress with `taskwing status` now and then; tell the user only what changed. It also says why a run stopped and the next command to run.
4. **Report** the score (`N of N checks passed`), the pull request or the branch `taskwing/<run id>`, and each failed check with its reason. Then report the review: its `Review:` line, open `code_findings` (bugs in production code; dispatched to one fix round), and `test_findings` (test gaps reported for the human only, never sent to workers) from `receipt.json` and the PR **Review** section. A review that could not run is not "nothing found": say so. Do not merge, and do not push to `taskwing/` branches.

## Rules

| Rule | What breaks without it |
|---|---|
| Never run `taskwing approve` or `--yes` without the user's yes in chat | It builds a plan nobody approved, on the user's budget |
| Never open `~/.taskwing/runs/<id>/exam/` or a `taskwing_exam` file | The exam is only worth something while it is hidden |
| One run per repository at a time | Their git commands collide, and one lead could read the other's exam |
| Delete leftovers with `taskwing doctor --clean`, never by hand | Deleting the boat base box breaks every later run |

## When it fails

| It says | Do |
|---|---|
| `N things to fix first` | Each line says how; run `taskwing doctor` to verify |
| `401` / `not signed in` in `boat` | Ask the user to run `boat login`, then re-check with `taskwing doctor` |
| `session has expired` / `AuthExpired` | The user signs in to the agent again (in `boat` settings or local CLI) |
| Rate limit / stall / context pressure | Workers auto-retry in the same box and session (sleeping until rate-limit reset or compacting on stall/pressure up to `--stall-timeout`); if retries exhaust, run `taskwing resume <run id>` |
| `the repository moved since the plan` | `git checkout` the commit it names, or plan again |
| `stopped`, or it was interrupted | `taskwing resume <run id>` |
| Plan JSON rejected | Inspect the path-scoped error (or test with `taskwing validate-plan`) and re-plan |
| exit code 3 | Some exam checks failed: report which and why; the work is on the branch |
