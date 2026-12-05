---
name: taskwing
description: Run one coding task as a team of coding agents with TaskWing, each agent in its own sandbox, ending in one draft pull request checked by a hidden exam. Use when the user mentions TaskWing, wants a feature built by several agents in parallel, wants a swarm or team of agents on one task, or wants bugs found and each proven with a failing test. Also use to install or set up TaskWing in a repository.
---

# TaskWing

TaskWing turns one task into parallel sandboxed agents, verifies their joined work with a hidden exam, and opens one draft pull request. You drive the CLI from chat: plan, show the user the plan and exam, run `taskwing approve` only after their yes, and report the result.

## What works today

| Part | Today |
|---|---|
| Driving TaskWing | Any agent with shell access (Claude Code, Codex, Cursor, Gemini CLI, Antigravity, Copilot) |
| Lead & exam writer | Host `claude` CLI by default (override via `TASKWING_LEAD_CMD` / `TASKWING_EXAM_CMD`; `--fast` cuts plan+exam time in half) |
| Workers | `claude`, `codex`, `opencode`, `gemini` (and `pi`, `prime`, `kimi`, `mistral` in boat); per-tier routing via `--route` |
| Sandboxes | `boat`, `docker` (`--provider docker`, zero-config via `taskwing setup`), or `--provider local` (no isolation) |

## Set up (once per machine and repo)

Check in order; stop at the first step needing the user:

1. **CLI:** Run `taskwing version` and `taskwing help`. If missing or no `approve` command, install:
   - Homebrew: `brew install josephgoksu/tap/taskwing` (or `brew upgrade taskwing`)
   - Go 1.24+: `go install github.com/josephgoksu/TaskWing/v2/cmd/taskwing@latest`
2. **Prerequisites:** Check `git var GIT_COMMITTER_IDENT`, `gh auth status` (optional with `--no-pr`), `claude auth status`, and `docker info` or `boat --version` + `taskwing config`. Never ask for or store user tokens.
3. **Skill & docs:** Install `SKILL.md` into `.agents/skills/taskwing/` and `.claude/skills/taskwing/`, add the `<!-- taskwing:start -->` block to `AGENTS.md` / `CLAUDE.md` / `GEMINI.md`, and ask before committing (runs require a clean working tree).

## Run a task

1. **Ready:** Ensure the working tree is clean (`git status --porcelain` is empty) and state the task in 1–2 sentences without pasted code.
   Pick `boat`, `docker` (`taskwing setup --provider docker`), or `--provider local --no-pr` (warn user: local has no isolation).
2. **Plan (takes 1–10 min; run in background if tool timeout < 15m):**
   ```bash
   taskwing run "<task>" --plan-only           # add --fast, --provider docker, or --provider local --no-pr
   ```
   For bug hunts, use `taskwing hunt "<area>" --plan-only`.
3. **Ask the user:** Show the plan, price tag, and every exam check word for word. Wait for one of:
   - **Yes** → step 4
   - **Add a check** → step 4 with `--check "<sentence>"`
   - **Plan again** → `rm -rf "${TASKWING_HOME:-$HOME/.taskwing}/runs/<run id>"`, then step 2
   - **Stop** → delete that run folder so its hidden exam doesn't stay on disk
4. **Build (background; takes 5–60 min):** Run the exact `taskwing approve` command printed in step 2:
   ```bash
   log="${TASKWING_HOME:-$HOME/.taskwing}/runs/$run/approve.log"
   nohup taskwing approve "$run" > "$log" 2>&1 &
   ```
   Tail `$log` periodically and update the user only on state changes. If interrupted, use `taskwing status` and `taskwing resume <run id>`.
5. **Report:** Share the exam score (`N of N checks passed`), receipt path, PR URL (or branch `taskwing/<run id>`), and any stuck agent log in `~/.taskwing/runs/<run id>/logs/`. Never merge or push to `taskwing/` branches.

## Rules

| Rule | What breaks without it |
|---|---|
| Never run `taskwing approve` or `--yes` without the user's yes in chat | Builds an unapproved plan on the user's budget |
| Never open `~/.taskwing/runs/<id>/exam/` or edit `taskwing_exam` files | Peeking invalidates the hidden exam |
| One run per repo at a time; clean working tree first | Concurrent runs collide; uncommitted work is skipped |
| Clean leftovers with `taskwing doctor --clean`, never by hand | Deleting a base box breaks future runs |

## Common errors

| Error | Fix |
|---|---|
| `you have uncommitted changes` | Commit or stash, then re-run |
| `claude CLI ... is not logged in` / `gh` not logged in | User runs `claude` (`/login`) or `gh auth login` (or `--no-pr`) |
| `no boat base box set` / `boat CLI is not installed` | `taskwing setup --provider docker`, `--provider local`, or `docs/guide.md` |
| `the repository moved since the plan` / `was already approved` | Plan again |
| Exit code 3 (`some checks failed`) | Report failed checks and rulings from the log / `receipt.json` |
