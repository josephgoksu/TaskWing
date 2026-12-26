# TaskWing

Continuous self-improvement for your software. Headless, vendor-agnostic orchestrator: one goal, many sandboxed agents, one verified PR. Go, AGPL-3.0.

Every change must fit `PRINCIPLES.md`; to break a principle, change it first and give the reason. `SPEC.md` says what v2 is. In the same pull request, update `docs/ARCHITECTURE.md` when a concept changes and the row in `docs/FEATURES.md` when a feature does. `context/` holds the research.

## Decided, do not reopen

- Agents run inside the box. boat first, Docker for isolated local runs, local folders for trying it (no isolation), never our own sandbox.
- No real credential enters a box. Subscription logins go through the sandbox provider; TaskWing's proxy carries API keys only.
- The user's own agent CLI plans (`TASKWING_LEAD_CMD`). The engine has no model code.
- The user approves the exam, not the file split. A fresh session writes the exam, and the lead never sees its tests.
- Terminal only: one Go binary, plus `taskwing engine --json` for scripts. No desktop or phone app.
- The board shows state as pictures: one glyph and one short line per agent, no file names.

## Checks

CI runs these on every pull request. Run them before you push:

```bash
test -z "$(gofmt -l cmd internal)" && go vet ./... && go test -race ./...
go build ./cmd/taskwing
goreleaser release --snapshot --clean --skip=publish   # when .goreleaser.yaml changes
```

`cmd/taskwing/skill_test.go` checks that every command and flag in `skills/taskwing/SKILL.md` exists.

Pushing a `vX.Y.Z` tag publishes a public release (binaries, packages, Homebrew). The module path ends in `/v2`.

Docs: tables and lists over prose, and every rule says what breaks without it.
