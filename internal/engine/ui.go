package engine

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Square states, drawn as the agent squares on the board.
const (
	stWaiting = "waiting"
	stWorking = "working"
	stDone    = "done"
	stStuck   = "stuck"
)

var (
	ansiRe      = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)
	spinFrames  = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	stageLabels = []string{"Plan", "Build", "Exam", "Pull request"}
)

type ui struct {
	out      io.Writer
	in       io.Reader
	tty      bool // out is a terminal
	inTTY    bool // in is a terminal (someone can type during the build)
	color    bool
	mu       sync.Mutex
	drawn    int       // lines of the live board on screen
	hint     string    // a dim line under the live board
	lastBody string    // last rendered card lines (excluding elapsed clock)
	lastDraw time.Time // when the board was last written
	frame    int       // animation frame counter for live spinner

	linesOnce sync.Once
	lineCh    chan string
}

func newUI(out io.Writer, in io.Reader) *ui {
	u := &ui{out: out, in: in}
	if f, ok := in.(*os.File); ok {
		if st, err := f.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			u.inTTY = true
		}
	}
	if f, ok := out.(*os.File); ok {
		if st, err := f.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			u.tty = true
			u.color = os.Getenv("NO_COLOR") == ""
		}
	}
	return u
}

func (u *ui) c(code, s string) string {
	if !u.color {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func (u *ui) bold(s string) string  { return u.c("1", s) }
func (u *ui) dim(s string) string   { return u.c("2", s) }
func (u *ui) green(s string) string { return u.c("32", s) }
func (u *ui) red(s string) string   { return u.c("31", s) }
func (u *ui) amber(s string) string { return u.c("33", s) }
func (u *ui) cyan(s string) string  { return u.c("36", s) }
func (u *ui) blue(s string) string  { return u.c("34", s) }
func (u *ui) grey(s string) string  { return u.c("90", s) }

// square draws one agent. Each state has its own shape as well as its own
// colour, so the board still reads with NO_COLOR or on a colour-blind screen.
func (u *ui) square(state string) string {
	switch state {
	case stDone:
		return u.grey("■")
	case stWorking:
		return u.blue("▣")
	case stStuck:
		return u.red("✗")
	default:
		return "□"
	}
}

func (u *ui) stateColor(state, s string) string {
	switch state {
	case stDone:
		return u.green(s)
	case stWorking:
		return u.cyan(s)
	case stStuck:
		return u.red(s)
	default:
		return u.dim(s)
	}
}

// say prints a line above the live board.
func (u *ui) say(format string, a ...any) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.clearBoard()
	fmt.Fprintf(u.out, format+"\n", a...)
}

// banner prints the run header: a compact two-line wing emblem on a terminal,
// or one plain line on piped output.
func (u *ui) banner(runID, meta string) {
	if !u.tty {
		u.say("%s %s  %s", u.bold("TaskWing"), runID, u.dim(meta))
		return
	}
	u.say("\n  %s  %s  %s", u.c("1;36", "╲╲ ╱╱"), u.bold("TaskWing"), runID)
	u.say("   %s   %s", u.c("1;34", "╲▼╱"), u.dim(meta))
}

// step prints the stage header: a 4-stage visual pipeline bar on a terminal,
// or "n/4 Title" on piped output.
func (u *ui) step(n int, title string) {
	if !u.tty {
		u.say("\n%s %s", u.bold(fmt.Sprintf("%d/4", n)), u.bold(title))
		return
	}
	labels := append([]string(nil), stageLabels...)
	if n == 1 && title != "" {
		labels[0] = title
	}
	var parts []string
	for i, lbl := range labels {
		idx := i + 1
		switch {
		case idx < n:
			parts = append(parts, u.green("● "+lbl))
		case idx == n:
			parts = append(parts, u.c("1;36", "◉ "+lbl))
		default:
			parts = append(parts, u.dim("○ "+lbl))
		}
		if i < len(labels)-1 {
			if idx < n {
				parts = append(parts, u.green("━━"))
			} else {
				parts = append(parts, u.dim("──"))
			}
		}
	}
	u.say("\n  %s", strings.Join(parts, " "))
}

func (u *ui) clearBoard() {
	if u.tty && u.drawn > 0 {
		fmt.Fprintf(u.out, "\x1b[%dA\x1b[J", u.drawn)
	}
	u.drawn = 0
	u.lastBody = ""
}

// lines reads the user's input one line at a time, on one goroutine for the
// whole run, so a question and the build's "e" never read stdin at once.
// The channel closes when the input ends.
func (u *ui) lines() <-chan string {
	u.linesOnce.Do(func() {
		u.lineCh = make(chan string)
		go func() {
			defer close(u.lineCh)
			if u.in == nil {
				return
			}
			br := bufio.NewReader(u.in)
			for {
				line, err := br.ReadString('\n')
				if line != "" || err == nil {
					u.lineCh <- strings.TrimSpace(line)
				}
				if err != nil {
					return
				}
			}
		}()
	})
	return u.lineCh
}

// prompt prints q and returns the next line the user types. Ctrl-C (ctx)
// ends the wait at once; the end of the input reads as an empty answer.
func (u *ui) prompt(ctx context.Context, q string) (string, error) {
	u.mu.Lock()
	u.clearBoard()
	fmt.Fprint(u.out, q)
	u.mu.Unlock()
	select {
	case line, ok := <-u.lines():
		if !ok {
			fmt.Fprintln(u.out)
		}
		return line, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// ask asks a yes/no question; anything but y or yes is no.
func (u *ui) ask(ctx context.Context, q string) (bool, error) {
	a, err := u.prompt(ctx, q+" [y/N] ")
	a = strings.ToLower(a)
	return a == "y" || a == "yes", err
}

// width is the terminal's width in columns, or 100 when it is unknown.
func (u *ui) width() int {
	if n, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && n > 0 {
		return n
	}
	if f, ok := u.out.(*os.File); ok {
		if n := termWidth(f); n > 0 {
			return n
		}
	}
	return 100
}

type cardView struct {
	n       int
	title   string
	state   string
	thought string
	route   string
	started time.Time
	took    time.Duration
}

// board draws a framed visual swarm board on a terminal: a live fan-out
// sandbox pod diagram (for up to 6 agents) or compact swarm matrix (for larger
// fleets up to 100+ agents), followed by one concise line per agent. Piped
// output gets one plain line per state change instead (see watchUntil).
func (u *ui) board(stage string, started time.Time, cards []cardView) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.tty {
		return
	}
	working := false
	for _, c := range cards {
		if c.state == stWorking {
			working = true
			break
		}
	}
	if working {
		u.frame++
	}
	lines := u.renderBoardLines(stage, started, cards, u.width(), u.frame)
	if u.hint != "" {
		lines = append(lines, "  "+u.dim(u.hint))
	}
	// When no agent is actively working, deduplicate unchanged frames and
	// refresh the elapsed clock at most every 5s.
	body := strings.Join(lines[1:], "\n")
	if !working && u.drawn > 0 && body == u.lastBody && time.Since(u.lastDraw) < 5*time.Second {
		return
	}
	var buf strings.Builder
	// Synchronized output + autowrap off so the entire frame renders atomically
	// with zero flicker and never wraps past the terminal edge.
	buf.WriteString("\x1b[?2026h")
	if u.drawn > 0 {
		fmt.Fprintf(&buf, "\x1b[%dA\x1b[J", u.drawn)
	}
	buf.WriteString("\x1b[?7l")
	for _, l := range lines {
		buf.WriteString(l)
		buf.WriteByte('\n')
	}
	buf.WriteString("\x1b[?7h\x1b[?2026l")
	_, _ = io.WriteString(u.out, buf.String())
	u.drawn = len(lines)
	u.lastBody = body
	u.lastDraw = time.Now()
}

// renderBoardLines builds the framed swarm board lines at width termW.
func (u *ui) renderBoardLines(stage string, started time.Time, cards []cardView, termW, frame int) []string {
	boxW := termW - 4
	if boxW > 96 {
		boxW = 96
	}
	if boxW < 56 {
		boxW = 56
	}
	innerW := boxW - 2 // content columns between "│" and "│"

	counts := map[string]int{}
	for _, c := range cards {
		counts[c.state]++
	}
	var parts []string
	for _, k := range []string{stWorking, stDone, stWaiting, stStuck} {
		if counts[k] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[k], k))
		}
	}
	label := "SWARM"
	if stage != "" && stage != "Build" {
		label = strings.ToUpper(stage)
	}
	leftTitle := u.bold(label)
	if len(parts) > 0 {
		leftTitle += u.dim(" · ") + strings.Join(parts, u.dim(", "))
	}

	bar := u.progressBar(cards, 12)
	rightMeta := fmt.Sprintf("[%s] %d/%d", bar, counts[stDone], len(cards))
	if !started.IsZero() {
		rightMeta += " · " + dur(time.Since(started))
	}

	// Top border: "  ╭─ <left> ─── <right> ─╮" (6 fixed inner chars: "─ ", " ", " ", " ─")
	dashCount := innerW - 6 - visWidth(leftTitle) - visWidth(rightMeta)
	if dashCount < 1 {
		dashCount = 1
	}
	top := "  " + u.dim("╭─ ") + leftTitle + " " + u.dim(strings.Repeat("─", dashCount)) + " " + rightMeta + u.dim(" ─╮")
	bot := "  " + u.dim("╰"+strings.Repeat("─", innerW)+"╯")

	boxLine := func(content string) string {
		pad := innerW - visWidth(content)
		if pad < 0 {
			pad = 0
		}
		return "  " + u.dim("│") + content + strings.Repeat(" ", pad) + u.dim("│")
	}

	lines := []string{top}

	// Visual formation header: animated sandbox pods (1-6 agents) or a compact
	// tile matrix (7+ agents, scales cleanly to 100+ agents).
	if len(cards) > 0 {
		if len(cards) <= 6 && innerW >= len(cards)*10 {
			lines = append(lines, u.renderPods(cards, innerW, frame, boxLine)...)
		} else {
			lines = append(lines, u.renderSwarmMatrix(cards, innerW, boxLine)...)
		}
		lines = append(lines, "  "+u.dim("├"+strings.Repeat("─", innerW)+"┤"))
	}

	// Per-agent rows: " 01 ▣  Title           route       1m14s  last action"
	showRoute := false
	showTime := false
	for _, c := range cards {
		if c.route != "" {
			showRoute = true
		}
		if c.took > 0 || !c.started.IsZero() {
			showTime = true
		}
	}
	if innerW < 70 {
		showRoute = false
	}
	titleW := 22
	if !showRoute && innerW >= 72 {
		titleW = 34
	} else if innerW < 64 {
		titleW = 16
	}
	routeW := 0
	if showRoute {
		routeW = 16
	}
	timeW := 0
	if showTime {
		timeW = 6 // e.g. "1m 14s"
	}
	// Prefix inside box: " 01 ▣  " (7) + titleW + [routeW+2] + [timeW+1] + "  " (2)
	used := 7 + titleW + 2
	if showRoute {
		used += routeW + 2
	}
	if showTime {
		used += timeW + 1
	}
	tailW := innerW - used - 1
	if tailW < 10 {
		tailW = 10
	}

	for _, c := range cards {
		row := fmt.Sprintf(" %02d %s  %-*s", c.n, u.square(c.state), titleW, truncate(c.title, titleW))
		if showRoute {
			row += "  " + u.dim(fmt.Sprintf("%-*s", routeW, truncate(shortRoute(c.route), routeW)))
		}
		if showTime {
			elapsed := "—"
			switch {
			case c.state == stDone && c.took > 0:
				elapsed = dur(c.took)
			case c.state == stWorking && !c.started.IsZero():
				elapsed = dur(time.Since(c.started))
			}
			row += " " + u.dim(fmt.Sprintf("%*s", timeW, elapsed))
		}
		row += "  " + u.dim(truncate(c.thought, tailW))
		lines = append(lines, boxLine(row))
	}

	lines = append(lines, bot)
	return lines
}

