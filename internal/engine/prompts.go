package engine

import (
	"fmt"
	"slices"
	"strings"
)

func leadPrompt(task string, maxCards int, feedback string) string {
	var count string
	switch {
	case maxCards == 1:
		count = "Exactly 1 card: this run builds the task with one agent."
	case maxCards > 1:
		count = fmt.Sprintf("At most %d cards. Prefer 1 card for small or tightly-coupled tasks (under ~3 files or one package) rather than splitting artificially; split into parallel cards when pieces are genuinely independent.", maxCards)
	default:
		count = "As few cards as the task needs; prefer 1 card for small or tightly-coupled tasks rather than splitting artificially."
	}
	var b strings.Builder
	fmt.Fprintf(&b, `You are the lead agent of a TaskWing run. Read this repository, then split the task below into pieces that separate coding agents build at the same time, each in its own sandbox with its own copy of the repository.

Task: %s

Rules for the split:
- %s
- Every card owns its own files, given as path patterns ("billing/retry/**", "api/webhook.go"). Patterns are relative to the repository root, use forward slashes, and start with neither "/" nor "./". * matches within one folder, ** matches any depth, and a pattern ending in / owns a folder. Never own the whole repository (".", "*", "**"), and never a path containing %q (reserved for the exam). No two cards may own the same path. Tests for a card's code belong to that card.
- Tag each card's "complexity" as "low" (routine CRUD/docs/small helper), "medium" (standard feature/tests), or "high" (tricky concurrency, security, or core architecture) so the router can pick an appropriate model.
- "browser" is optional. Set it to true only for a card that changes what a person sees or does on a web page that can be started inside the sandbox; its agent then gets a real browser. It is false everywhere else.
- "page" is optional. Set it only when a card has "browser": true; TaskWing then takes screenshots of the finished page for the pull request. "start" is the shell command that starts the finished app from the repository root and stays in the foreground, including any install or build step that the prepare command does not do. "urls" are the 1 to 3 pages this task changes, each http://localhost or http://127.0.0.1 with a port.
- If one card needs something another card makes (a type, a function name, a route), write it as a seam between exactly those two cards, owned by one of them, and put the exact contract (names, signatures, formats) in both cards' prompts.
- Each agent sees its own card, the public interface below and the seams it is part of; it never sees the task or the other cards. So each prompt must be complete on its own: say what to build, which files, which existing code to follow, and how to check it works (the exact test command).
- Pin the public interface: every name a user or test of the finished work would touch (routes and methods, JSON field names, env vars, CLI flags, exported functions, file formats), exact and complete. A separate session writes the acceptance tests from this alone.
- Do not write code yourself. Do not change any file.

Answer with ONLY this JSON, no other text:
{"task": "<the task in one line>",
 "cards": [{"id": "c1", "title": "<3 to 6 words>", "complexity": "low|medium|high", "browser": false, "owns": ["<pattern>"], "prompt": "<full instructions>"}],
 "seams": [{"between": ["c1", "c2"], "owner": "c1", "contract": "<exact contract>"}],
 "page": {"start": "<shell command>", "urls": ["http://localhost:3000/"]},
 "interface": "<the exact public names, one per line>"}
`, task, count, examMarker)
	if feedback != "" {
		fmt.Fprintf(&b, "\nYour previous plan was refused: %s\nFix it and answer with the JSON again.\n", feedback)
	}
	return b.String()
}

func examPrompt(task, iface string) string {
	pinned := ""
	if strings.TrimSpace(iface) != "" {
		pinned = "\nThe public interface is pinned. Use exactly these names; never invent others:\n" + iface + "\n"
	}
	return fmt.Sprintf(`You write the acceptance exam for a coding task, before anyone builds it. Other agents will build the task without seeing your exam. The exam runs on their joined work in a clean sandbox.

Task: %s
%s
Do this:
1. Read the repository: its language, its test framework, how tests are run.
2. Write 3 to 6 checks. Each check is one plain sentence a non-programmer understands, plus one shell command, run from the repository root, that exits 0 only when the check holds.
3. Write the tests behind the checks as NEW files whose path contains "taskwing_exam" (for example "billing/taskwing_exam_test.go" or "tests/taskwing_exam.spec.ts"). Never change an existing file.
4. The tests must fail on the current code, because the feature is not built yet, and pass once it is built well. Test behaviour through public interfaces the task implies, not private names an agent could choose differently. Use the pinned names above; only if a name is still open, pick the most natural one and say it in the check.
5. One check should confirm that the existing tests still pass, with "existing": true. With several test suites, write one such check per suite, so that one that fails does not hide the next.

When the files are written, answer with ONLY this JSON, no other text:
{"checks": [{"text": "<plain sentence>", "command": "<shell command>", "existing": false}]}
`, task, pinned)
}

