# Engine protocol

The engine is the `taskwing` binary. `taskwing engine --json` runs tasks for a script, an editor or another front end, over stdin and stdout. Each message is one JSON object on one line, with a string `type`. A client should ignore lines that aren't JSON objects with a `type`, and lines over 1 MiB.

To stop, a client closes the engine's stdin. The engine then stops its agents, deletes their sandboxes (unless it was started with `--keep`) and exits. A run in progress ends with a `run.error` that says it was stopped.

The engine's first line is `engine.hello`. An engine that exits before sending any event is missing or too old (an older `taskwing` has no `engine` command).

## Events (engine to client)

| type | fields | meaning |
|---|---|---|
| `engine.hello` | `version, protocol, can[]` | The engine is up and speaks this protocol. `version` is always set (`dev` for a source build). `can` lists the optional commands it handles; a client should not send the rest. No `can` means all of them. |
| `run.created` | `run: {id, repo, task, created_at}` | A run exists. |
| `plan.ready` | `run_id, cards[{id, title, owns[], proof:{kind}}], names[], checks[{id, text, added_by}], page?{start, urls[]}` | The lead's split and the exam sentences. `page` is there when TaskWing will start the finished app with `start` and take screenshots of `urls`; they go to origin with the pull request, so a client should show it. `kind` is `page`, `request`, `test`, `file` or `timeline`. |
| `run.stage` | `run_id, stage, paused?` | `planning`, `approve`, `build`, `exam`, `pr` or `done`. `paused` is reserved, not built. |
| `card.update` | `run_id, card{id, state, detail?, proof?{kind, text, status?}}` | `state` is `waiting`, `working`, `passed`, `done` or `stuck`; `needs` is reserved, not built. `proof` is left out when there is none, never `null`. |
| `exam.result` | `run_id, checks[{id, result}]` | `result` is `pass` or `fail`. Sent once, after the exam's repair rounds and the review, so it holds the final score. |
| `pr.opened` | `run_id, number, url, draft` | The draft pull request. Sent only with a real `https://` URL and number. |
| `run.error` | `run_id, message` | The run stopped on an error before the exam could decide it (no such repository, a dirty working tree, a sandbox that would not start). When several things are missing, `message` names them all, one per line. `run.finished` with `ok: false` follows. |
| `run.finished` | `run_id, ok, secrets_found, ended_at` | `ok: false` means the exam failed or the run stopped. Nothing was pushed, unless `run.error` says `gh pr create failed`: the branch and the screenshots are pushed first, so `taskwing/<run id>` and, when there are any, `refs/taskwing/shots/<run id>` are then on the remote. |

## Commands (client to engine)

| type | fields |
|---|---|
| `run.start` | `repo, task, sandbox, models, no_pr?` |
| `plan.approve` | `run_id, checks[{id, text, added_by}]` (the user may add checks; each needs its own `id`, not `k1`, `k2`... which are the exam's, and one without an `id` is ignored) |
| `plan.redo` | `run_id` |
| `exam.now` | `run_id` |
| `run.pause` / `run.resume` | `run_id` (reserved, not built) |

## The taskwing engine

`taskwing engine --json` (`internal/engine/stream.go`) runs the same plan, exam, build, join, exam and pull request steps as `taskwing run`. What it does with each field:

| Field | Meaning |
|---|---|
| `repo` | An absolute folder on this machine (or `~/...`), or a GitHub `owner/name`. A GitHub repository is cloned once with the GitHub CLI into `~/.taskwing/repos/owner/name` and reset to its default branch before each run, so only one run at a time may use it (a second gets `run.error`). A folder must be a git repository with no uncommitted changes. |
| `sandbox` | `boat`, `docker` or `local`; left out, the user's own default (as `taskwing run` picks it). The old label `Local folders` is still accepted. Local is for trying it: agents run on this machine with your own login and no isolation (GitHub and SSH tokens are removed from their environment), and a client should say so. Every other setting comes from the same environment and `taskwing config` as `taskwing run`: models, repair rounds, conflict resolution, the image. |
| `models` | One coding agent for every box, in any case: `claude`, `codex`, `opencode`, `gemini`, `antigravity`, `pi`, `prime`, `kimi` or `mistral` (which sandbox runs which: [guide](guide.md#2-sandboxes)). Left out, the user's saved agent or `routes` apply. |
| `no_pr` | Optional. `true` stops after the exam: nothing is pushed and no pull request is opened; the joined work stays on the local branch. |
| `plan.approve` `checks` | Checks with `added_by: "user"` get their own exam session, which writes tests for them while the agents build. The builders never see those tests. A user check no test could be written for fails in the exam, and so does every one past the tenth. |
| `plan.redo` | The lead plans again and a new exam is written. A second `plan.ready` follows. |
| `exam.now` | Only during the build. Agents still working are stopped, whatever they wrote so far is kept (their card ends as `done`), and the exam runs on the joined work. |

The review of the joined change has no event and no stage of its own: it runs during stage `exam`, always, before `exam.result` (`--no-review` exists for `taskwing run`, `hunt`, `approve` and `resume` only). A new stage or event would break clients that check `run.stage` against the list above. A client that waited for `exam.result` to show the score needs no change. The review's fix round sends `card.update` like any repair round; when the fix round is undone, the cards are sent again as they were. The findings are in the run's `receipt.json` (`review`) and the pull request.

Cards end as `passed` when the agent finished its piece, `done` when it was stopped for the exam, and `stuck` when it failed or its work was left out of the join (`detail` gives the reason). Every card's `proof.kind` is `test` today.

A failed check means no pull request: the joined work stays on the local branch `taskwing/<run id>`. Each run also keeps a log in `~/.taskwing/runs/<run id>/`.

Not built yet: `run.pause` and `run.resume` (not in `can`). When stdin closes the engine stops every agent and deletes its sandboxes, which can take a while, so give it time before killing it; `taskwing doctor --clean` removes any box left behind.