// renderPods draws centered sandbox pods with a fan-out rail above them.
// Each pod is exactly 9 columns wide with a 1-column gap.
func (u *ui) renderPods(cards []cardView, innerW, frame int, boxLine func(string) string) []string {
	n := len(cards)
	stripW := n*10 - 1
	leftPad := (innerW - stripW) / 2
	if leftPad < 1 {
		leftPad = 1
	}
	padStr := strings.Repeat(" ", leftPad)

	var out []string
	// Fan-out rail for 2+ pods: ┌─────────┬─────────┬─────────┐
	if n > 1 {
		var rail strings.Builder
		rail.WriteString(padStr)
		rail.WriteString("    ") // align with center col 4 of pod 0
		for i := 0; i < n; i++ {
			switch {
			case i == 0:
				rail.WriteString("┌")
			case i == n-1:
				rail.WriteString("┐")
			default:
				rail.WriteString("┬")
			}
			if i < n-1 {
				rail.WriteString(strings.Repeat("─", 9))
			}
		}
		out = append(out, boxLine(u.dim(rail.String())))
	}

	// Arrow row: colored ▼ pointing into each sandbox pod.
	var arrows strings.Builder
	arrows.WriteString(padStr)
	for i, c := range cards {
		arrows.WriteString("    ")
		arrows.WriteString(u.stateColor(c.state, "▼"))
		arrows.WriteString("    ")
		if i < n-1 {
			arrows.WriteByte(' ')
		}
	}
	out = append(out, boxLine(arrows.String()))

	// 3-line pods: top border, id + glyph + live spinner, bottom border.
	var pTop, pMid, pBot strings.Builder
	pTop.WriteString(padStr)
	pMid.WriteString(padStr)
	pBot.WriteString(padStr)
	for i, c := range cards {
		pTop.WriteString(u.stateColor(c.state, "╭───────╮"))
		pBot.WriteString(u.stateColor(c.state, "╰───────╯"))

		// Inner 7 cols: " 01 ▣⠋ " or " 01 ■  "
		var badge string
		if c.state == stWorking {
			sp := spinFrames[(frame+i*2)%len(spinFrames)]
			badge = fmt.Sprintf(" %02d %s%s ", c.n, u.square(c.state), u.cyan(sp))
		} else {
			badge = fmt.Sprintf(" %02d %s  ", c.n, u.square(c.state))
		}
		pMid.WriteString(u.stateColor(c.state, "│") + badge + u.stateColor(c.state, "│"))
		if i < n-1 {
			pTop.WriteByte(' ')
			pMid.WriteByte(' ')
			pBot.WriteByte(' ')
		}
	}
	out = append(out, boxLine(pTop.String()), boxLine(pMid.String()), boxLine(pBot.String()))
	return out
}

