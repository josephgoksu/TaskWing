# Using TaskWing

```text
1/4 Plan          lead splits into disjoint paths · separate session writes hidden exam · you approve
2/4 Build         one sandbox and agent per piece, in parallel
3/4 Exam          joined on one branch (lead resolves conflicts) · hidden exam · bounded auto-repair
4/4 Pull request  pushed from host · draft PR with receipt · sandboxes deleted
```

## 1. Install & prerequisites

```bash
brew install josephgoksu/tap/taskwing
# or: go install github.com/josephgoksu/TaskWing/v2/cmd/taskwing@latest
```

| Tool | Needed for | What breaks without it |
|---|---|---|
| `bash`, `git` | Every command, bundle and join | Nothing starts |
| `claude` (logged in) | Default host lead and exam writer | No plan or exam |
| `gh` (logged in) | Opening draft PRs (skip with `--no-pr`) | No pull request |
| `docker` or `boat` | Isolated sandboxes (skip with `--provider local`) | Run stops before planning |

## 2. Quick start & choosing a sandbox

**Preview the live swarm right now (no login or setup needed):**
```bash
taskwing demo                         # animated 4-agent swarm board (--agents 8 for larger fleets)
```

**Zero-flag setup (auto-detects signed-in boat or running Docker):**
```bash
taskwing setup                        # alias: taskwing init — detects boat or Docker and saves defaults
taskwing run "add billing retries, with tests"
```

**Local (try in 2 minutes, no isolation):** strips GitHub/SSH/cloud tokens from env, but runs on your machine.
```bash
taskwing run "add a /health endpoint with tests" --provider local --no-pr
```

**Docker (isolated local containers + host key proxy):**
```bash
taskwing setup --provider docker      # detects stack, builds base image, saves provider + docker-image
export ANTHROPIC_API_KEY=...          # stays on host; boxes get tw-proxy-* placeholders only
taskwing run "add discount codes, with tests" --fast
```

**Boat (cloud sandboxes with subscription logins):**
```bash
taskwing setup --provider boat        # ensures tw-agents env + base box and saves config defaults
taskwing run "add billing retries, with tests"
```

| Rule | What breaks without it |
|---|---|
| Never name a base box starting with `taskwing` | `taskwing doctor --clean` treats it as a leftover |
| Never use `--no-env` on boat | Agent login is missing and `boat prompt` fails |
| Save/snapshot boat base within 14 days | Stopped boxes expire after 14 days |

## 3. Interactive controls

At the plan prompt: `y` starts · `n` stops · `r` asks for a new plan · any other sentence adds your own check (its tests are written while agents build). During the build: `e` + Enter runs the exam now with work so far.

## 4. Flags & environment

| Flag | Env / Config | What it does |
|---|---|---|
| `--provider` | `TASKWING_PROVIDER` / `provider` | `boat` (default), `docker`, or `local` |
| `--boat-base` / `--boat-env` | `TASKWING_BOAT_BASE`, `TASKWING_BOAT_ENV` / `boat-base`, `boat-env` | Boat base box ID and environment |
| `--docker-image` | `TASKWING_DOCKER_IMAGE` / `docker-image` | Docker base image (auto-detected if empty) |
| `--agent` / `--model` / `--effort` | `TASKWING_AGENT`, `TASKWING_MODEL`, `TASKWING_EFFORT` | Worker runtime (`claude`, `codex`, `opencode`, `gemini`, `antigravity`, `pi`, `prime`, `kimi`, `mistral`), model, effort |
| `--route` | `TASKWING_ROUTES` / `routes` | Per-tier or fleet-mix routing, e.g. `2xclaude:opus-5-5:high,2xantigravity:gemini-4-neon:high` |
| `--prepare` | `TASKWING_PREPARE` / `.taskwing.yaml` (`prepare:`) | Command run in worker & exam boxes after upload (e.g. `make gen` for gitignored codegen) |
| `--lead-model` / `--exam-model` | `TASKWING_LEAD_MODEL`, `TASKWING_EXAM_MODEL` | Model override for host `claude -p` lead/exam |
| `--fast` | — | Fast planning/exam tier (defaults lead & exam to `sonnet`) |
| `--max-cards` / `--max-repairs` | — | Max parallel pieces (default 4) / repair rounds on failure (default 1; `0` disables) |
| `--no-resolve` / `--key-proxy` | — | Disable lead merge-conflict resolution / force host Key Proxy in local mode |
| `--yes` / `--plan-only` / `--no-pr` / `--keep` | — | Skip prompts / stop after plan / keep branch local / keep boxes |

Other env vars: `TASKWING_LEAD_CMD`, `TASKWING_EXAM_CMD`, `TASKWING_HUNT_CMD`, `TASKWING_LOCAL_AGENT`, `TASKWING_BOAT_BIN`, `TASKWING_DOCKER_BIN`, `TASKWING_HOME` (default `~/.taskwing`), `TASKWING_OPENAI_BASE_URL` + `TASKWING_COMPAT_API_KEY` (Ollama/vLLM/OpenAI-compatible open-weight endpoints).

## 5. From a coding agent, resume & bug hunt

```bash
# Two-step approval (used by skills/taskwing/SKILL.md)
taskwing run "<task>" --plan-only
taskwing approve <run id> [--check "<sentence>"]

# Resume an interrupted run without redoing completed pieces
taskwing status [run id]
taskwing resume [run id]

# Prove bugs with failing tests, then fix in parallel
taskwing hunt ["<area>"] --no-pr
```

| Rule | What breaks without it |
|---|---|
| `approve` and `resume` run in the same repo at the same commit | Exam tests were written against that commit |
| Delete an unapproved plan before planning again (`rm -rf ~/.taskwing/runs/<id>`) | Hidden exam stays on disk where the next lead could read it |

## 6. Artifacts & exit codes

- `~/.taskwing/runs/<id>/`: `plan.json`, `run.meta.json`, `receipt.json`, `exam/`, `exam-results.json`, `pr-body.md`, `events.jsonl`, `logs/`
- Branch: `taskwing/<id>` · Cleanup: `taskwing doctor [--provider boat|docker|local] [--clean]`
- Exit codes: `0` done · `1` error/stopped · `2` usage · `3` some exam checks failed
