# Using TaskWing

Continuous self-improvement for your software: one task in, one tested and reviewed draft pull request out.

```text
1/4 Plan          the lead splits the task · a separate session writes the hidden exam · you approve
2/4 Build         one sandbox and one agent per piece, in parallel
3/4 Exam          joined on one branch · hidden tests in a clean sandbox · one more try for what failed
                  · screenshots of the page, when the task changes one
                  · a review of the joined change · one fix round for what it finds
4/4 Pull request  pushed from your machine · draft PR with a receipt · sandboxes deleted
```

## 1. Get ready

`taskwing doctor` checks all of this and lists everything that is missing. A run checks it too, before it spends anything.

| Needed | For | Skip it with |
|---|---|---|
| `bash`, `git`, a name and email for commits | everything | |
| A repository with nothing uncommitted | agents start from your last commit | |
| `claude` CLI, logged in | the plan and the exam | `TASKWING_LEAD_CMD`, `TASKWING_EXAM_CMD` |
| `gh`, logged in, and an `origin` that has your branch | the pull request | `--no-pr` |
| boat or Docker | isolation | `--provider local` |

## 2. Sandboxes

Without `--provider`, TaskWing uses boat when it has a base box, then Docker when it runs and an API key is set.

| | boat | Docker | local |
|---|---|---|---|
| Set up | `taskwing setup` (makes the `tw-agents` environment and a base box) | nothing, or `taskwing setup` to build the image now | nothing |
| Agents log in with | the subscription saved in your boat account | an API key exported on this machine | your own login |
| Agents | `claude`, `codex`, `opencode`, `gemini`, `antigravity`, `pi`, `prime`, `kimi`, `mistral` | `claude`, `codex`, `opencode`, `gemini`, `antigravity` | as Docker, or any command (`TASKWING_LOCAL_AGENT`) |
| Isolated | yes | yes | **no**: agents can read and change what you can |
| Browser, for pieces that change a web page | Google Chrome and Node are in the box; `agent-browser` is installed when a piece needs it | a second image with a browser, built once when a piece needs it, in a resumed run also for a repair | only an `agent-browser` already on your `PATH`; nothing is installed |

**Docker images** are built per repository from its toolchain (`go.mod`, `package.json`, `Cargo.toml`, `pyproject.toml`), with git and the CLIs of your agents. For anything else, install it in `prepare:` or bring your own image (`taskwing config docker-image me/dev:1`) with `bash`, `git` and the agent's CLI in it.

**The Docker browser image** goes on top of the repository's image. Debian images get the `chromium` package; Ubuntu images get Chrome through `agent-browser`'s own installer, because Ubuntu's `chromium` package is only a snap stub.

**Without a browser** (the image cannot be built, `agent-browser` is not there, Chrome does not start) the run goes on. It says so once, and the agent knows that it has not seen the page. The plan shows `browser` on the pieces that get one, and `receipt.json` says which had one that worked.

**API keys** (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, `OPENROUTER_API_KEY`) stay on this machine. A sandbox gets a placeholder and the address of a proxy that swaps in the real key. For Ollama, vLLM or another OpenAI-compatible server, set `TASKWING_OPENAI_BASE_URL` (and `TASKWING_COMPAT_API_KEY` if it wants one); it then serves every agent that speaks OpenAI's API.

**Generated code** that is not committed does not exist in a new sandbox. Neither do `node_modules` or a virtual environment. Put the command that makes them in `.taskwing.yaml`: `prepare: npm ci && make gen`. It runs in every sandbox, the exam's too. Without it, each check has to install what it needs.

| Rule | What breaks without it |
|---|---|
| Turn secrets and GitHub off in a `boat-env` of your own (`taskwing setup` does it for `tw-agents`) | An API key saved there looks like an agent's login, which the secret scan expects on boat |
| Never name a boat base box `taskwing...` | `taskwing doctor --clean` takes it for a leftover |
| Run `taskwing setup` again when the base box is gone (it also turns GitHub and secrets off again in `tw-agents`), or keep it with `boat snapshot <id> <name>` | boat keeps a stopped box for 14 days only |
| Sign in to your agent again in boat's settings when a run says its session expired | Every agent fails at once |