// renderSwarmMatrix draws a compact multi-row glyph grid for 7+ agents so the
// board stays readable even at 100 agents.
func (u *ui) renderSwarmMatrix(cards []cardView, innerW int, boxLine func(string) string) []string {
	perRow := (innerW - 2) / 2
	if perRow > 25 {
		perRow = 25
	}
	if perRow < 10 {
		perRow = 10
	}
	var out []string
	for i := 0; i < len(cards); i += perRow {
		end := i + perRow
		if end > len(cards) {
			end = len(cards)
		}
		var cells []string
		for _, c := range cards[i:end] {
			cells = append(cells, u.square(c.state))
		}
		out = append(out, boxLine(" "+strings.Join(cells, " ")))
	}
	return out
}

// progressBar draws a compact visual bar: █ done, ▓ working, × stuck, ░ waiting.
func (u *ui) progressBar(cards []cardView, maxCells int) string {
	n := len(cards)
	if n == 0 {
		return ""
	}
	if n <= maxCells {
		var b strings.Builder
		for _, c := range cards {
			switch c.state {
			case stDone:
				b.WriteString(u.green("█"))
			case stWorking:
				b.WriteString(u.cyan("▓"))
			case stStuck:
				b.WriteString(u.red("×"))
			default:
				b.WriteString(u.dim("░"))
			}
		}
		return b.String()
	}
	var done, work, stuck int
	for _, c := range cards {
		switch c.state {
		case stDone:
			done++
		case stWorking:
			work++
		case stStuck:
			stuck++
		}
	}
	scale := func(k int) int {
		if k == 0 {
			return 0
		}
		v := (k*maxCells + n - 1) / n
		if v == 0 {
			return 1
		}
		return v
	}
	dCells := scale(done)
	wCells := scale(work)
	sCells := scale(stuck)
	for dCells+wCells+sCells > maxCells {
		switch {
		case wCells > 1:
			wCells--
		case dCells > 1:
			dCells--
		case sCells > 1:
			sCells--
		default:
			if wCells > 0 {
				wCells--
			} else if sCells > 0 {
				sCells--
			} else {
				dCells--
			}
		}
	}
	rem := maxCells - dCells - wCells - sCells
	return u.green(strings.Repeat("█", dCells)) +
		u.cyan(strings.Repeat("▓", wCells)) +
		u.red(strings.Repeat("×", sCells)) +
		u.dim(strings.Repeat("░", rem))
}

