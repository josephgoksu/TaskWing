---
name: taskwing
description: Run one coding task as a team of coding agents with TaskWing, each agent in its own sandbox, ending in one draft pull request checked by a hidden exam. Use when the user mentions TaskWing, wants a feature built by several agents in parallel, wants a swarm or team of agents on one task, or wants bugs found and each proven with a failing test. Also use to install or set up TaskWing in a repository.
---

# TaskWing

Continuous self-improvement for your software: TaskWing turns one task into parallel sandboxed agents, checks their joined work with a hidden exam, reviews it, sends the problems back to the agents, and opens one draft pull request. You drive the CLI from chat: plan, show the user the plan and the exam, build only after their yes, report the result.

## Set up (once per machine and repo)

1. **CLI:** run `taskwing version`. If it is missing or older than v2.0.0-alpha.14:
   - Homebrew: `brew install josephgoksu/tap/taskwing` (or `brew upgrade taskwing`)
   - Go 1.24+: `go install github.com/josephgoksu/TaskWing/v2/cmd/taskwing@latest`
2. **What is missing:** run `taskwing doctor` in the repository. Each ✗ says how to fix it. Logins and keys are the user's to enter: never ask for a token, and never store one.
3. **Sandbox,** if doctor finds none, is the user's choice:
   | Choice | They need |
   |---|---|
   | boat (cloud) | the boat CLI, signed in, then `taskwing setup` |
   | Docker | Docker running and an API key exported, e.g. `ANTHROPIC_API_KEY` |
   | `--provider local --no-pr` | nothing, but say it: the agents run on their machine with **no isolation** |
4. **Skill:** copy this file to `.agents/skills/taskwing/SKILL.md` (for Claude Code also `.claude/skills/taskwing/SKILL.md`) and add this to the instructions file the repo already has (AGENTS.md, CLAUDE.md or GEMINI.md). Ask before committing it; a run needs a clean working tree.
   ```md
   <!-- taskwing:start -->
   For a task that several agents could build in parallel, load the skill named `taskwing`.
   <!-- taskwing:end -->
   ```

## Run a task

1. **Plan** (1 to 10 minutes; run it in the background if your tool stops earlier). State the task in one or two sentences, without pasted code:
   ```bash
   taskwing run "<task>" --plan-only
   ```
   Bugs instead of a feature: `taskwing hunt "<area>" --plan-only`. Quicker planning: `--fast`. A run reviews the joined change after the exam; only when the user asks, skip that with `--no-review`.
2. **Ask the user.** Show the pieces, the estimate and every exam check word for word. If the plan has a `page:` line, show it too and say that TaskWing will start that app and put screenshots of it into the pull request; in a public repository they are public. Then wait:
   | They say | You do |
   |---|---|
   | yes | step 3 |
   | yes, and it must also ... | step 3 with `--check "<sentence>"` for each addition |
   | plan again, or stop | delete the plan, so its hidden exam does not stay on disk: `rm -rf "${TASKWING_HOME:-$HOME/.taskwing}/runs/<run id>"` |
3. **Build** (5 to 60 minutes, in the background). It repeats the settings of the plan, so it needs no other flags:
   ```bash
   run=<run id>
   nohup taskwing approve "$run" > "${TASKWING_HOME:-$HOME/.taskwing}/runs/$run/approve.log" 2>&1 &
   ```
   Look with `taskwing status` now and then; tell the user only what changed. It also says why a run stopped and the command that goes on from there.
4. **Report** the score (`N of N checks passed`), the pull request or the branch `taskwing/<run id>`, and each failed check with its reason. Then the review: its `Review:` line, and each finding still open with its place and problem (they are in `receipt.json` under `review` and in the pull request under **Review**). A review that could not run is not "nothing found": say so. Do not merge, and do not push to `taskwing/` branches.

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
| `N things to fix first` | Each line says how; `taskwing doctor` checks again |
| `the repository moved since the plan` | `git checkout` the commit it names, or plan again |
| `session has expired` in boat | The user signs in to the agent again in boat's settings |
| `stopped`, or it was interrupted | `taskwing resume <run id>` |
| exit code 3 | Some checks failed: report which and why; the work is on the branch |