## 3. While it runs

| When | You can type |
|---|---|
| At the plan | `y` start · `n` not now (it stays saved) · `r` plan again · any other sentence adds a check of your own |
| During the build | `e` + Enter: run the exam now with what the agents have so far |
| Any time | Ctrl-C: stop and delete the sandboxes; finished pieces are kept for `resume` |

```bash
taskwing run "<task>" --plan-only                # stop after the plan and the exam
taskwing hunt "<area>" --hunt-variations 3       # multi-model/multi-wording ensemble bug hunt
taskwing validate-plan < plan.json               # check plan JSON with path-scoped errors
taskwing approve [run id] [--check "<sentence>"] # start it, with checks of your own
taskwing resume [run id]                         # finish an interrupted run; built pieces are kept
taskwing status [run id]                         # how it goes, why it stopped, what to run next
```

### Dependency waves, concurrency caps, and stall recovery

- **Dependency waves (`after`):** cards can list prerequisite card IDs in `after`. Wave 0 runs independent cards in parallel and joins them onto an intermediate ref; Wave 1 bundles from that ref and runs next. Unknown IDs, self-dependencies, and cycles are refused at plan validation.
- **Per-provider concurrency (`--max-concurrent`):** cap simultaneous boxes per agent provider (for example `--max-concurrent claude=2,codex=2,antigravity=2`).
- **Stall watchdog & typed retry (`--stall-timeout`):** defaults to `10m` and resets on every stdout line from the worker's `stream-json` output. On `RateLimited`, the worker sleeps until the reset time and resumes the same session in the same box. On `Stalled` or `ContextPressure`, it compacts when context reaches 150k tokens and resumes with a continuation header (bounded to 3 tries). Non-retryable `AuthExpired`, `CoderNotFound`, and `UnsupportedTools` errors fail fast.
- **Ensemble bug hunting (`--hunt-variations`):** runs N independent read-only hunter passes across models/routes and prompt wordings, merges equivalent findings by ID with deterministic repair and non-circular duplicate checks, and feeds every unique candidate into failing-test proof.

<p align="center">
  <img src="assets/cap-harness-loop.jpg" alt="Multi-harness stream-json loop with stall watchdog and typed retries" width="720">
</p>

### Notes between agents

When two pieces share a contract (a `seam` in the plan), their agents can send each other short notes while they build. The contract is settled, so most runs have none.

| Kind | An agent writes it when |
|---|---|
| `change` | it must change something the other side depends on |
| `question` | the contract is unclear, or it is blocked; it goes on with its best guess |
| `answer` | the other side asked |

| Rule | What breaks without it |
|---|---|
| Look at an **unread `change`** first; the pull request marks it. The other agent ended before it read the note, so it built against the old contract | The two pieces join without a conflict and still do not fit together |
| A `refused` note was never delivered, and its sender was told why: no shared contract, more than 8 notes, an unknown kind or no text. `(withheld)` means that it held a credential or named the hidden exam | You would look for an answer that nobody could give |
| After `resume`, a piece that is built again gets the notes of its finished peer once more, and they are `unread` until its new agent reads them | The new agent builds against the old contract, and the peer is gone and cannot repeat it |
| Do not count on new notes in a repair or a fix round: only the first build has them. The agent that repairs is told what the two sides wrote before | A fix would wait for an agent that is gone, or put the old contract back |

They are in the pull request under **Notes between agents**, shortened, and whole in `receipt.json` (`notes`).

### Screenshots of a page

When a piece changes a web page, TaskWing starts the finished app in a clean sandbox after the exam and takes pictures of the pages the task changes. You see them in the pull request without running anything. The plan shows the `page:` line with the start command and the addresses before you say yes.