// shortRoute trims a verbose route string (e.g. "antigravity:gemini-4-neon:high")
// into a crisp tag for the live board column.
func shortRoute(r string) string {
	r = strings.TrimSpace(r)
	if r == "" {
		return ""
	}
	parts := strings.Split(r, ":")
	if len(parts) >= 2 && parts[1] != "" {
		ag := parts[0]
		if ag == "antigravity" {
			ag = "agy"
		}
		return ag + ":" + parts[1]
	}
	return parts[0]
}

// visWidth returns the display column width of s after stripping ANSI escapes.
func visWidth(s string) int {
	return utf8.RuneCountInString(ansiRe.ReplaceAllString(s, ""))
}

// release leaves the last board on screen and stops redrawing it.
func (u *ui) release() {
	u.mu.Lock()
	u.drawn = 0
	u.hint = ""
	u.lastBody = ""
	u.mu.Unlock()
}

// RenderStatus draws a static visual swarm card for `taskwing status`.
func RenderStatus(out io.Writer, st *RunStatus) {
	u := newUI(out, nil)
	if len(st.Cards) == 0 {
		u.say("Run %s  (%s · %s)", u.bold(st.RunID), st.Stage, st.Provider)
		if st.Task != "" {
			u.say("  Task: %s", truncate(st.Task, 88))
		}
		return
	}
	views := make([]cardView, len(st.Cards))
	for i, c := range st.Cards {
		state := stWaiting
		thought := "waiting"
		switch c.State {
		case "done":
			state = stDone
			thought = "committed"
		case "dispatched":
			state = stWorking
			thought = "running in sandbox"
		case "stuck":
			state = stStuck
			thought = "stuck"
		}
		views[i] = cardView{
			n:       i + 1,
			title:   c.Title,
			state:   state,
			thought: thought,
		}
	}
	u.banner(st.RunID, st.Stage+" · "+st.Provider)
	if st.Task != "" {
		u.say("  %s", u.dim(truncate(st.Task, 90)))
	}
	u.say("")
	for _, l := range u.renderBoardLines(st.Stage, time.Time{}, views, u.width(), 0) {
		fmt.Fprintln(out, l)
	}
	if st.HasReceipt {
		score := fmt.Sprintf("%d of %d checks passed", st.Passed, st.Total)
		if st.Passed == st.Total {
			score = u.green("✓ " + score)
		} else {
			score = u.red("✗ " + score)
		}
		u.say("  Exam: %s (%s)", score, dur(time.Duration(st.DurationSec*float64(time.Second))))
	}
	if st.PRURL != "" {
		u.say("  PR:   %s", st.PRURL)
	}
	if len(st.LiveBoxes) > 0 {
		u.say("  Live sandboxes: %d", len(st.LiveBoxes))
	}
}

