# TaskWing v2 spec

Continuous self-improvement for your software. Built on [PRINCIPLES.md](PRINCIPLES.md); where the two disagree, the principles win. One Go binary, terminal-first (`run`, `hunt`, `approve`, `resume`, `status`, `setup`, `config`, `doctor`, `demo`, `validate-plan`, `engine --json`, `version`).

## Flow

```mermaid
flowchart LR
  T[Task] --> L[Lead plans<br/>disjoint paths] --> E{{User approves<br/>hidden exam}}
  E --> W[N parallel agents<br/>in sandboxes] --> J[Join + conflict<br/>resolution]
  J --> X[Hidden exam in<br/>clean sandbox] --> S[Screenshots<br/>of the page] --> R[Review +<br/>one fix round] --> P[Draft PR +<br/>receipt] --> M((User merges))
```

| Stage | Who acts | Gate / outcome | What breaks without it |
|---|---|---|---|
| **1. Plan** | Lead splits task; engine validates split; fresh exam session writes checks + hidden tests | User approves (`y`), adds checks, or redoes (`r`) | Misread task burns a full run |
| **2. Build** | Engine logs dispatch, boots 1 sandbox per card (in topological `after` dependency waves, bounded by `--max-concurrent`), routes model, runs worker with `--stall-timeout` watchdog and in-box same-session retry on typed transient errors (`RateLimited`, `Stalled`, `ContextPressure`). The two agents of a seam can send each other short notes; a card with `browser: true` gets a real browser | All cards done, or user triggers early exam (`e`) | Overlapping edits cause conflicts |
| **3. Exam** | Host joins commits (lead resolves conflicts); hidden exam runs in clean box; up to `--max-repairs` bounded repair rounds on failure | Pass/fail + rulings | Pass depends on worker's leftover state |
| **3a. Screenshots** (inside stage 3, only when the plan has a `page`) | The engine starts the joined app in a clean sandbox and takes each url at phone and desktop width; again after a fix round whose work is kept | `shots/` + `receipt.json`, or a reason (`shots.unavailable`); never fails the run | The user has to run the branch to see the page, and the review judges a page it never saw |
| **3b. Review** (inside stage 3, off with `--no-review`) | The join session reads the diff from the base to the joined commit, opens the screenshots, and splits bugs into `code_findings` (dispatched to one fix round for named cards; none with `--max-repairs 0`, then join and exam again) and `test_findings` (reported to the human only, never sent to workers); a second session confirms which code findings are still open | Findings `open` or `fixed` (`code_findings` + `test_findings`) + `receipt.json`; never fails the run | Bugs the exam has no check for reach the PR unseen, or test critiques leak exam details to workers |
| **4. PR** | Host pushes `taskwing/<id>` and opens draft PR with proof, exam results, and receipt | User reviews and merges (TaskWing never merges) | Unreviewable code lands |

## Plan contract (`plan.json`)

```json
{
  "task": "Retry failed card payments for a week",
  "interface": "POST /payments/{id}/retry returns 202\nenv RETRY_DAYS",
  "cards": [{"id": "c1", "title": "Retry scheduler", "complexity": "medium", "after": [], "browser": true, "owns": ["billing/retry/**"], "prompt": "..."}],
  "seams": [{"between": ["c1", "c2"], "owner": "c1", "contract": "retry date in UTC"}],
  "page": {"start": "npm run build && npm start", "urls": ["http://localhost:3000/billing"]}
}
```

`after` is optional: a list of card IDs that must finish and join before this card starts. Wave 0 runs cards with no dependencies in parallel, joins them onto an intermediate ref, then starts wave 1 from that ref.

`browser` is optional: true only for a card that changes what a person sees or does on a web page that can be started inside the sandbox. Plans without it stay valid.

`page` is optional too, and counts only when a card has `browser: true`; otherwise it is ignored completely.

| Field | Rule | What breaks without it |
|---|---|---|
| `page.start` | Not empty. A shell command that starts the finished app from the repository root and stays in the foreground, with every install or build step that `prepare:` does not do | The app is not there, or nobody can tell that it ended |
| `page.urls` | 1 to 3, each `http://localhost` or `http://127.0.0.1` with a port from 1 to 65535 and no user name (`http://localhost:3000@evil.com/` is refused) | A stranger's page ends up in the pull request |
| `page.urls`: characters | No quote, backtick, backslash, space or control character | A url ends a quote in a shell command, or a line in the pull request |

Engine refuses plans (also checkable via `taskwing validate-plan` from stdin with path-scoped errors) with: overlapping `owns` (case-insensitive, `**`-aware), paths using `..` / absolute / whole-repo (`.`, `*`, `**`; a `[` is an ordinary letter), duplicate or unsafe card IDs, `after` referencing unknown card IDs or forming a dependency cycle, seams with unknown cards or missing owner, or any path containing `taskwing_exam`.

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
| Browser: image | The provider prepares its boxes at most once per run, before the first cards to build or repair of which one needs a browser, or before the screenshots | After a resume, a repair of a finished browser card, or the screenshots, run in a box without Chrome |
| Browser: source | `agent-browser` from the `PATH`; else, in a sandbox only, version 0.45.1 from npm | Local mode would install software on the user's machine |
| Browser: proof | Opened and closed once through `$TW_REPO.browser` before the agent starts (`browser.ready`), else `browser.unavailable` with a reason, and the agent is told | An agent claims to have looked at a page it never saw |

