# TaskWing features

Status: ✅ built · 🟡 partial · ⬜ planned · — dropped. Rules: update status in the same PR as code (otherwise nobody knows what is real); every 🎤 talk feature must be built before 10 Feb 2027.

```mermaid
pie showData
  title Features by status
  "Built" : 53
  "Partial" : 5
  "Planned" : 15
```

## Run & Hunt

| ID | Feature | Status | Milestone | Note |
|---|---|---|---|---|
| R1–R8 | `run`, lead split, plan check, pinned interface, parallel boxes, join, draft PR, live board | ✅ | PoC | 🎤 R4 pinned interface |
| R9 | Lead resolves conflicts at join | ✅ | M1 | Resolves in isolated join worktree (`--no-resolve` disables) |
| R10 | Durable `resume` with no duplicate boxes | ✅ | M1 | Keeps built pieces, the user's checks and the run's settings; refuses an unapproved plan or a run still going |
| R11 | Trusted PR feedback (CI/reviews → owning card) | ⬜ | Later | Confirmed writers and exact bot logins only |
| R12 | Cross-seam notes between agents | ✅ | Later | `tw-note` in the box, carried and checked by the engine; in `receipt.json` and the PR, where an unread `change` is marked. `resume` delivers them again to a piece that is built again |
| R13 | Box heartbeats | ⬜ | Talk | 🎤 Quiet boxes marked stuck |
| H1–H4 | `hunt`, failing-test proof, blind fixers, bugs PR table | ✅ | PoC | 🎤 4/4 bugs on Osprey |
| H5–H6 | Hunt on `main` skipping fixed bugs; isolate existing-test check | ⬜ | M1 | |
| H7 | Flag risky fixes (scoring, public API, migrations) | ⬜ | Later | |

## Exam

| ID | Feature | Status | Milestone | Note |
|---|---|---|---|---|
| E1–E5, E8–E9 | Hidden exam, clean exam box, approval, user checks, redo (`r`), exam now (`e`) | ✅ | PoC / M1 | |
| E6 | Ruling (`work` vs `check`) + bounded repair loop | ✅ | M1 | Up to `--max-repairs`; only user alters checks |
| E7 | Plain-words failure explanation | ✅ | M1 | Scrubs `taskwing_exam` paths before reaching workers |
| E10 | Review after the exam, with one fix round | ✅ | M1 | Join session lists bugs the change adds; named pieces get one fix round (undone if it costs a passing check or a joined piece); a second session confirms fixes; in the PR, `receipt.json` and the summary; `--no-review` turns it off |

## Sandboxes & Safety

| ID | Feature | Status | Milestone | Note |
|---|---|---|---|---|
| S1–S3, S9 | `boat`, `local`, git bundles over exec, `doctor --clean` | ✅ | PoC | 🎤 S1 |
| S4 | Separate Box and Agent adapters (`internal/box`, `internal/agent`) | ✅ | Talk | Optional: `AgentStarter`, `HostReacher`, `Preparer`, `BrowserPreparer` |
| S5–S6 | E2B & AWS box providers | ⬜ | Talk | 🎤 |
| S7 | Docker box provider (`--provider docker`) | ✅ | Later | Image per repository, built on the first run; agents reach only the key proxy's placeholder. A second image with a browser, only when a card needs one |
| S8 | `taskwing setup` & `.taskwing.yaml` `prepare:` | ✅ | M1 | Optional for Docker; makes the boat base box; runs bootstrap hook |
| X1–X6 | Push-cred refusal (worker + exam), complete secret scan, host push, Key Proxy (`internal/proxy`), safe host git, local env strip | ✅ | PoC / Talk | 🎤 X4 key proxy meters per-card tokens |

## Agents, Proof & Clients

| ID | Feature | Status | Milestone | Note |
|---|---|---|---|---|
| A1–A2 | Claude Code runtime, `--model` / `--effort` | ✅ | PoC | |
| A3 | Second runtime (`antigravity`, `codex`, `opencode`, `gemini`, etc.) | ✅ | Talk | 🎤 Antigravity and Claude built #61 together on boat; the others are wired in, without a live run yet |
| A4 | Non-Claude / open-weight model proven live | 🟡 | Talk | 🎤 Gemini proven through Antigravity; no open-weight model yet (Key Proxy + OpenRouter/compat ready) |
| A5 | Model router (`--route`, `--lead-model`, `--exam-model`, `--fast`) | ✅ | Talk | 🎤 Per complexity tier (`low\|medium\|high`), per card, or `Nx...` fleet mix |
| A6 | Non-Claude lead & exam writer (`TASKWING_LEAD_CMD` / `EXAM_CMD`) | 🟡 | Talk | Any command supported |
| A7 | ACP protocol adapter | ⬜ | Later | |
| A8 | Real browser for cards that change a web page | ✅ | Later | The lead sets `browser`; `agent-browser` behind a wrapper with its own session; without one the card goes on and says so |
| A9 | Screenshots of the finished page in the review and the PR | ✅ | Later | The lead sets `page` (start command, 1 to 3 urls); phone and desktop width, taken from the joined work in a clean sandbox after the exam, and again after a kept fix round; in the PR, `receipt.json` and `shots/`. Without them the run goes on and gives the reason |
| P1–P4 | Fsynced `events.jsonl`, agent logs, `receipt.json`, pre-approval price tag | ✅ | PoC / Talk | 🎤 P1, P3 |
| P5–P7 | 30s replay GIF, live preview port, decisions log | ⬜ | Talk / Later | |
| C1, C3–C5 | CLI (`run`, `hunt`, `approve`, `resume`, `status`, `setup`, `config`, `doctor`, `engine`), JSON stream, agent skill | ✅ | PoC / M1 / Talk | |
| C2 | `status` (built), `answer`, `attach`, `stop` (planned) | 🟡 | M1 | `status` says why a run stopped and what to run next |
| C6 | Two minutes from install to first sandboxed agent | 🟡 | Talk | Docker: image, plan and exam to a started agent in 58 s; not yet timed with a real API key |
| C7 | ~~Desktop app~~ | — | — | Dropped 2026-11-22 (at `e6f117d`) |
| C8 | Homebrew, Linux packages, archives, `go install` | 🟡 | M1 | Shipping `v2.0.0-alpha.N`; no stable v2 yet |
| J1 | AGPL-3.0 + NOTICE | ✅ | Talk | 🎤 |
| J2–J5 | README pitch alignment, IP clause, trademark, subscription terms check | ⬜ | Talk / Later | |