// RunDemo plays a fast, self-contained animated simulation of the TaskWing
// live swarm board so developers can preview the terminal UX with zero setup.
func RunDemo(ctx context.Context, out io.Writer, agents int) error {
	if agents < 1 {
		agents = 4
	}
	if agents > 24 {
		agents = 24
	}
	u := newUI(out, nil)
	if !u.tty {
		// When piped, still show the rendered board snapshot cleanly.
		u.tty = true
	}
	u.banner("tw-demo", fmt.Sprintf("boat · acme-api @ 8f3a1c2d · %d agents (demo)", agents))

	u.step(1, "Plan")
	u.say("  %s %s", u.green("✓"), "Lead split the task · Exam writer wrote 4 hidden checks")

	u.step(2, "Build")
	titles := []string{
		"Rate limiter middleware",
		"Redis sliding window",
		"Auth route integration",
		"Metrics & 429 headers",
		"Retry-After client fix",
		"Config & env validation",
	}
	routes := []string{
		"claude:opus-5-5",
		"claude:opus-5-5",
		"antigravity:neon",
		"antigravity:neon",
		"codex:gpt-5.4",
		"opencode:qwen3",
	}
	steps := []string{
		"starting a sandbox",
		"copying the repository",
		"reading its piece",
		"editing source files",
		"running unit tests",
	}
	proofs := []string{
		"token bucket middleware + 6 tests pass",
		"atomic Lua window script verified",
		"wired limiter on /api/login & /api/token",
		"added Retry-After + Prometheus counters",
		"client honors Retry-After cleanly",
		"validated rate config defaults",
	}

	started := time.Now()
	cards := make([]cardView, agents)
	for i := 0; i < agents; i++ {
		title := titles[i%len(titles)]
		if i >= len(titles) {
			title = fmt.Sprintf("%s #%d", title, i+1)
		}
		cards[i] = cardView{
			n:       i + 1,
			title:   title,
			state:   stWaiting,
			thought: steps[0],
			route:   routes[i%len(routes)],
		}
	}
	u.hint = "demo preview · run \"taskwing setup\" then \"taskwing run \\\"<task>\\\"\" for real"

	totalTicks := 24
	tick := time.NewTicker(180 * time.Millisecond)
	defer tick.Stop()
	for t := 0; t <= totalTicks; t++ {
		for i := range cards {
			startAt := (i * 2) % 6
			doneAt := totalTicks - 6 + ((i * 3) % 6)
			if doneAt <= startAt+3 {
				doneAt = startAt + 4
			}
			switch {
			case t < startAt:
				cards[i].state = stWaiting
				cards[i].thought = steps[0]
			case t >= doneAt:
				if cards[i].state != stDone {
					cards[i].state = stDone
					cards[i].thought = proofs[i%len(proofs)]
					cards[i].took = time.Duration(35+i*9) * time.Second
				}
			default:
				if cards[i].started.IsZero() {
					cards[i].started = time.Now()
				}
				cards[i].state = stWorking
				phase := (t - startAt) * (len(steps) - 1) / (doneAt - startAt)
				if phase < 1 {
					phase = 1
				}
				if phase >= len(steps) {
					phase = len(steps) - 1
				}
				cards[i].thought = steps[phase]
			}
		}
		u.board("Build", started, cards)
		if t == totalTicks {
			break
		}
		select {
		case <-ctx.Done():
			u.release()
			return ctx.Err()
		case <-tick.C:
		}
	}
	u.release()

	u.step(3, "Exam")
	u.say("  %s %s", u.green("✓"), "POST /api/login returns 429 with Retry-After after burst limit")
	u.say("  %s %s", u.green("✓"), "Sliding window resets cleanly after window expires")
	u.say("  %s %s", u.green("✓"), "Existing auth tests pass with zero regressions")
	u.say("  %s %s", u.green("✓"), "Rate-limit metrics counter increments on rejected requests")

	u.step(4, "Pull request")
	u.say("  %s  %s · 1m 24s  %s", u.green("✓ Done"), u.green("4 of 4 checks passed"), u.dim("(demo)"))
	return nil
}