## Screenshots (exam stage)

| What | Rule | What breaks without it |
|---|---|---|
| Port | `curl` finds nothing on the port of any url before the app starts; else nothing is started or taken | In local mode the picture shows somebody else's app |
| App | Starts from the repository with bash, without the login variables of any agent, in a process group of its own; 4 minutes in all to answer at its urls, since `page.start` may install and build; always stopped, also after Ctrl-C | The app sends a login away, or stays on the user's machine |
| Sizes | 390x844 (`phone`), then 1280x800 (`desktop`). The size is set before the page is opened, and the page is opened again for each, after an empty one: Chrome does not load the same address with a `#` twice | A page that measured its width while it loaded looks wrong in the picture |
| Credentials | What the page shows (text, form fields, frames of the same site, open shadow roots) is scanned at each size, before the picture and again after it. When it holds a credential, cannot be read or is over 1 MB once, there is no picture of that url at any size, and one already taken is deleted | A key that only a wide screen or a second load shows ends up in a public pull request |
| Address | Checked at the same moments: scheme, host and port must be those of one of the plan's urls | A redirect puts a stranger's page, or another app of the user, into the pull request |
| Limits | 8 MB for each picture, PNG only with 8 bits per colour, at most 4000 wide, 30000 high and 40 million pixels; only the top 2400 pixels are kept. Of a page over these limits the part in the window is taken instead; 8 minutes for each take once its sandbox is ready | A hostile box fills this machine's memory, or holds the run up |
| Old pictures | Deleted before every take. A fix round that is thrown away takes none, because the first ones are right again | A picture shows code that is not on the branch |
| Problems | A problem with one url or picture costs only that one. After a fix round the second review session is told that it cannot see what has no picture. The first reason is in the terminal, in the event `shots.unavailable` (`reason`), in `receipt.json` and in the pull request | A flaky page stops good work, or a missing picture goes unnoticed |
| Pull request | `## Page`, before `## Pieces`. The images are in one commit without a parent, pushed to `refs/taskwing/shots/<id>` on origin; there is no local ref. A resumed run without pictures deletes the ones it pushed before. When the push fails, the pull request is still opened and says that they could not be uploaded | GitHub has no call that attaches an image, and on the branch the images would stay in the history |

## Exam & state on disk (`~/.taskwing/runs/<id>/`)

| Path | Contents | Rule |
|---|---|---|
| `plan.json` | Validated plan | Saved only after exam is written; redo deletes old exam first |
| `exam/checks.json` & `exam/exam.patch` | Plain sentences + hidden tests | Host and exam box only; never copied into worker boxes |
| `events.jsonl` | Append-only event log | Fsynced before every card dispatch (`card.dispatching`); powers `resume` and `status` |
| `run.meta.json` | The user's yes, their own checks, and the settings of the run | Written at the start and on approval, so `approve` and `resume` need no flags and no unapproved plan is ever built |
| `run.lock` | Held by the process working on the run; the system frees it on a crash | While it lives, no other `resume` or `doctor --clean` touches the run |
| `receipt.json` | Final proof, timings, cost, per-card tokens/cost/turns/tool_calls/tool_failures/usage_known (from key proxy or worker stream-json), the review's split findings (`review`: `code_findings` + `test_findings`), the notes between agents (`notes`: from, to, kind, text, and status `read`, `unread` or `refused`), `cards[].browser` when a card had a working browser, and the `screenshots` of the final branch (`url`, `size` `phone` or `desktop`, `file` such as `shots/1-phone.png`), with `no_screenshots` saying why some or all are missing | Written once the exam and the review ran; its presence means the run is done, so a stopped review never writes it |
| `shots/<n>-phone.png`, `shots/<n>-desktop.png` | The screenshots, `n` from 1 in the order of `page.urls` | Encoded on the host from pixels, never the bytes a sandbox sent |
| `logs/review-1.log`, `logs/review-2.log` | Prompt and answer of each review session | Without them nobody can check why a finding was marked fixed |

## Credentials & isolation

- **Lead / Exam writer / Join session:** User's host CLI (`--lead-agent` selects the harness; `TASKWING_LEAD_CMD`, `TASKWING_EXAM_CMD`, `TASKWING_JOIN_CMD` override individually; defaults pass `--strict-mcp-config`). The join session reads untrusted work (conflicts, failed checks, and both review sessions), so it has no shell, but it must be able to open image files to look at the screenshots; whatever it changes in the join worktree is reset and cleaned away.
- **Workers (API keys):** Host Key Proxy (`internal/proxy`) gives boxes per-card `tw-proxy-*` placeholders and base URLs; real keys never enter boxes.
- **Workers (subscriptions):** Sandbox provider (`boat`). TaskWing never holds subscription logins.
- **GitHub:** Host `gh` only. Worker, exam and page boxes are refused if they hold push credentials. Local mode strips GitHub/SSH/cloud env vars but is not a sandbox.

## Non-goals

A sandbox of our own · A hosted service · A desktop app (stays in git history at `e6f117d`) · Auto-merging PRs.