// examMarker must be in the path of every test file the exam writes. Only
// new files with it are kept, and no card may own a path with it.
const examMarker = "taskwing_exam"

// userExamMarker is in the path of every test written for a check the user added.
const userExamMarker = examMarker + "_user"

// userExamPrompt asks for one check per sentence the user added, in order.
func userExamPrompt(task, iface string, sentences []string) string {
	pinned := ""
	if strings.TrimSpace(iface) != "" {
		pinned = "\nThe public interface is pinned. Use exactly these names; never invent others:\n" + iface + "\n"
	}
	var list strings.Builder
	for i, s := range sentences {
		fmt.Fprintf(&list, "%d. %s\n", i+1, s)
	}
	return fmt.Sprintf(`You write acceptance tests for checks the user added to a coding task, before anyone builds it. Other agents will build the task without seeing your tests. The tests run on their joined work in a clean sandbox, next to another exam you cannot see.

Task: %s
%s
Checks the user added:
%s
Do this:
1. Read the repository: its language, its test framework, how tests are run.
2. For each check above, in the same order, write one shell command, run from the repository root, that exits 0 only when the check holds.
3. Write the tests behind them as NEW files whose path contains %q (for example "billing/%s_test.go"). Never change an existing file. Start the name of every test, class and helper you write with "UserCheck", so nothing clashes with the other exam.
4. The tests must fail on the current code and pass once the task is built well. Test behaviour through public interfaces, using the pinned names above.

When the files are written, answer with ONLY this JSON, exactly one entry per check, in order, no other text:
{"checks": [{"text": "<the check, as given>", "command": "<shell command>"}]}
`, task, pinned, list.String(), userExamMarker, userExamMarker)
}

func workerPrompt(p *Plan, c Card, n int, repoDir string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are agent %02d in a TaskWing run. The repository is checked out at %s on its own branch. Work only there.\n\n", n, repoDir)
	fmt.Fprintf(&b, "Your piece: %s\n\n%s\n\n", c.Title, strings.TrimSpace(c.Prompt))
	var seams []string
	for _, s := range p.Seams {
		if slices.Contains(s.Between, c.ID) {
			role := "use"
			if s.Owner == c.ID {
				role = "own"
			}
			with := agentNumbers(notePeers(&Plan{Cards: p.Cards, Seams: []Seam{s}}, c.ID), ", ")
			seams = append(seams, fmt.Sprintf("- With agent %s; you %s this contract: %s", with, role, s.Contract))
		}
	}
	if strings.TrimSpace(p.Interface) != "" {
		b.WriteString("Public interface for the whole task (a hidden exam uses exactly these names; do not rename anything):\n" + strings.TrimSpace(p.Interface) + "\n\n")
	}
	if len(seams) > 0 {
		b.WriteString("Contracts with the other agents (follow them exactly):\n" + strings.Join(seams, "\n") + "\n\n")
	}
	b.WriteString(notesPrompt(notePeers(p, c.ID), repoDir))
	fmt.Fprintf(&b, `Rules:
- Create or change only files matching: %s. Other agents own every other file, and their work is joined with yours later.
- Never create or edit a file whose path contains %q. Those paths are reserved for the hidden exam, and a file of yours there breaks it.
- Build it, then run the relevant tests until they pass.
- Commit your work on the current branch with a short plain message. No trailers, no co-author lines, no mention of AI. Do not push, do not add remotes, do not create branches.
- When you are done, end your answer with one line that starts with "PROOF:" and says in plain words what you showed working, for example "PROOF: retries land at +24h, +72h and +7d; 12 tests pass".
`, strings.Join(c.Owns, ", "), examMarker)
	return b.String()
}