| What | Rule | What breaks without it |
|---|---|---|
| Where | In the pull request under **Page**, phone (390 pixels wide) next to desktop (1280), and in `~/.taskwing/runs/<id>/shots/`, also with `--no-pr` | |
| When | After the exam and its repairs, and again after a fix round whose work is kept | A picture would show code that is not on the branch |
| Long pages | Only the top 2400 pixels are kept. Of a page over 30000 pixels high, or over 8 MB as a picture, only the part in the window is. The pull request says so | |
| No pictures | The run goes on, and the terminal, `receipt.json` (`no_screenshots`) and the pull request give the reason: no browser, a port in use, an app that did not answer in 4 minutes, over 8 minutes in all (`prepare:` not counted) | You would take a page nobody saw for one that was checked |
| A page that shows a credential gets no picture | TaskWing reads the page's text and form fields before and after each picture, at phone and at desktop width. One hit, and that page gets neither picture. It knows logins in an address (`user:password@`), private keys and the keys of common services, not every password. It does not read text inside an image or a canvas, a frame of another site, a closed shadow root, a placeholder, or text that CSS adds | The key would be in the pull request |
| With `--provider local`, stop your own app first | The port must be free, or no picture is taken | The picture would show your app, not the agents' |
| **In a public repository the pictures are public** | They are on origin under `refs/taskwing/shots/<run id>`, not on a branch and not in the diff | Test data on the page is for everyone to see |
| Delete them | `git push origin --delete refs/taskwing/shots/<run id>`. They then disappear from the pull request too, once GitHub has cleaned up; until then the address in the pull request can still work. If a picture shows a key, revoke the key | They stay on GitHub for good |

### The review

After the exam and its repair rounds, the join session reads the change from your commit to the joined one and lists bugs it adds, splitting them into **`code_findings`** (production bugs dispatched to one fix round) and **`test_findings`** (test gaps reported to the human in `receipt.json` and the PR under **Test findings (human review only)**, never sent to workers). When there are screenshots it looks at them too, for what a person would see as broken: cut-off text, overflow on a phone, an error message. It runs inside the Exam stage, whether or not every check passed.

<p align="center">
  <img src="assets/cap-waves-review.jpg" alt="Dependency waves, concurrency caps, and split code vs test review findings" width="720">
</p>

| What | Rule | What breaks without it |
|---|---|---|
| Fix round | Only for findings that name a piece by its exact id, at most one, and only with `--max-repairs` above 0 | A finding with no clear owner would be handed to the wrong agent |
| Undo | When a check that passed now fails, a joined piece no longer joins, or you stop the run mid-fix, the work goes back to before the fix round | A fix for one bug would cost a check or a whole piece |
| Confirmation | A second session says which findings are still there. Only one that an agent worked on and that is no longer listed is marked fixed | A fix nobody looked at would read as done |
| Never blocking | A review that fails or finds bugs changes neither the exit code nor whether the pull request opens | A flaky review would stop good work |
| `--no-review` | Skips it; `approve` and `resume` repeat it | |
| `--max-repairs 0` | Reviews and reports, with no fix round and no second session | |

The findings are in the pull request under **Review**, in the last lines of the run, and in `receipt.json` (`review`), so a `--no-pr` run has them too. The sessions' prompts and answers are in `logs/review-1.log` and `logs/review-2.log`.

Without an id they take the latest run of this repository, never an older one. `approve` and `resume` repeat the settings of the run; a flag given again wins.

| Rule | What breaks without it |
|---|---|
| `approve` and `resume` need the commit the plan was made on (`git checkout <sha>`) | The exam's tests were written against that commit |
| Delete a plan you will not use (`rm -rf ~/.taskwing/runs/<id>`) | Its hidden exam stays on disk, where the next lead could read it |
| Rename `taskwing/<id>` before you commit on it and resume | TaskWing rebuilds that branch, and refuses while it holds your commits |

## 4. Settings

A flag wins over the environment, which wins over `taskwing config <key> <value>`. All flags: `taskwing run -h`.

