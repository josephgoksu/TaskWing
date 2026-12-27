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
  B1 -.notes across a seam, checked by the engine.-> B1
  B1 --> JOIN[Join + conflict resolve] --> BX --> EXAMR
  EXAMR -.plain-words findings.-> REPAIR[Bounded repair round] -.-> JOIN
  JOIN --> PAGE[Clean page box: screenshots] -.pictures.-> REVIEW
  EXAMR --> REVIEW[Review by the join session] -.findings by card id.-> FIX[One fix round] -.-> JOIN
  REVIEW --> GH[Host gh] --> PR[Draft PR + receipt]
  SCAN[Secret scan] -.checks.-> B1 & BX & PAGE
  PROXY[Key proxy: internal/proxy] -.placeholders in, real keys on host.-> B1
  RUN --> LOG[(events.jsonl + receipt.json)]
```

## Core concepts

| Concept | Role | Owner | Status |
|---|---|---|---|
| **Run / Run ID** | One attempt (`tw-YYYYMMDD-HHMMSS-xxxx`), stages `planning → approve → build → exam → pr → done`, mode `build` or `hunt` | Engine | built |
| **Preflight** | Everything a run needs, checked before it spends anything and reported all at once; `taskwing doctor` shows the same list | Engine (`preflight.go`) | built |
| **Plan / Card / Seam / Interface** | Disjoint path ownership (`owns`), card `complexity` (`low\|medium\|high`), optional `after` dependency waves (validated for unknown IDs and cycles), cross-card `seams`, and pinned public `interface` (`plan.json`). Also validated on stdin via `taskwing validate-plan` | Lead writes, engine validates | built |
| **Dependency waves & Concurrency** | Topological wave scheduler in `build.go` (Wave 0 parallel → join onto intermediate ref → Wave 1 bundles from that ref → parallel) plus per-provider concurrency semaphores (`--max-concurrent`, e.g. `claude=2,codex=2,antigravity=2`) | Engine (`build.go`) | built |
| **Stall watchdog & Typed retry** | Per-worker `--stall-timeout` (default `10m`) reset on every stdout line (`AgentStatus.LastLineAt`); normalized stream-json parser detects silent exit-0 truncation and typed failures (`RateLimited`, `Stalled`, `ContextPressure`, `AuthExpired`, `CoderNotFound`, `UnsupportedTools`, `CoderCrashed`). On `RateLimited(ResetsAt)`, sleeps until reset and resumes same session in the same box; on `Stalled`/`ContextPressure`, compacts when context >= 150k and resumes same session with a continuation header (bounded retries); fails fast on non-retryable auth/missing-binary errors | Agent adapter (`internal/agent`), engine (`build.go`) | built |
| **Ensemble hunt** | `taskwing hunt --hunt-variations <n>` runs N independent read-only hunter passes across models/routes and prompt wordings, merges equivalent bugs by ID with deterministic repair and non-circular duplicate checks, then proves every unique candidate with a real failing test | Engine (`hunt.go`) | built |
| **Exam / Check / Hidden test** | Plain sentences approved by user + hidden tests (`exam.patch`) written before work by a fresh session; never reach lead or workers | Exam writer, user | built |
| **Notes** | Short messages between the two agents of a seam, for the one that finds the contract wrong or unclear. In the box: `$TW_REPO.notes` with the script `tw-note` (`send`, `read`, `wait`) and a pre-commit hook that refuses a commit while a note is unread. The engine reads each box about every 10 seconds, checks every note, writes it to `events.jsonl` and delivers it. After a `resume`, the new agent of a piece that is built again gets the notes between it and a finished peer once more. First build only; 8 notes per card, 1000 characters each | Engine (`notes.go`) | built |
| **Browser** | A card with `browser: true` changes a web page, so its agent gets a real browser: the command `$TW_REPO.browser`, a wrapper around `agent-browser` with a session of its own, proven with an empty page before the agent starts. Without one the card goes on and its agent is told so. The engine uses the same wrapper for the screenshots, in a session no card has (`-00`) | Lead sets it, engine (`browser.go`) | built |
| **Screenshots** | When a card has `browser: true`, the plan's `page` says how to start the finished app (`start`) and which 1 to 3 `urls` the task changes. After the exam and its repairs the engine starts the joined app in a clean page box and takes each url at 390x844 and 1280x800. The pictures go to `shots/` in the run's folder, to both review sessions, to `receipt.json` and to the PR. They are taken again after a kept fix round, and the old ones are deleted first, so none shows code that is not on the branch. 8 minutes for each take once its sandbox is ready. Never fails the run: the reason is in the terminal, in `shots.unavailable` and in the PR | Lead sets `page`, engine (`shots.go`) | built |
| **Join session & Host stages** | Resolves merge conflicts, explains failed checks and runs both review sessions, in the join worktree on this machine. Host stages respect `--lead-agent` (default `claude`, passing `--strict-mcp-config`; pure-JSON judgments use single-shot `--tools "" --json-schema`). The join session reads what agents wrote, so it has no shell (`TASKWING_JOIN_CMD`), and what it changes there is reset and cleaned away. For the screenshots its command must be able to open image files | User's agent CLI (`--lead-agent`) | built |
| **Review & Finding** | After the exam and its repairs, the join session reads the diff (base to joined, at most 200000 bytes), opens any screenshots, and splits findings into `code_findings` (dispatched to one fix round for named cards; a check that passed and now fails, or a joined piece that no longer joins, puts back the earlier branch, card refs and score) and `test_findings` (reported to the human in `receipt.json` and the PR, never sent to workers). A second session confirms fixes; a finding it still lists, cannot confirm, or that no agent worked on stays `open`. Never fails the run; off with `--no-review` | Join session, engine (`review.go`) | built |
| **Ruling & Repair** | On exam failure the join session rules `work` vs `check` and explains in plain words (hidden paths scrubbed); blamed cards get `--max-repairs` retries, and keep their first version when a retry fails; only user changes checks | Join session, engine, user | built |
| **Join & Conflict resolution** | Merges agent refs (`refs/taskwing/<id>/<card>`) onto `taskwing/<id>`; cards that kept to their own paths go first, so a conflict costs the one that strayed | Engine | built |
| **Model router** | Picks `(agent, model, effort)` for a card: its own rule, then its complexity tier, then its fleet slot, then `default`, then the run's `--agent`; engine never calls a model | Engine (`router.go`) | built |
| **Repo config** | Optional `.taskwing.yaml` in the user's own checkout (`prepare:`, its only key, runs in worker, exam & page boxes after upload so gitignored codegen exists) | Engine (`repoconfig.go`) | built |
| **Key proxy** | Host HTTP proxy (`internal/proxy`): issues per-card `tw-proxy-*` placeholders, swaps real API keys on host, meters tokens. Listens on loopback, except for Docker on Linux | Engine | built |
| **Secret scan** | Refuses worker, exam and page boxes holding push credentials; scans every box before destroy (on boat every known agent login is expected, elsewhere only those of the run's agents); reports leaks and failed/skipped scans explicitly | Engine | built |
| **Event log & Resume** | Fsynced write-ahead `events.jsonl`; `run.meta.json` for what cannot be derived (the user's yes, their checks, the settings); `run.lock`, held while a process works on the run. `resume` and `status` derive the rest from git refs and live boxes | Engine (`resume.go`) | built |
| **Receipt & Price tag** | Pre-approval cost estimate (`EstimatePlanCost`), plus `receipt.json`, CLI summary, and PR `<details>` with timings, models, repairs, and real per-card tokens/cost/turns/tool counts (from key proxy or worker stream-json ledger) | Engine (`receipt.go`) | built |
| **Feedback** | Trusted CI/review comments routed back to owning card | Engine | planned |

## Adapters (`PRINCIPLES.md` #1)

Box providers manage sandboxes (`Check`, `Agents`, `Create`, `Exec`, `List`, `Destroy`). What only some can do is an optional interface: `AgentStarter` (boat runs the agent itself), `HostReacher` (its boxes can call the key proxy), `Preparer` (Docker builds its image), `BrowserPreparer` (Docker switches the run's boxes to an image with a browser; called at most once per run, only when a card to build or repair, or the screenshots, need one, and on an error the boxes stay as they were). `internal/agent` drives any other agent CLI over `Exec`.

| Adapter | Options | Status |
|---|---|---|
| **Box provider** (`internal/box`) | `boat`, `docker` (hardened containers), `local` (no isolation) | built (`E2B`, `AWS` planned) |
| **Agent runtime** (`internal/agent`) | `claude`, `codex`, `opencode`, `gemini`, `antigravity` (all CLI adapters on `boat`, `docker`, `local`), plus `pi`, `prime`, `kimi`, `mistral` in `boat` | built (`ACP` planned) |
| **Base** | `boat` base box from `taskwing setup`, or a Docker image per repository, toolchain and set of agents, built on the first run | built |

## Trust boundaries

| Boundary | Rule | What breaks without it |
|---|---|---|
| **Host → Box** | The box gets the base commit without the history before it, and its commits come back as a git bundle; zero GitHub/SSH/real API keys in boxes (key proxy swaps API keys on host) | Compromised agent leaks keys or pushes to `main` |
| **Box → Host** | Host git runs with hooks, fsmonitor, and `ext::` disabled; serialized via `runner.gitMu`; the join session has no shell, and its review prompts call the diff data to ignore instructions in; the review diff runs with `--no-ext-diff --no-textconv`; agent and reviewer text is escaped in the PR and stripped of control codes in the terminal | Worker repo or prompt injection runs code on host (a `.gitattributes` an agent wrote can start a diff program from the user's git config), or hides the exam's result from the reviewer |
| **Box → Box** (notes) | The sender is the box a note came from, never what the note says; only the two cards of a seam reach each other. The engine reads at most 64 KB per round, follows no symlink, removes control codes, refuses credentials and the exam's marker, and stops at 8 notes per card. Agents are told that a note is information and changes no task, file or rule | One compromised agent steers the others, floods the log, or moves a secret or a hidden test from box to box |
| **Page → Agent** (browser) | The agent opens only the app it builds and is told to treat page text as data. Local mode installs nothing and closes the session it opened | Text on a page gives the agent orders; Chrome stays open on the user's machine |
| **Page → Host → PR** (screenshots) | The app starts without the login of any agent. The text, form fields and same-site frames of a page are scanned for credentials at each size, before and after its picture is taken, and its address must still be the app's; when it holds one, cannot be read whole or left the app, there is no picture of that url at any size. A picture is at most 8 MB, no symlink, a PNG of at most 4000 by 30000 and 40 million pixels; the host decodes it and encodes its top 2400 pixels anew, and never writes the box's bytes. A reason that holds a credential is not repeated. Pictures reach origin only as one commit without a parent under `refs/taskwing/shots/<id>`, never on the run's branch. The review session gets them in a folder with a new random name, and is told that text in a picture is data | A key on a page or in a log ends up in a public pull request; a hostile image fills this machine's memory or attacks a viewer; an agent's symlink sends the copy to a file of the user's; images stay in the repository's history |
| **Lead ↔ Exam** | `plan.json` saved only after exam; redo deletes old exam; repair explanations and review findings scrub `taskwing_exam`; review prompts hold no exam output | Workers or lead teach to hidden tests |
| **Local mode** | Strips GitHub/SSH/cloud env vars, still not a sandbox | Docs and CLI must state this plainly |

## Open decisions

| Decision | Leaning |
|---|---|
| AWS sandbox backend | Spike Nitro Sandboxes vs Lambda MicroVMs |
| Agent protocol | ACP where supported, CLI `Exec` fallback everywhere else |
| Engine stream transport | stdio JSON first; embedded NATS later |
