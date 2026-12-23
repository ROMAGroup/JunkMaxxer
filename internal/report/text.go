package report

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// The terminal dashboard. Plain ASCII on purpose: it has to look the same in a legacy Windows
// console, over ssh and pasted into a ticket, and box-drawing characters or emoji survive none of
// those reliably. Colour is opt-in for the same reason (a console that does not interpret ANSI
// prints the escape codes as text).
//
// Layout is done on plain strings and colour is applied last, per segment, so the width
// arithmetic never has to count escape codes.

// TextOptions sizes and styles the dashboard.
type TextOptions struct {
	Width int  // columns; 0 means 100
	Color bool // ANSI colour
	Full  bool // wrap long text onto more lines instead of cutting it with ".."
}

const (
	minWidth, defaultWidth, maxWidth = 60, 100, 240
)

type style int

const (
	plain style = iota
	bold
	dim
	good
	bad
	warn
	head
)

var ansi = map[style]string{bold: "1", dim: "2", good: "32", bad: "31", warn: "33", head: "1;36"}

// seg is a run of text in one style.
type seg struct {
	s  string
	st style
}

func p(s string) seg { return seg{s: s} }

type screen struct {
	w     int
	color bool
	full  bool
	b     strings.Builder
}

// put writes one line. A line longer than the screen is cut and the cut is marked, so a reader
// never mistakes half a sentence for the whole. Trailing blanks are dropped before colour is
// applied, which keeps the coloured and plain dashboards the same text.
func (sc *screen) put(segs ...seg) {
	var plainLine strings.Builder
	for _, g := range segs {
		plainLine.WriteString(g.s)
	}
	text, mark := plainLine.String(), ""
	if sc.full && len(text) > sc.w {
		// Nothing may be cut: continue on the next line, without the styling.
		for ; len(text) > sc.w; text = text[sc.w:] {
			sc.b.WriteString(strings.TrimRight(text[:sc.w], " ") + "\n")
		}
		sc.b.WriteString(strings.TrimRight(text, " ") + "\n")
		return
	}
	if len(text) > sc.w {
		text, mark = text[:sc.w-2], ".."
	}
	left := len(strings.TrimRight(text, " "))
	for _, g := range segs {
		if left <= 0 {
			break
		}
		t := g.s
		if len(t) > left {
			t = t[:left]
		}
		left -= len(t)
		if sc.color && g.st != plain && strings.TrimSpace(t) != "" {
			sc.b.WriteString("\x1b[" + ansi[g.st] + "m" + t + "\x1b[0m")
		} else {
			sc.b.WriteString(t)
		}
	}
	sc.b.WriteString(mark + "\n")
}

func (sc *screen) line(s string) { sc.put(p(s)) }

// kv writes a labelled value, wrapped under itself. The label column is the same width everywhere
// so the eye can run down it.
func (sc *screen) kv(key string, st style, value string) {
	sc.bullet(seg{fmt.Sprintf(" %-9s ", key), st}, value, 3)
}

// section starts a titled block: "== TITLE ===== note ==".
func (sc *screen) section(title, note string) {
	sc.b.WriteByte('\n')
	left := "== " + title + " "
	right := ""
	if note != "" {
		right = " " + cut(note, sc.w-len(left)-8) + " =="
	}
	fill := sc.w - len(left) - len(right)
	if fill < 2 {
		fill = 2
	}
	sc.put(seg{"== ", dim}, seg{title, head}, seg{" " + strings.Repeat("=", fill), dim}, seg{right, dim})
}

// boxed writes "| left ... right |".
func (sc *screen) boxed(left []seg, right string) {
	inner := sc.w - 4
	used := 0
	for _, g := range left {
		used += len(g.s)
	}
	out := []seg{{"| ", dim}}
	if used+len(right)+2 > inner {
		right = ""
	}
	room := inner - len(right)
	for _, g := range left {
		if room <= 0 {
			break
		}
		if len(g.s) > room {
			g.s = g.s[:room]
		}
		room -= len(g.s)
		out = append(out, g)
	}
	out = append(out, p(strings.Repeat(" ", room)), seg{right, dim}, seg{" |", dim})
	sc.put(out...)
}