| Config key and flag | Environment | What it does |
|---|---|---|
| `provider` | `TASKWING_PROVIDER` | `boat`, `docker` or `local` |
| `agent`, `model`, `effort` | `TASKWING_AGENT`, `TASKWING_MODEL`, `TASKWING_EFFORT` | The agent in every sandbox. `--agent` alone ignores saved routes, and a model or effort saved for another agent |
| `routes` (`--route`) | `TASKWING_ROUTES` | Different agents per piece: by difficulty (`low=claude:haiku,high=claude:opus`), by card (`c1=codex`) or in turn (`2xclaude,1xcodex`). Card wins over difficulty, difficulty over turn |
| `lead-agent` (`--lead-agent`) | `TASKWING_LEAD_AGENT` | Host agent harness for planning, exam, and join/review (`claude`, `codex`, `opencode`, `antigravity`; defaults to `claude` with `--strict-mcp-config`) |
| `lead-model`, `exam-model` | `TASKWING_LEAD_MODEL`, `TASKWING_EXAM_MODEL` | Models of the host sessions on this machine. `--fast` sets both to `sonnet` |
| `max-concurrent` (`--max-concurrent`) | `TASKWING_MAX_CONCURRENT` | Per-provider worker concurrency caps (e.g. `claude=2,codex=2,antigravity=2`) |
| `stall-timeout` (`--stall-timeout`) | `TASKWING_STALL_TIMEOUT` | Worker stdout silence timeout before stall retry (default `10m`) |
| `--hunt-variations` | | Number of independent hunter passes for ensemble bug hunting (default `1`, `hunt` only) |
| `boat-base`, `boat-env` | `TASKWING_BOAT_BASE`, `TASKWING_BOAT_ENV` | The box each sandbox is copied from, and its environment |
| `docker-image` | `TASKWING_DOCKER_IMAGE` | An image of your own, used as it is |
| `--prepare` | `TASKWING_PREPARE` | Overrides `prepare:` in `.taskwing.yaml` |

| Command of your own (prompt on stdin, answer on stdout) | Used for |
|---|---|
| `TASKWING_LEAD_CMD` | planning; needs to read the repository only |
| `TASKWING_EXAM_CMD`, `TASKWING_HUNT_CMD` | writing the exam's tests; finding bugs. Both write files and run tests |
| `TASKWING_JOIN_CMD` | resolving conflicts, explaining failed checks and the review. It reads the agents' work, and a review prompt holds their whole diff, so **give it no shell** (default: `claude` without Bash, whatever the others are). It must be able to open image files in its folder, or nobody but you looks at the screenshots |
| `TASKWING_LOCAL_AGENT` | the agent with `--provider local` |

Also: `TASKWING_HOME` (default `~/.taskwing`), `TASKWING_BOAT_BIN`, `TASKWING_DOCKER_BIN`.

## 5. Files and exit codes

| Where | What |
|---|---|
| `~/.taskwing/runs/<id>/` | `plan.json`, `exam/`, `exam-results.json`, `receipt.json` (with the review's findings, the agents' notes and the list of screenshots), `shots/` (the screenshots), `events.jsonl`, `logs/` (one per session and agent, `review-1.log` and `review-2.log` for the review) |
| `taskwing/<id>` | the branch with the joined work |
| `taskwing doctor [--clean]` | lists (and deletes) sandboxes and agents' work left by earlier runs, never those of a run that is still going |

Exit codes: `0` done · `1` error or stopped · `2` wrong command line · `3` the exam ran and some checks failed.

## 6. Agent plugins

Install TaskWing as a native plugin so your coding agent always loads the latest [skills/taskwing/SKILL.md](../skills/taskwing/SKILL.md) with zero drift:

- **Claude Code:** `/plugin install taskwing --marketplace josephgoksu/TaskWing` (`.claude-plugin/plugin.json` + `.claude-plugin/marketplace.json`)
- **Antigravity (`agy`):** symlink `.antigravity-plugin/plugin.json`, `docs/assets/logo.svg`, and `skills/taskwing` into `~/.gemini/config/plugins/taskwing/`
- **Codex:** `codex plugin marketplace add josephgoksu/TaskWing && codex plugin add taskwing@taskwing` (`.codex-plugin/plugin.json` + `.agents/plugins/marketplace.json`)

<p align="center">
  <img src="assets/cap-plugins.jpg" alt="Claude Code, Antigravity, and Codex plugins sharing SKILL.md" width="600">
</p>
