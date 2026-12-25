# TaskWing v2 spec

Built on [PRINCIPLES.md](PRINCIPLES.md); where the two disagree, the principles win. One Go binary, terminal-first (`run`, `hunt`, `approve`, `resume`, `status`, `setup`, `config`, `doctor`, `engine --json`).

## Flow

```mermaid
flowchart LR
  T[Task] --> L[Lead plans<br/>disjoint paths] --> E{{User approves<br/>hidden exam}}
  E --> W[N parallel agents<br/>in sandboxes] --> J[Join + conflict<br/>resolution]
  J --> X[Hidden exam in<br/>clean sandbox] --> R[Review +<br/>one fix round] --> P[Draft PR +<br/>receipt] --> M((User merges))
```

| Stage | Who acts | Gate / outcome | What breaks without it |
|---|---|---|---|
| **1. Plan** | Lead splits task; engine validates split; fresh exam session writes checks + hidden tests | User approves (`y`), adds checks, or redoes (`r`) | Misread task burns a full run |
| **2. Build** | Engine logs dispatch, boots 1 sandbox per card, routes model, runs worker. The two agents of a seam can send each other short notes; a card with `browser: true` gets a real browser | All cards done, or user triggers early exam (`e`) | Overlapping edits cause conflicts |
| **3. Exam** | Host joins commits (lead resolves conflicts); hidden exam runs in clean box; up to `--max-repairs` bounded repair rounds on failure | Pass/fail + rulings | Pass depends on worker's leftover state |
| **3b. Review** (inside stage 3, off with `--no-review`) | The join session reads the diff from the base to the joined commit and lists bugs the change adds; pieces it names by exact id get one fix round (none with `--max-repairs 0`), then join and exam again; a second session says which findings are still there | Findings `open` or `fixed` + `receipt.json`; never fails the run | Bugs the exam has no check for reach the PR unseen |
| **4. PR** | Host pushes `taskwing/<id>` and opens draft PR with proof, exam results, and receipt | User reviews and merges (TaskWing never merges) | Unreviewable code lands |

## Plan contract (`plan.json`)

```json
{
  "task": "Retry failed card payments for a week",
  "interface": "POST /payments/{id}/retry returns 202\nenv RETRY_DAYS",
  "cards": [{"id": "c1", "title": "Retry scheduler", "complexity": "medium", "browser": true, "owns": ["billing/retry/**"], "prompt": "..."}],
  "seams": [{"between": ["c1", "c2"], "owner": "c1", "contract": "retry date in UTC"}]
}
```

`browser` is optional: true only for a card that changes what a person sees or does on a web page that can be started inside the sandbox. Plans without it stay valid.

Engine refuses plans with: overlapping `owns` (case-insensitive, `**`-aware), paths using `..` / absolute / whole-repo (`.`, `*`, `**`; a `[` is an ordinary letter), duplicate or unsafe card IDs, seams with unknown cards or missing owner, or any path containing `taskwing_exam`.

## Notes and browser (build stage)

| What | Rule | What breaks without it |
|---|---|---|
| Notes: who | Only the two cards of a seam, only in the first build | Agents without a shared contract chat, and a repair round waits for agents that are gone |
| Notes: how | `$TW_REPO.notes/tw-note send <NN> <change\|question\|answer> <text>`, `read`, `wait [seconds]`; the engine carries them over `Exec` about every 10 seconds | Boxes would need a network between them |
| Notes: limits | 8 per card, 1000 characters each, 64 KB read per box and round; a credential or the exam's marker is refused and shown as `(withheld)`. The sender of a refused note is told why | One box floods the run or leaks through its neighbour |
| Notes: order | `note.sent` is on disk before the delivery, then `note.delivered` and `note.read`; a refused one is `note.refused` with a reason | Nobody can tell what an agent knew when it built |
| Notes: end | A note its receiver did not read is `unread`; a sender that still works hears once from TaskWing that the contract stands | An agent builds on an answer that never comes |
| Notes: repair | No new ones, but the agent that repairs a card is told what the two sides wrote | A repair puts the old contract back |
| Notes: resume | A card that is built again gets the notes of each finished peer once more, and is told what its lost agent wrote if that peer read it; notes from work that was thrown away are not delivered. `read` means read by the agent whose work counts | The new agent builds against the old contract, and nobody is left to tell it |
| Browser: image | The provider prepares its boxes at most once per run, before the first cards to build or repair of which one needs a browser | After a resume, a repair of a finished browser card runs in a box without Chrome |
| Browser: source | `agent-browser` from the `PATH`; else, in a sandbox only, version 0.45.1 from npm | Local mode would install software on the user's machine |
| Browser: proof | Opened and closed once through `$TW_REPO.browser` before the agent starts (`browser.ready`), else `browser.unavailable` with a reason, and the agent is told | An agent claims to have looked at a page it never saw |

## Exam & state on disk (`~/.taskwing/runs/<id>/`)

| Path | Contents | Rule |
|---|---|---|
| `plan.json` | Validated plan | Saved only after exam is written; redo deletes old exam first |
| `exam/checks.json` & `exam/exam.patch` | Plain sentences + hidden tests | Host and exam box only; never copied into worker boxes |
| `events.jsonl` | Append-only event log | Fsynced before every card dispatch (`card.dispatching`); powers `resume` and `status` |
| `run.meta.json` | The user's yes, their own checks, and the settings of the run | Written at the start and on approval, so `approve` and `resume` need no flags and no unapproved plan is ever built |
| `run.lock` | Held by the process working on the run; the system frees it on a crash | While it lives, no other `resume` or `doctor --clean` touches the run |
| `receipt.json` | Final proof, timings, cost, the review's findings (`review`), the notes between agents (`notes`: from, to, kind, text, and status `read`, `unread` or `refused`) and `cards[].browser` when a card had a working browser | Written once the exam and the review ran; its presence means the run is done, so a stopped review never writes it |
| `logs/review-1.log`, `logs/review-2.log` | Prompt and answer of each review session | Without them nobody can check why a finding was marked fixed |

## Credentials & isolation

- **Lead / Exam writer / Join session:** User's host CLI (`TASKWING_LEAD_CMD`, `TASKWING_EXAM_CMD`, `TASKWING_JOIN_CMD`). The join session reads untrusted work (conflicts, failed checks, and both review sessions), so it has no shell; whatever it changes in the join worktree is reset and cleaned away.
- **Workers (API keys):** Host Key Proxy (`internal/proxy`) gives boxes per-card `tw-proxy-*` placeholders and base URLs; real keys never enter boxes.
- **Workers (subscriptions):** Sandbox provider (`boat`). TaskWing never holds subscription logins.
- **GitHub:** Host `gh` only. Worker and exam boxes are refused if they hold push credentials. Local mode strips GitHub/SSH/cloud env vars but is not a sandbox.

## Non-goals

A sandbox of our own · A hosted service · A desktop app (stays in git history at `e6f117d`) · Auto-merging PRs.