// column describes one table column. The flex column takes whatever width is left.
type column struct {
	head  string
	right bool
	max   int
	flex  bool
}

// table writes aligned rows. Cells are already clean ASCII.
func (sc *screen) table(indent int, cols []column, rows [][]seg) {
	width := make([]int, len(cols))
	for i, c := range cols {
		width[i] = len(c.head)
	}
	for _, r := range rows {
		for i, c := range r {
			if i < len(width) && len(c.s) > width[i] {
				width[i] = len(c.s)
			}
		}
	}
	fixed := indent + 2*(len(cols)-1)
	flex := -1
	for i, c := range cols {
		if c.max > 0 && width[i] > c.max {
			width[i] = c.max
		}
		if c.flex {
			flex = i
		} else {
			fixed += width[i]
		}
	}
	if flex >= 0 {
		width[flex] = max(sc.w-fixed, 8)
	}
	cell := func(i int, g seg) seg {
		t := cut(g.s, width[i])
		pad := strings.Repeat(" ", width[i]-len(t))
		if cols[i].right {
			t = pad + t
		} else {
			t += pad
		}
		if i < len(cols)-1 {
			t += "  "
		}
		return seg{t, g.st}
	}
	line := []seg{p(strings.Repeat(" ", indent))}
	for i, c := range cols {
		line = append(line, cell(i, seg{c.head, dim}))
	}
	sc.put(line...)
	for _, r := range rows {
		line = []seg{p(strings.Repeat(" ", indent))}
		var more []string // what is left of the flex cell when nothing may be cut
		for i := range cols {
			g := seg{}
			if i < len(r) {
				g = r[i]
			}
			if sc.full && i == flex && len(g.s) > width[i] {
				parts := wrap(g.s, width[i], math.MaxInt)
				g.s, more = parts[0], parts[1:]
			}
			line = append(line, cell(i, g))
		}
		sc.put(line...)
		for _, m := range more {
			sc.put(p(strings.Repeat(" ", sc.w-width[flex])), p(m))
		}
	}
}

// wrap breaks text into lines of at most width, at spaces, keeping at most maxLines.
func wrap(s string, width, maxLines int) []string {
	if width < 10 {
		width = 10
	}
	var out []string
	line := ""
	for _, word := range strings.Fields(s) {
		for len(word) > width {
			if line != "" {
				out, line = append(out, line), ""
			}
			out, word = append(out, word[:width]), word[width:]
		}
		switch {
		case line == "":
			line = word
		case len(line)+1+len(word) <= width:
			line += " " + word
		default:
			out, line = append(out, line), word
		}
	}
	if line != "" {
		out = append(out, line)
	}
	if len(out) > maxLines {
		out = out[:maxLines]
		out[maxLines-1] = cut(out[maxLines-1]+" ..", width)
	}
	return out
}

// bullet writes wrapped text behind a marker, with a hanging indent.
func (sc *screen) bullet(mark seg, s string, maxLines int) {
	if sc.full {
		maxLines = math.MaxInt
	}
	for i, l := range wrap(clean(s), sc.w-len(mark.s)-1, maxLines) {
		if i == 0 {
			sc.put(mark, p(l))
		} else {
			sc.put(p(strings.Repeat(" ", len(mark.s))), p(l))
		}
	}
}

// bar is a zero-based magnitude: "[######....]".
func bar(frac float64, width int) string {
	if width < 3 {
		return ""
	}
	inner := width - 2
	if math.IsNaN(frac) || frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	n := int(frac*float64(inner) + 0.5)
	if n == 0 && frac > 0 {
		n = 1 // a small value must not look like none
	}
	return "[" + strings.Repeat("#", n) + strings.Repeat(".", inner-n) + "]"
}

// sparkRows is the height of a sparkline in text rows. Each row shows three levels (. : |), so
// three rows resolve nine: enough to see a dip, small enough to keep the dashboard on one screen.
const sparkRows = 3

