# TaskWing architecture

Source of truth for every concept, adapter, and trust boundary. Rules:
- Every change that adds, renames, or removes a concept updates this file in the same PR (otherwise map and code drift).
- Every concept has one name across code, CLI, and docs (otherwise two words name one thing).

## System overview

```mermaid
flowchart TB
  U((User)) --> CLI[CLI / JSON stream / Skill] --> RUN[Engine: Go binary]
  RUN --> LEAD[Lead agent, host] --> PLANCHK[Plan check]
  RUN --> EW[Exam writer, host] --> EXAMR[Exam runner]
  RUN --> ROUTER[Model router] --> AR[Agent adapter: internal/agent]
  RUN --> BP[Box adapter: internal/box] --> B1[Worker boxes] & BX[Clean exam box]
  B1 --> JOIN[Join + conflict resolve] --> BX --> EXAMR
  EXAMR -.plain-words findings.-> REPAIR[Bounded repair round] -.-> JOIN
  EXAMR --> GH[Host gh] --> PR[Draft PR + receipt]
  SCAN[Secret scan] -.checks.-> B1 & BX
  PROXY[Key proxy: internal/proxy] -.placeholders in, real keys on host.-> B1
  RUN --> LOG[(events.jsonl + receipt.json)]
```

## Core concepts

| Concept | Role | Owner | Status |
|---|---|---|---|
| **Run / Run ID** | One attempt (`tw-YYYYMMDD-HHMMSS-xxxx`), stages `planning → approve → build → exam → pr → done`, mode `build` or `hunt` | Engine | built |
| **Plan / Card / Seam / Interface** | Disjoint path ownership (`owns`), card `complexity` (`low\|medium\|high`), cross-card `seams`, and pinned public `interface` (`plan.json`) | Lead writes, engine validates | built |
| **Exam / Check / Hidden test** | Plain sentences approved by user + hidden tests (`exam.patch`) written before work by a fresh session; never reach lead or workers | Exam writer, user | built |
| **Ruling & Repair** | On exam failure, exam session rules `work` vs `check` and explains in plain words (hidden paths scrubbed); blamed cards get `--max-repairs` retries; only user changes checks | Exam writer, engine, user | built |
| **Join & Conflict resolution** | Merges agent refs (`refs/taskwing/<id>/<card>`) onto `taskwing/<id>`; lead resolves merge conflicts in the isolated join worktree | Engine, lead | built |
| **Model router** | Picks `(agent, model, effort)` per complexity tier, explicit card ID, or fleet-mix slot (`--route`, `--lead-model`, `--exam-model`, `--fast`); engine never calls a model | Engine (`router.go`) | built |
| **Repo config** | Optional `.taskwing.yaml` read from the trusted host commit (`prepare:` runs in worker & exam boxes after upload so gitignored codegen exists) | Engine (`repoconfig.go`) | built |
| **Key proxy** | Host HTTP proxy (`internal/proxy`): issues per-card `tw-proxy-*` placeholders, swaps real API keys on host, passively meters tokens | Engine | built |
| **Secret scan** | Refuses worker and exam boxes holding push credentials; scans every box before destroy; reports leaks and failed/skipped scans explicitly | Engine | built |
| **Event log & Resume** | Fsynced write-ahead `events.jsonl` (`card.dispatching`, `card.fetched`), `run.meta.json`, `taskwing resume` and `taskwing status` derive state from git refs + live boxes | Engine (`resume.go`) | built |
| **Receipt & Price tag** | Pre-approval cost estimate (`EstimatePlanCost`), plus `receipt.json`, CLI summary, and PR `<details>` with timings, models, repairs, tokens/cost | Engine (`receipt.go`) | built |
| **Feedback** | Trusted CI/review comments routed back to owning card | Engine | planned |

## Adapters (`PRINCIPLES.md` #1)

Box providers only manage sandboxes (`Create`, `Exec`, `List`, `Destroy`, optional `Copier` + `Capabilities`); `internal/agent` drives any agent CLI over `Exec` (or native `boat prompt`).

| Adapter | Options | Status |
|---|---|---|
| **Box provider** (`internal/box`) | `boat`, `docker` (hardened containers + `docker cp`), `local` (no isolation) | built (`E2B`, `AWS` planned) |
| **Agent runtime** (`internal/agent`) | `claude`, `codex`, `opencode`, `gemini`, plus `antigravity`, `pi`, `prime`, `kimi`, `mistral` in boat | built (`ACP` planned) |
| **Base** | `boat` base box or Docker image built by `taskwing setup` | built |

## Trust boundaries

| Boundary | Rule | What breaks without it |
|---|---|---|
| **Host → Box** | Code moves as git bundles; zero GitHub/SSH/real API keys in boxes (key proxy swaps API keys on host) | Compromised agent leaks keys or pushes to `main` |
| **Box → Host** | Host git runs with hooks, fsmonitor, and `ext::` disabled; serialized via `runner.gitMu` | Worker repo runs code on host or races `.git` locks |
| **Lead ↔ Exam** | `plan.json` saved only after exam; redo deletes old exam; repair explanations scrub `taskwing_exam` | Workers or lead teach to hidden tests |
| **Local mode** | Strips GitHub/SSH/cloud env vars, still not a sandbox | Docs and CLI must state this plainly |

## Open decisions

| Decision | Leaning |
|---|---|
| AWS sandbox backend | Spike Nitro Sandboxes vs Lambda MicroVMs |
| Agent protocol | ACP where supported, CLI `Exec` fallback everywhere else |
| Engine stream transport | stdio JSON first; embedded NATS later |
