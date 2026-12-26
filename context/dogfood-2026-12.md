# TaskWing on a real product, December 2026

What broke and what was missing when TaskWing `v2.0.0-alpha.14` hunted bugs in a private product: a monorepo (Go API, React site, browser extension), about 1,900 commits, on boat. Planned work goes to `docs/FEATURES.md`; this file holds the evidence.

## The run

| Step | Result |
|---|---|
| Hunt | 18 suspects in 5 min, 4 proven by a failing test, 14 dropped. A person checked the 4 against the code: all real |
| Build, first try | The app that started it was quit after 9 min. No piece had started its agent |
| Build, second try | 1 of 4 pieces built, in 5 min. The other 3 hung in the copy of the repository for 1 to 2 hours, then failed |
| Exam and review | Ran on the 1 piece: 1 of 6 checks passed. The diagnosis and the review hit the usage limit of the Claude subscription |
| Build, third try | `resume --agent antigravity` kept the built piece and built the other 3 in 12 min |
| Exam | 5 of 6 passed: all 4 fixes and the user's own check. The sixth is problem 10 |
| Review | Antigravity found 2 regressions in the fixes that the hidden tests, the agents' tests and a person had missed. Both real, both fixed in the fix round (75 min for the whole third try) |
| Check by a person | All suites pass on the host. One fix made a rare case worse (problem 11) and was corrected by hand |

## Problems

Fixed in alpha.15: 1, 4 and 10. The files of problem 13 are smaller now, but still kept.

| # | Problem | Cause | Fix |
|---|---|---|---|
| 1 | Pieces hang for hours before their agent starts | `Exec` with stdin has no time limit, so a stalled copy is never stopped. Why it stalled is not known: the third try copied to three boxes in 90 s. The copy is also large: `upload` sends the whole git history to every box, 463 MB each here, a third more as base64 | Stop and retry a copy that makes no progress. Send one commit (132 MB here) and mark the clone shallow |
| 2 | Nobody can see problem 1 | The board says `starting a sandbox` until the agent works; without a terminal the `copying the repository` step is never printed | Print each step, with the size and the progress of the copy |
| 3 | A lost connection throws the piece away | One failed `boat ssh` marks it stuck and deletes the box, without a second try | Try again before the box is deleted |
| 4 | Real bugs are lost | One bug per file: 5 of the 14 dropped suspects were dropped for sharing a file with a proven bug, one of them shown by a quick run | Let one piece fix several bugs in a file |
| 5 | Dropped suspects cannot be found again | They are only printed. `plan.json` has the proven bugs, `events.jsonl` only counts | Save them; show them in `status` and the pull request |
| 6 | `resume` deletes boxes that may hold finished work | `restoreCards` destroys every live box of the run before it looks for commits | Collect the commits first |
| 7 | Quitting the app that started a run kills the run | The run is a child process; the cleanup is killed too, so the boxes stay on | Run detached, with `attach` and `stop` (C2) |
| 8 | A usage limit ends the diagnosis and the review | The error is printed and the run goes on without them; no repair round follows | Wait for the reset, or use a second agent |
| 9 | The plan of a hunt shows no price | `EstimatePlanCost` is only called for `run`; the skill tells the agent to show the estimate | Show it for a hunt too |
| 10 | "All existing tests still pass" can never pass | 7 date-format tests fail in the box and pass on the host, with and without the fix. The exam has no result of the base commit in the same box to compare with | Run the check on the base commit too; fail only on new failures (H6) |
| 11 | A fix can pass its hidden test and still break a neighbour case | The new CSV reader lost every row after a quote that never closes; the old one lost only that row. 17 tests of the agent and the hidden test missed it | Ask the exam writer for bad input next to the bug, and compare old and new code on it |
| 12 | The diagnosis blocks everything after it | With Antigravity it ran for over 25 min on a failure that no piece caused, without a line of output. Its limit is 30 min | Skip it when the check also fails on the base commit; a shorter limit; show that it is running |
| 13 | One run left 1.7 GB on the host | Each repair, the base and the join keep a bundle of the whole history in the run's folder; `doctor` does not name it | Goes away with one-commit copies (problem 1); delete the bundles when a run is done |

## The run that fixed them

TaskWing fixed problems 1, 4 and 10 in its own code, with Antigravity as lead, builder and reviewer.

| What | Result |
|---|---|
| Lead on Antigravity | A good plan in 6 min, but it gave nobody a test file that calls a function whose signature changes. The joined work did not compile and all 5 checks failed for that one line |
| Agents | 3 pieces in about 15 min. They work, but are 3 to 4 times larger than needed (a shell parser to name a check), and one could let a check pass wrongly |
| What a person did | Fixed the one call, cut the code by about two thirds |
| Review by a fresh Antigravity session, 10 min | 8 findings, all valid. The worst: a crash, or a test of the same name in another file, could still pass unseen |
| Live check | The suite that could never pass in the box now passes with "7 tests already failed on base", and a new failing test is caught by name |

| Missing | Why |
|---|---|
| Compile the joined work before the exam | A broken build fails every check and says nothing about each fix |
| The review looks for code that is larger than the task | The prompt asks for the smallest change; nobody checks it |

## Missing

| Feature | Why |
|---|---|
| Work from `origin/<branch>` in a checkout of its own | A run needs a clean checkout. The one in daily use had uncommitted work and was behind, so a second clone was made by hand |
| One setting for every session on this machine | `--agent` moves only the agents in the boxes. Lead, exam, hunt and review need four `TASKWING_*_CMD` variables, and Antigravity needs a wrapper script, because `agy -p` takes its prompt as an argument, not on stdin |
| A hint when a monorepo has no `prepare:` | Every agent and every exam check installs the dependencies again |
| A hunt that continues from the dropped suspects | The next hunt starts from zero |

## Worked

| What | Evidence |
|---|---|
| The review with one fix round | 2 of 2 findings real and fixed |
| Hidden tests as proof | 4 of 4 bugs real |
| Antigravity as builder on a real product | 3 of 3 pieces built, all passed their hidden tests |
| `resume` keeps built pieces | The built piece was kept, and `--agent` moved the other three to another agent |
| No pull request on a failed exam | 5 of 6 checks failed: nothing was opened, the branch was kept |