// spark draws points as columns, one per sample, newest at the right, scaled from the lowest to the
// highest value shown (the axis labels say which). Row 0 of the result is the top.
func spark(points []float64, cols int) []string {
	if len(points) > cols {
		points = points[len(points)-cols:]
	}
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, v := range points {
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	levels := sparkRows * 3
	rows := make([][]byte, sparkRows)
	for r := range rows {
		rows[r] = []byte(strings.Repeat(" ", len(points)))
	}
	for i, v := range points {
		level := (levels + 1) / 2 // a flat series sits in the middle
		if hi > lo {
			level = 1 + int((v-lo)/(hi-lo)*float64(levels-1)+0.5)
		}
		for r := 0; r < sparkRows; r++ {
			switch part := level - r*3; {
			case part >= 3:
				rows[sparkRows-1-r][i] = '|'
			case part == 2:
				rows[sparkRows-1-r][i] = ':'
			case part == 1:
				rows[sparkRows-1-r][i] = '.'
			}
		}
	}
	out := make([]string, sparkRows)
	for r := range rows {
		out[r] = string(rows[r])
	}
	return out
}

// chartGutter is the width kept for the range labels left of a sparkline.
const chartGutter = 6

// chartCols is how many samples a chart of this width plots.
func chartCols(width int) int { return max(width-chartGutter-4, 4) }

// chart is a titled sparkline with its range on the left edge. Every line is exactly width long, so
// two charts can sit side by side.
func chart(title string, x Series, width int) []string {
	lines := []string{fmt.Sprintf(" %s   now %s   median %s", title, sig3(x.Last), sig3(x.Median))}
	for r, row := range spark(x.Points, chartCols(width)) {
		label := ""
		switch r {
		case 0:
			label = sig3(x.Max)
		case sparkRows - 1:
			label = sig3(x.Min)
		}
		lines = append(lines, fmt.Sprintf(" %*s |%s", chartGutter, label, row))
	}
	for i, l := range lines {
		lines[i] = fmt.Sprintf("%-*s", width, cut(l, width))
	}
	return lines
}

// amount is a metric's value with its unit, the way people write it: "19%", "61.5x", "812 MB/s".
func (m Metric) amount() string {
	switch m.Unit {
	case "":
		return sig3(m.Value)
	case "%", "x", "s":
		return sig3(m.Value) + m.Unit
	}
	return sig3(m.Value) + " " + m.Unit
}

// seconds renders a duration measured in seconds.
func seconds(v float64) string {
	if v >= 120 {
		return span(time.Duration(v * float64(time.Second)))
	}
	return sig3(v) + "s"
}

func verdictStyle(v string) style {
	switch strings.ToLower(v) {
	case "pass", "ok", "faster", "kept", "applied":
		return good
	case "fail", "failed", "broken", "slower", "refused":
		return bad
	case "incomplete", "unchecked", "rolled-back", "warn", "skipped":
		return warn
	}
	return plain
}

// Text renders the dashboard.
func Text(s Snapshot, o TextOptions) string {
	sc := newScreen(o)
	sc.header(s)
	for _, b := range blocks {
		b.draw(sc, s)
	}
	sc.b.WriteByte('\n')
	sc.put(seg{" also: jm ui (browse it with keys), jm report -html (a page), jm report -agent (for a model)", dim})
	return sc.b.String()
}

func newScreen(o TextOptions) *screen {
	w := o.Width
	if w == 0 {
		w = defaultWidth
	}
	return &screen{w: min(max(w, minWidth), maxWidth), color: o.Color, full: o.Full}
}

// blocks are the dashboard's blocks in reading order. A block writes nothing when it has nothing
// to show. gap names its entry in NotSetUp, "" when it has none.
var blocks = []struct {
	id, gap string
	draw    func(*screen, Snapshot)
}{
	{"attention", "", (*screen).attention},
	{"machine", "policy", (*screen).machine},
	{"service", "service", (*screen).service},
	{"changes", "", (*screen).corrections},
	{"hwtest", "hwtest", (*screen).hwtest},
	{"bench", "bench", (*screen).bench},
	{"tune", "tune", (*screen).tune},
	{"lab", "lab", (*screen).lab},
	{"check", "check", (*screen).gate},
	{"setup", "", (*screen).notSetUp},
}

// Block renders one block of the dashboard, or with id "all" every one of them without the banner.
// A block with nothing recorded says so and names the command that starts it: a reader who opened
// it on purpose must not be shown an empty screen.
func Block(s Snapshot, id string, o TextOptions) string {
	sc := newScreen(o)
	for _, b := range blocks {
		if id != "all" && id != b.id {
			continue
		}
		before := sc.b.Len()
		b.draw(sc, s)
		if id == "all" || sc.b.Len() > before {
			continue
		}
		if id == "attention" {
			sc.put(p(" "), seg{"Nothing needs attention.", good})
			continue
		}
		sc.line(" Nothing recorded yet.")
		for _, g := range s.NotSetUp {
			if b.gap != "" && g.What == b.gap {
				sc.bullet(p(" Start with: "), g.How, 2)
			}
		}
	}
	return strings.TrimLeft(sc.b.String(), "\n")
}

// Status is the one-line summary (switches, service, last check) for a caller with its own layout.
func Status(s Snapshot, o TextOptions) string {
	sc := newScreen(o)
	line := []seg{p(" ")}
	for i, item := range statusLine(s) {
		if i > 0 {
			line = append(line, seg{" | ", dim})
		}
		line = append(line, item...)
	}
	sc.put(line...)
	return strings.TrimSuffix(sc.b.String(), "\n")
}

func (sc *screen) attention(s Snapshot) {
	if len(s.Attention) == 0 {
		return
	}
	sc.section("ATTENTION", strconv.Itoa(len(s.Attention)))
	for _, a := range s.Attention {
		sc.bullet(seg{" ! ", warn}, a, 2)
	}
}

func (sc *screen) notSetUp(s Snapshot) {
	if len(s.NotSetUp) == 0 {
		return
	}
	sc.section("NOT SET UP YET", "")
	var rows [][]seg
	for _, g := range s.NotSetUp {
		rows = append(rows, []seg{p(g.What), p(clean(g.How))})
	}
	sc.table(1, []column{{head: "what"}, {head: "start with", flex: true}}, rows)
}

func (sc *screen) header(s Snapshot) {
	edge := "+" + strings.Repeat("=", sc.w-2) + "+"
	sc.put(seg{edge, dim})
	// The widest stamp that fits: a narrow screen keeps the time and drops the rest.
	stamp := ""
	for _, c := range []string{s.Time.Local().Format("Mon 2006-01-02 15:04") + "   directive " + short(s.Directive),
		s.Time.Local().Format("2006-01-02 15:04"), s.Time.Local().Format("15:04")} {
		if len(c) <= sc.w-4-len("JUNKMAXXER  report")-2 {
			stamp = c
			break
		}
	}
	sc.boxed([]seg{{"JUNKMAXXER", bold}, p("  report")}, stamp)
	// The status items are packed into as many lines as the width needs, never cut: this is the line
	// people read when they read nothing else.
	var line []seg
	used := 0
	for _, item := range statusLine(s) {
		n := 0
		for _, g := range item {
			n += len(g.s)
		}
		if used > 0 && used+5+n > sc.w-4 {
			sc.boxed(line, "")
			line, used = nil, 0
		}
		if used > 0 {
			line = append(line, seg{"  |  ", dim})
			used += 5
		}
		line = append(line, item...)
		used += n
	}
	sc.boxed(line, "")
	sc.put(seg{edge, dim})
}

// statusLine is the one line to read if only one is read: the two switches, whether the service is
// alive, and the last check's verdict. Each item is returned whole so the header can wrap between
// items.
func statusLine(s Snapshot) [][]seg {
	onOff := func(v bool) seg {
		if v {
			return seg{"ON", good}
		}
		return seg{"off", dim}
	}
	agent := []seg{p("agent "), onOff(s.Switches.Agent)}
	if s.Switches.Agent && !s.Switches.AgentMayRun {
		agent = append(agent, seg{" (waits: jm is off)", dim})
	}
	service := []seg{p("service ")}
	switch {
	case s.Service.Alive:
		service = append(service, seg{"UP", good}, p(" "+clean(s.Service.State)))
	case s.Service.Known && s.Switches.Enabled:
		service = append(service, seg{"DOWN", bad})
	case s.Service.Known:
		service = append(service, seg{"down", dim})
	default:
		service = append(service, seg{"never started", dim})
	}
	check := []seg{p("check ")}
	if g := s.Gate; g != nil {
		check = append(check, seg{clean(g.Verdict), verdictStyle(g.Verdict)}, p(" "+ageWords(s.Time, g.Time)))
	} else {
		check = append(check, seg{"none", dim})
	}
	out := [][]seg{{p("jm "), onOff(s.Switches.Enabled)}, agent, service, check}
	if t := s.Switches.Throttle; t != nil {
		out = append(out, []seg{{fmt.Sprintf("throttle %d%%", t.JobsPct), warn}})
	}
	return out
}

func (sc *screen) machine(s Snapshot) {
	pol := s.Policy
	if pol == nil {
		return
	}
	sc.section("MACHINE", "declared in policy.json, not probed")
	d := pol.Device
	var dev []string
	add := func(ok bool, format string, args ...any) {
		if ok {
			dev = append(dev, clean(fmt.Sprintf(format, args...)))
		}
	}
	add(d.Name != "", "%s", d.Name)
	add(d.OS != "" && d.Arch != "", "%s/%s", d.OS, d.Arch)
	add(d.OS != "" && d.Arch == "", "%s", d.OS)
	add(d.CPUCores > 0, "%d cores", d.CPUCores)
	add(d.RAMTotalMB > 0, "%d MB RAM", d.RAMTotalMB)
	add(d.StorageKind != "" || d.StorageGB > 0, "%s", strings.TrimSpace(fmt.Sprintf("%s %s", d.StorageKind, gb(d.StorageGB))))
	add(d.Network != "", "%s", d.Network)
	if len(dev) > 0 {
		sc.kv("device", plain, strings.Join(dev, ", "))
	}
	ram := fmt.Sprintf("%d MB budget", pol.RAMBudgetMB)
	if d.RAMTotalMB > 0 {
		frac := float64(pol.RAMBudgetMB) / float64(d.RAMTotalMB)
		share := fmt.Sprintf("%.0f%% of the %d MB declared", frac*100, d.RAMTotalMB)
		if room := sc.w - 11 - len(ram) - len(share) - 3; room >= 10 {
			ram += "  " + bar(frac, min(room, 22)) + " " + share
		} else {
			ram += ", " + share
		}
	}
	sc.kv("RAM", plain, ram)
	if pol.CacheReserveMB > 0 {
		sc.kv("", plain, fmt.Sprintf("%d MB of it reserved for resident caches, so jobs plan from %d MB", pol.CacheReserveMB, pol.JobRAMMB))
	}
	disk := fmt.Sprintf("scratch %d GB", pol.ScratchBudgetGB)
	if pol.OutputBudgetGB > 0 {
		disk += fmt.Sprintf(", output %d GB", pol.OutputBudgetGB)
	}
	if pol.Protected > 0 {
		disk += fmt.Sprintf(", %d protected path(s)", pol.Protected)
	}
	sc.kv("disk", plain, disk)
	if pol.Purpose != "" {
		sc.kv("purpose", plain, pol.Purpose)
	}
	if h := s.Hwtest; h != nil && (h.Recommend.RAMBudgetMB > 0 || h.Recommend.MaxUseful > 0 || h.Recommend.Storage != "") {
		var m []string
		if h.Recommend.RAMBudgetMB > 0 {
			m = append(m, fmt.Sprintf("RAM budget %d MB", h.Recommend.RAMBudgetMB))
		}
		if h.Recommend.MaxUseful > 0 {
			m = append(m, fmt.Sprintf("%d useful jobs", h.Recommend.MaxUseful))
		}
		if h.Recommend.Storage != "" {
			m = append(m, "storage "+clean(h.Recommend.Storage))
		}
		sc.kv("measured", plain, strings.Join(m, ", ")+" (hardware test "+ageWords(s.Time, h.Finished)+")")
	}
	if t := s.Switches.Throttle; t != nil {
		sc.kv("throttle", warn, fmt.Sprintf("governed jobs capped to %d%% for %s more: %s", t.JobsPct, span(t.Until.Sub(s.Time)), t.Why))
	}
}

func gb(v int64) string {
	if v <= 0 {
		return ""
	}
	return strconv.FormatInt(v, 10) + " GB"
}

func (sc *screen) service(s Snapshot) {
	sv, sw := s.Service, s.Switches
	if !sv.Known && s.Watch.Samples == 0 {
		return
	}
	var note []string
	if sv.Alive {
		note = append(note, clean(sv.State), "pid "+strconv.Itoa(sv.PID))
	} else {
		note = append(note, "not running")
	}
	if sv.Cycles > 0 {
		note = append(note, fmt.Sprintf("%d cycles", sv.Cycles))
	}
	note = append(note, "every "+span(time.Duration(sw.IntervalSec)*time.Second))
	sc.section("SERVICE", strings.Join(note, ", "))

	auto, canary := "automatic off (proposals wait for the operator)", "no canary benchmark configured"
	if sw.AutoApply {
		auto = "automatic on"
	}
	if sw.Canary {
		canary = "canary benchmark configured"
	}
	sc.kv("changes", plain, auto+", "+canary)
	if sw.Agent {
		who := fmt.Sprintf("%s, %d of %d calls used in the last 24h", sw.Provider, sw.Calls24h, sw.MaxCallsPerDay)
		if !sw.AgentMayRun {
			who += "; not running because JunkMaxxer is off"
		}
		sc.kv("agent", plain, who)
	}
	if sv.Proposer != "" {
		if sv.Proposer == "none" {
			sc.kv("planner", plain, "the last cycle found nothing new to act on")
		} else {
			sc.kv("planner", plain, "the last cycle's actions were proposed by the "+sv.Proposer)
		}
	}

	if s.Watch.Samples > 0 {
		sc.line("")
		cpuTitle, fsTitle := "cpu MB/s, one core", "fsync ms, small write"
		width := sc.w
		if sc.w >= 100 {
			width = (sc.w - 3) / 2
			a, b := chart(cpuTitle, s.Watch.CPU, width), chart(fsTitle, s.Watch.Fsync, width)
			for i := range a {
				sc.put(p(a[i]), seg{" | ", dim}, p(b[i]))
			}
		} else {
			for _, l := range append(chart(cpuTitle, s.Watch.CPU, width), chart(fsTitle, s.Watch.Fsync, width)...) {
				sc.line(l)
			}
		}
		newest := ""
		if s.Watch.Last != nil {
			newest = " (" + ageWords(s.Time, *s.Watch.Last) + ")"
		}
		sc.put(seg{fmt.Sprintf(" last %d of %d samples, newest%s at the right; each chart spans its own min..max",
			min(len(s.Watch.CPU.Points), chartCols(width)), s.Watch.Samples, newest), dim})
	}

	if len(sv.Findings) > 0 {
		sc.line("")
		var rows [][]seg
		for _, f := range sv.Findings {
			rows = append(rows, []seg{{clean(f.Severity), verdictStyle(f.Severity)}, p(clean(findingKey(f))), p(clean(f.Summary))})
		}
		sc.table(1, []column{{head: "found"}, {head: "kind", max: 28}, {head: "summary", flex: true}}, rows)
	}
	if sv.LastError != "" {
		sc.kv("error", bad, sv.LastError)
	}
	if n := len(sv.Log); n > 0 {
		sc.line("")
		sc.put(seg{" service log (newest last)", dim})
		for _, l := range sv.Log[max(n-3, 0):] {
			if sc.full {
				sc.bullet(p("  "), l, 1)
				continue
			}
			sc.put(seg{"  " + cut(clean(l), sc.w-2), dim})
		}
	}
}

func (sc *screen) corrections(s Snapshot) {
	c := s.Corrections
	if c.Entries == 0 {
		return
	}
	note := fmt.Sprintf("%d journal entries, chain and signatures intact", c.Entries)
	if c.ChainError != "" {
		note = fmt.Sprintf("%d journal entries, VERIFICATION FAILS after %d", c.Entries, c.Verified)
	}
	sc.section("CORRECTIONS", note)
	var counts []seg
	for _, name := range []string{"proposed", "applied", "kept", "rolled-back", "refused", "failed"} {
		st := plain
		if c.Counts[name] > 0 {
			st = verdictStyle(name)
		}
		counts = append(counts, p(" "+name+" "), seg{strconv.Itoa(c.Counts[name]), st}, p("  "))
	}
	sc.put(counts...)
	var rows [][]seg
	for _, e := range c.Recent {
		what := clean(e.Finding)
		if e.Detail != "" {
			what = strings.TrimSpace(what + ": " + clean(e.Detail))
		}
		if e.BeforeMs > 0 && e.AfterMs > 0 {
			what += fmt.Sprintf(" (canary %d -> %d ms)", e.BeforeMs, e.AfterMs)
		}
		rows = append(rows, []seg{p(ageWords(s.Time, e.Time)), p(clean(e.ID)), p(clean(strings.TrimSpace(e.Action + " " + params(e.Params)))),
			p(clean(e.Source)), {clean(e.Status), verdictStyle(e.Status)}, p(what)})
	}
	sc.table(1, []column{{head: "when"}, {head: "id", max: 10}, {head: "action", max: 34}, {head: "by", max: 8}, {head: "status"}, {head: "finding / detail", flex: true}}, rows)
}

func (sc *screen) hwtest(s Snapshot) {
	h := s.Hwtest
	if h == nil {
		return
	}
	pressure := "pressure off"
	if h.Pressure {
		pressure = "pressure on"
	}
	total := h.Finished.Sub(h.Started).Seconds()
	sc.section("HARDWARE TEST", clean(fmt.Sprintf("%s, %s, %s, took %s, %s", h.ID, h.Scale, ageWords(s.Time, h.Finished), seconds(total), pressure)))
	sum := 0.0
	for _, ph := range h.Phases {
		sum += ph.Seconds
	}
	var rows [][]seg
	for _, ph := range h.Phases {
		var key []string
		for _, m := range ph.Key {
			key = append(key, clean(m.Name+" "+m.amount()))
		}
		tail := strings.Join(key, "   ")
		if ph.Error != "" {
			tail = strings.TrimSpace(tail + "   " + clean(ph.Error))
		}
		share := ""
		if sum > 0 && ph.Seconds > 0 {
			share = bar(ph.Seconds/sum, 12)
		}
		rows = append(rows, []seg{p(clean(ph.Name)), {clean(ph.Status), verdictStyle(ph.Status)}, p(seconds(ph.Seconds)), seg{share, dim}, p(tail)})
	}
	sc.table(1, []column{{head: "phase"}, {head: "status"}, {head: "time", right: true}, {head: "share"}, {head: "headline numbers", flex: true}}, rows)
	for _, f := range h.Findings {
		sc.bullet(p(" - "), f, 3)
	}
}

func (sc *screen) bench(s Snapshot) {
	if len(s.Bench) == 0 {
		return
	}
	sc.section("BENCHMARKS", "median wall time; one bar scale per benchmark")
	const maxBench, maxLabels = 8, 6
	barW := min(max(sc.w-70, 12), 34)
	var rows [][]seg
	for i, b := range s.Bench {
		if i == maxBench {
			rows = append(rows, []seg{{fmt.Sprintf("+%d more", len(s.Bench)-maxBench), dim}})
			break
		}
		top := 0.0
		for _, g := range b.Groups {
			top = math.Max(top, g.MedianWall)
		}
		groups, hidden := b.Groups, 0
		if len(groups) > maxLabels { // keep the baseline end and the newest labels
			hidden = len(groups) - maxLabels
			groups = append(append([]BenchGroup{}, groups[0]), groups[len(groups)-maxLabels+1:]...)
		}
		for j, g := range groups {
			name := ""
			if j == 0 {
				name = clean(b.Name)
			}
			vs, st := "", plain
			switch {
			case g.Baseline:
				vs, st = "baseline", dim
			case g.Runs == 0:
				vs, st = "no passing run", bad
			default:
				vs = signed(g.VsFirstPct) + "%"
				if g.VsFirstPct < 0 {
					st = good
				} else if g.VsFirstPct > 0 {
					st = bad
				}
			}
			if g.Noisy {
				vs, st = vs+"  noisy", warn
			}
			fail := "."
			if g.Failed > 0 {
				fail = strconv.Itoa(g.Failed)
			}
			frac := 0.0
			if top > 0 {
				frac = g.MedianWall / top
			}
			rows = append(rows, []seg{p(name), p(clean(g.Label)), p(strconv.Itoa(g.Runs)), p(fail), p(seconds(g.MedianWall)), p(bar(frac, barW)), {vs, st}})
			if j == 0 && hidden > 0 {
				rows = append(rows, []seg{p(""), {fmt.Sprintf("(%d labels hidden)", hidden), dim}})
			}
		}
	}
	sc.table(1, []column{{head: "benchmark", max: 18}, {head: "label", max: 18}, {head: "runs", right: true}, {head: "fail", right: true},
		{head: "median", right: true}, {head: ""}, {head: "vs first"}}, rows)
}

func (sc *screen) tune(s Snapshot) {
	if len(s.Tune) == 0 {
		return
	}
	sc.section("TUNE PROFILES", "the job count each workload measured fastest at")
	var rows [][]seg
	for _, t := range s.Tune {
		rows = append(rows, []seg{p(clean(t.Name)), {strconv.Itoa(t.Jobs), bold}, p(seconds(t.WallSec)), p(count(t.PerJobMB)), p(count(int64(t.CPUs))),
			p(ageWords(s.Time, t.Time)), p(clean(t.StoppedOn))})
	}
	sc.table(1, []column{{head: "profile", max: 22}, {head: "jobs", right: true}, {head: "wall", right: true}, {head: "MB/job", right: true},
		{head: "cpus", right: true}, {head: "measured"}, {head: "sweep stopped on", flex: true}}, rows)
}

func (sc *screen) lab(s Snapshot) {
	if len(s.Lab) == 0 {
		return
	}
	sc.section("LAB", "verdicts are the lab's, not the proposer's")
	for i, t := range s.Lab {
		if i > 0 {
			sc.line("")
		}
		sc.put(seg{" " + clean(t.Name), bold}, p("   "+clean(t.Dir)), seg{"   $ " + clean(strings.Join(t.Run, " ")), dim})
		if t.Profiled == nil {
			sc.put(seg{"   not profiled yet (jm lab profile " + clean(t.Name) + ")", dim})
		} else {
			sc.bullet(p("   "), fmt.Sprintf("warm %s, first run %s, spread %s%%, profiled %s, %d experiment(s)",
				seconds(t.WarmSec), seconds(t.ColdSec), sig3(t.SpreadPct), ageWords(s.Time, *t.Profiled), t.Experiments), 2)
		}
		for _, in := range t.Inefficiencies {
			sc.bullet(seg{"   waste  ", warn}, in.Kind+": "+in.Summary, 2)
		}
		if t.Forged > 0 {
			sc.put(seg{fmt.Sprintf("   %d experiment record(s) fail their signature and are not shown", t.Forged), bad})
		}
		var rows [][]seg
		for _, e := range t.Recent {
			delta := signed(e.DeltaPct) + "%"
			if e.Verdict == "broken" {
				delta = ""
			}
			rows = append(rows, []seg{p(ageWords(s.Time, e.Time)), p(clean(e.Label)), {clean(e.Verdict), verdictStyle(e.Verdict)}, p(delta),
				p(strconv.Itoa(e.Runs)), p(seconds(e.SpentSec))})
		}
		if len(rows) > 0 {
			sc.table(3, []column{{head: "when"}, {head: "variant", max: 28}, {head: "verdict"}, {head: "median", right: true},
				{head: "runs", right: true}, {head: "spent", right: true}}, rows)
		}
	}
}

func (sc *screen) gate(s Snapshot) {
	g := s.Gate
	if g == nil {
		return
	}
	sealed := "sealed"
	if !g.Sealed {
		sealed = "NOT sealed"
	}
	note := fmt.Sprintf("%s: %s %s, %s, %s wall", g.Repo, g.Verdict, ageWords(s.Time, g.Time), sealed, seconds(g.WallSec))
	if g.SerialSec > 0 {
		note += fmt.Sprintf(" (%s of checks)", seconds(g.SerialSec))
	}
	sc.section("CHECK", clean(note))
	var rows [][]seg
	for _, c := range g.Checks {
		rows = append(rows, []seg{{clean(c.Status), verdictStyle(c.Status)}, p(clean(c.Name)), p(seconds(c.Seconds)), p(clean(c.Summary))})
	}
	sc.table(1, []column{{head: "status"}, {head: "check", max: 20}, {head: "time", right: true}, {head: "summary", flex: true}}, rows)
}
