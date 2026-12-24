package engine

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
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

// dropTyped forgets what someone at the terminal typed before a question was
// there to read: an early "y" must not approve a plan nobody has seen.
func (u *ui) dropTyped() {
	for u.inTTY {
		select {
		case _, ok := <-u.lines():
			if ok {
				continue
			}
		case <-time.After(50 * time.Millisecond):
		}
		return
	}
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
			u.say("")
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
// output gets one plain line per state change instead (see watch).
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
	boxW := min(max(termW-4, 56), 96)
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

	rightMeta := fmt.Sprintf("%d/%d", counts[stDone], len(cards))
	if !started.IsZero() {
		rightMeta += " · " + dur(time.Since(started))
	}
	if bar := "[" + u.progressBar(cards, 12) + "] "; visWidth(leftTitle+bar+rightMeta) < innerW-6 {
		rightMeta = bar + rightMeta
	}

	// Top border: "  ╭─ <left> ─── <right> ─╮" (6 fixed inner chars: "─ ", " ", " ", " ─")
	dashCount := max(innerW-6-visWidth(leftTitle)-visWidth(rightMeta), 1)
	top := "  " + u.dim("╭─ ") + leftTitle + " " + u.dim(strings.Repeat("─", dashCount)) + " " + rightMeta + u.dim(" ─╮")
	bot := "  " + u.dim("╰"+strings.Repeat("─", innerW)+"╯")

	boxLine := func(content string) string {
		return "  " + u.dim("│") + content + strings.Repeat(" ", max(innerW-visWidth(content), 0)) + u.dim("│")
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
	showRoute := innerW >= 70 && slices.ContainsFunc(cards, func(c cardView) bool { return c.route != "" })
	showTime := slices.ContainsFunc(cards, func(c cardView) bool { return c.took > 0 || !c.started.IsZero() })
	titleW := 22
	if !showRoute && innerW >= 72 {
		titleW = 34
	} else if innerW < 64 {
		titleW = 16
	}
	const routeW, timeW = 16, 7 // "10m 14s"
	numW := max(2, len(strconv.Itoa(len(cards))))
	// Prefix inside box: " 01 ▣  " + titleW + [routeW+2] + [timeW+1] + "  " (2)
	used := 5 + numW + titleW + 2
	if showRoute {
		used += routeW + 2
	}
	if showTime {
		used += timeW + 1
	}
	tailW := max(innerW-used-1, 10)

	for _, c := range cards {
		row := fmt.Sprintf(" %0*d %s  %-*s", numW, c.n, u.square(c.state), titleW, truncate(c.title, titleW))
		if showRoute {
			row += "  " + u.dim(fmt.Sprintf("%-*s", routeW, truncate(shortRoute(c.route), routeW)))
		}
		if showTime {
			elapsed := "—"
			switch {
			case (c.state == stDone || c.state == stStuck) && c.took > 0:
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
	pad := strings.Repeat(" ", max((innerW-n*10+1)/2, 1))
	var out []string
	if n > 1 { // ┌─────────┬─────────┐, its corners above the middle of each pod
		dash := strings.Repeat("─", 9)
		out = append(out, boxLine(u.dim(pad+"    ┌"+strings.Repeat(dash+"┬", n-2)+dash+"┐")))
	}
	var rows [4][]string // arrow, top border, id with glyph and spinner, bottom border
	for i, c := range cards {
		spin := " "
		if c.state == stWorking {
			spin = u.cyan(spinFrames[(frame+i*2)%len(spinFrames)])
		}
		side := u.stateColor(c.state, "│")
		for k, cell := range []string{
			"    " + u.stateColor(c.state, "▼") + "    ",
			u.stateColor(c.state, "╭───────╮"),
			side + fmt.Sprintf(" %02d %s%s ", c.n, u.square(c.state), spin) + side,
			u.stateColor(c.state, "╰───────╯"),
		} {
			rows[k] = append(rows[k], cell)
		}
	}
	for _, row := range rows {
		out = append(out, boxLine(pad+strings.Join(row, " ")))
	}
	return out
}

// renderSwarmMatrix draws a compact multi-row glyph grid for 7+ agents so the
// board stays readable even at 100 agents.
func (u *ui) renderSwarmMatrix(cards []cardView, innerW int, boxLine func(string) string) []string {
	var out []string
	for row := range slices.Chunk(cards, min(max((innerW-2)/2, 10), 25)) {
		line := ""
		for _, c := range row {
			line += " " + u.square(c.state)
		}
		out = append(out, boxLine(line))
	}
	return out
}

// progressBar draws a compact visual bar: █ done, ▓ working, × stuck, ░ waiting.
// With more agents than cells each cell stands for several, in that order.
func (u *ui) progressBar(cards []cardView, maxCells int) string {
	glyphs := []struct{ state, cell string }{
		{stDone, u.green("█")}, {stWorking, u.cyan("▓")}, {stStuck, u.red("×")}, {stWaiting, u.dim("░")},
	}
	rank := func(state string) int {
		for i, g := range glyphs {
			if g.state == state {
				return i
			}
		}
		return len(glyphs) - 1
	}
	n, cells := len(cards), min(len(cards), maxCells)
	if n > maxCells {
		cards = slices.Clone(cards)
		slices.SortStableFunc(cards, func(a, b cardView) int { return rank(a.state) - rank(b.state) })
	}
	bar := ""
	for i := range cells {
		bar += glyphs[rank(cards[i*n/cells].state)].cell
	}
	return bar
}

// shortRoute trims a verbose route string (e.g. "antigravity:gemini-4-neon:high")
// into a crisp tag for the live board column.
func shortRoute(r string) string {
	name, rest, _ := strings.Cut(strings.TrimSpace(r), ":")
	model, _, _ := strings.Cut(rest, ":")
	if model == "" {
		return name
	}
	if name == "antigravity" {
		name = "agy"
	}
	return name + ":" + model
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

// RenderStatus draws a run as `taskwing status` shows it: its state, its
// pieces, why it stopped, and the command that goes on from there.
func RenderStatus(out io.Writer, st *RunStatus) {
	u := newUI(out, nil)
	state := st.State
	if st.State == RunRunning && st.Stage != "" {
		state += " (" + st.Stage + ")"
	}
	u.banner(st.RunID, state+" · "+st.Provider)
	if st.Task != "" {
		u.say("  %s", u.dim(truncate(st.Task, 90)))
	}
	if len(st.Cards) > 0 {
		says := map[string]string{stDone: "committed", stWorking: "running in its sandbox", stStuck: "stuck", stWaiting: "waiting"}
		views := make([]cardView, len(st.Cards))
		for i, c := range st.Cards {
			views[i] = cardView{n: i + 1, title: c.Title, state: c.State, thought: says[c.State]}
		}
		u.say("\n%s", strings.Join(u.renderBoardLines(st.Stage, time.Time{}, views, u.width(), 0), "\n"))
	}
	if st.Total > 0 {
		score := u.green(fmt.Sprintf("✓ %d of %d checks passed", st.Passed, st.Total))
		if st.Passed < st.Total {
			score = u.red(fmt.Sprintf("✗ %d of %d checks passed", st.Passed, st.Total))
		}
		u.say("  Exam: %s (%s)", score, dur(time.Duration(st.Seconds*float64(time.Second))))
	}
	if st.Error != "" && st.State != RunRunning {
		u.say("  Why it stopped: %s", truncate(st.Error, 200))
	}
	if st.PRURL != "" {
		u.say("  PR:   %s", st.PRURL)
	}
	if st.LiveBoxes > 0 {
		u.say("  Live sandboxes: %d", st.LiveBoxes)
	}
	if st.Next != "" {
		u.say("  Next: %s", u.bold(st.Next))
	}
}

// RunDemo plays a fast, self-contained animated simulation of the TaskWing
// live swarm board so developers can preview the terminal UX with zero setup.
// Piped, it prints the last frame only.
func RunDemo(ctx context.Context, out io.Writer, agents int) error {
	if agents < 1 {
		agents = 4
	}
	agents = min(agents, 24)
	pieces := []struct{ title, route, proof string }{
		{"Rate limit middleware", "claude:opus-5-6", "token bucket + 6 unit tests pass"},
		{"Redis sliding window", "claude:opus-5-6", "atomic Lua window script verified"},
		{"Auth route integration", "antigravity:neon", "wired /api/login & /api/token"},
		{"Metrics & 429 headers", "antigravity:neon", "Retry-After + Prometheus counters"},
		{"Retry-After client fix", "codex:gpt-5.4", "client honors Retry-After cleanly"},
		{"Config & env checks", "opencode:qwen3", "validated rate config defaults"},
	}
	steps := []string{"copying the repository", "reading its piece", "editing source files", "running unit tests"}

	u := newUI(out, nil)
	u.banner("tw-demo", fmt.Sprintf("boat · acme-api @ 8f3a1c2d · %d agents (demo)", agents))
	u.step(1, "Plan")
	u.say("  %s Lead split the task · Exam writer wrote 4 hidden checks", u.green("✓"))
	u.step(2, "Build")
	started := time.Now()
	cards := make([]cardView, agents)
	for i := range cards {
		p := pieces[i%len(pieces)]
		if i >= len(pieces) {
			p.title += fmt.Sprintf(" #%d", i+1)
		}
		cards[i] = cardView{n: i + 1, title: p.title, state: stWaiting, thought: "starting a sandbox", route: p.route}
	}
	const last = 24
	play := func(t int) {
		for i := range cards {
			c := &cards[i]
			begin, end := i*2%6, last-6+i*3%6
			switch {
			case t >= end:
				c.state, c.thought, c.took = stDone, pieces[i%len(pieces)].proof, time.Duration(35+i*9)*time.Second
			case t >= begin:
				if c.started.IsZero() {
					c.started = time.Now()
				}
				c.state, c.thought = stWorking, steps[(t-begin)*len(steps)/(end-begin)]
			}
		}
	}
	if u.tty {
		for t := range last {
			play(t)
			u.board("Build", started, cards)
			select {
			case <-ctx.Done():
				u.release()
				return ctx.Err()
			case <-time.After(180 * time.Millisecond):
			}
		}
	}
	play(last)
	if u.tty {
		u.board("Build", started, cards)
		u.release()
	} else {
		u.say("%s", strings.Join(u.renderBoardLines("Build", time.Time{}, cards, u.width(), 0), "\n"))
	}
	u.step(3, "Exam")
	for _, c := range []string{
		"POST /api/login returns 429 with Retry-After after burst limit",
		"Sliding window resets cleanly after window expires",
		"Existing auth tests pass with zero regressions",
		"Rate-limit metrics counter increments on rejected requests",
	} {
		u.say("  %s %s", u.green("✓"), c)
	}
	u.step(4, "Pull request")
	u.say("  %s  %s · 1m 24s  %s", u.green("✓ Done"), u.green("4 of 4 checks passed"), u.dim("(demo)"))
	u.say("\n  Yours, in a git repository:  %s", u.bold(`taskwing run "<what you want built>"`))
	return nil
}
