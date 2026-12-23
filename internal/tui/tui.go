// Package tui is the interactive dashboard behind `jm ui`: which screen is open, what each key does
// and what the terminal should show. It is pure: keys go in, rows and requested effects come out.
// Reading the keyboard, drawing and carrying effects out belong to cmd/jm, so all behaviour here
// is tested without a terminal.
package tui

import (
	"fmt"
	"strings"

	"junkmaxxer/internal/report"
)

// Effect is something a key asks the caller to do.
type Effect int

const (
	None Effect = iota
	Quit
	Refresh // read the records again now
	Redraw  // the terminal's content is not trusted any more
	Export  // write the HTML page
	SetMain // set the master switch to Model.Want
	SetAgent
)

// Tab is one screen: a block of the report, or all of them.
type Tab struct {
	Key, Name, id string
}

// Tabs are the screens in order. Their keys never move, whatever this machine has recorded.
var Tabs = []Tab{
	{"1", "All", "all"}, {"2", "Alerts", "attention"}, {"3", "Machine", "machine"}, {"4", "Service", "service"},
	{"5", "Changes", "changes"}, {"6", "Hwtest", "hwtest"}, {"7", "Bench", "bench"}, {"8", "Tune", "tune"},
	{"9", "Lab", "lab"}, {"0", "Check", "check"},
}

type mode int

const (
	browse mode = iota
	help
	find
	confirm
)

// Model is the whole state of the interactive view.
type Model struct {
	Rows, Cols int
	Color      bool
	Lines      bool // line mode: no cursor control, a command is typed and sent with Enter
	Want       bool // the switch position SetMain or SetAgent asks for

	snap  report.Snapshot
	tab   int
	top   [16]int // scroll position per tab
	mode  mode
	full  bool
	input string // the search being typed
	query string // the search in force
	hit   int    // index into hits
	hits  []int  // lines of the open tab that match
	msg   string
	asks  Effect

	// The open tab rendered once and kept until something it depends on changes, so scrolling
	// never renders the report again.
	key   string
	gen   int
	plain []string
	drawn []string
}

// New returns a view of a snapshot.
func New(s report.Snapshot, rows, cols int, color bool) *Model {
	return &Model{Rows: rows, Cols: cols, Color: color, snap: s}
}

// SetSnapshot shows newer data without moving the reader.
func (m *Model) SetSnapshot(s report.Snapshot) { m.snap = s; m.gen++ }

// Snapshot is the data being shown.
func (m *Model) Snapshot() report.Snapshot { return m.snap }

// Say shows a message in the bottom row until the next key.
func (m *Model) Say(s string) { m.msg = printable(s) }

// Open selects a tab by name or key.
func (m *Model) Open(name string) error {
	var names []string
	for i, t := range Tabs {
		if strings.EqualFold(name, t.Name) || name == t.Key || name == t.id {
			m.goTo(i)
			return nil
		}
		names = append(names, strings.ToLower(t.Name))
	}
	return fmt.Errorf("no section %q; use one of %s", name, strings.Join(names, ", "))
}

// Binding ties keys to what they do. The help screen, the documentation test and the dispatcher
// all read this one table, so a listed key cannot be one that does nothing.
type Binding struct {
	Keys []string
	Show string // how the help names the keys
	Help string
	do   func(*Model, string) Effect
}

func scroll(f func(m *Model) int) func(*Model, string) Effect {
	return func(m *Model, _ string) Effect { m.top[m.tab] = f(m); m.clamp(); return None }
}

func step(by int) func(*Model, string) Effect {
	return func(m *Model, _ string) Effect { m.goTo((m.tab + by + len(Tabs)) % len(Tabs)); return None }
}

func next(by int) func(*Model, string) Effect {
	return func(m *Model, _ string) Effect { m.jump(by); return None }
}

func effect(e Effect) func(*Model, string) Effect { return func(*Model, string) Effect { return e } }

// Bindings is filled in init because the help action refers back to it.
var Bindings []Binding

func init() {
	Bindings = []Binding{
		{[]string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "0"}, "1..9 0", "open that section", func(m *Model, k string) Effect { _ = m.Open(k); return None }},
		{[]string{"right", "l", "tab"}, "right l Tab", "next section", step(1)},
		{[]string{"left", "h", "shift-tab"}, "left h Shift-Tab", "previous section", step(-1)},
		{[]string{"down", "j"}, "down j", "scroll down one line", scroll(func(m *Model) int { return m.top[m.tab] + 1 })},
		{[]string{"up", "k"}, "up k", "scroll up one line", scroll(func(m *Model) int { return m.top[m.tab] - 1 })},
		{[]string{" ", "pgdn", "f"}, "Space PgDn f", "one page down", scroll(func(m *Model) int { return m.top[m.tab] + max(m.body()-1, 1) })},
		{[]string{"pgup", "b"}, "PgUp b", "one page up", scroll(func(m *Model) int { return m.top[m.tab] - max(m.body()-1, 1) })},
		{[]string{"g", "home"}, "Home g", "top of the section", scroll(func(*Model) int { return 0 })},
		{[]string{"G", "end"}, "End G", "end of the section", scroll(func(m *Model) int { return len(m.lines()) })},
		{[]string{"/"}, "/", "find text in this section; Enter searches, Esc cancels", func(m *Model, _ string) Effect { m.mode, m.input = find, ""; return None }},
		{[]string{"n"}, "n", "next match", next(1)},
		{[]string{"N"}, "N", "previous match", next(-1)},
		{[]string{"w"}, "w", "wrap: show text that was cut with \"..\" in full, or cut it again", func(m *Model, _ string) Effect {
			m.full = !m.full
			m.search()
			m.clamp()
			m.msg = map[bool]string{true: "long text is shown in full", false: "long text is cut to one line"}[m.full]
			return None
		}},
		{[]string{"r"}, "r", "read the records again now (they are also re-read when they change)", effect(Refresh)},
		{[]string{"o"}, "o", "switch JunkMaxxer on or off (asks first)", func(m *Model, _ string) Effect { return m.ask(SetMain) }},
		{[]string{"a"}, "a", "switch the agent on or off (asks first)", func(m *Model, _ string) Effect { return m.ask(SetAgent) }},
		{[]string{"e"}, "e", "write the report as a web page and show its path", effect(Export)},
		{[]string{"ctrl-l"}, "Ctrl-L", "draw the screen again", effect(Redraw)},
		{[]string{"?"}, "?", "this help; any key closes it", func(m *Model, _ string) Effect { m.mode = help; return None }},
		{[]string{"esc"}, "Esc", "clear the search", func(m *Model, _ string) Effect {
			if m.query != "" {
				m.msg = "search cleared"
			}
			m.query, m.hits = "", nil
			return None
		}},
		{[]string{"q", "ctrl-c", "ctrl-d"}, "q Ctrl-C", "quit", effect(Quit)},
	}
}

// Press handles one key.
func (m *Model) Press(key string) Effect {
	m.msg = ""
	if key == "ctrl-c" {
		return Quit // whatever else is going on
	}
	switch m.mode {
	case help:
		m.mode = browse
		if key == "q" || key == "esc" || key == "?" || key == "enter" {
			return None
		}
	case confirm:
		m.mode = browse
		if key == "y" || key == "Y" {
			return m.asks
		}
		m.msg = "not changed"
		return None
	case find:
		switch {
		case key == "enter":
			m.mode, m.query = browse, m.input
			m.hits, m.hit = nil, 0
			m.find()
		case key == "esc":
			m.mode = browse
		case key == "backspace":
			if m.input == "" {
				m.mode = browse
			} else {
				m.input = m.input[:len(m.input)-1]
			}
		case len(key) == 1 && len(m.input) < 200:
			m.input += key
		}
		return None
	}
	for _, b := range Bindings {
		for _, k := range b.Keys {
			if k == key {
				return b.do(m, key)
			}
		}
	}
	if key != "enter" && key != "backspace" {
		m.msg = "no action on " + key + "; press ? for the keys"
	}
	return None
}

// Command handles one line in line mode: a key, a key name, a section name, or /text.
func (m *Model) Command(line string) Effect {
	line = strings.TrimRight(line, "\r\n")
	word := strings.TrimSpace(line)
	if m.mode == browse {
		switch {
		case strings.HasPrefix(word, "/"):
			m.Press("/")
			m.input = word[1:]
			return m.Press("enter")
		case word == "":
			return m.Press(" ")
		}
		for _, b := range Bindings { // key names spelled out: up, pgdn, home
			for _, k := range b.Keys {
				if len(k) > 1 && k == strings.ToLower(word) {
					return m.Press(k)
				}
			}
		}
		if len(word) > 1 && m.Open(word) == nil {
			m.msg = ""
			return None
		}
	}
	switch {
	case word == "":
		return m.Press("enter")
	case m.mode != browse:
		return m.Press(word[:1]) // "y" or "yes"; anything else says no or closes the help
	case word == "help":
		return m.Press("?")
	case word == "quit" || word == "exit":
		return Quit
	case strings.Trim(word, word[:1]) != "":
		// Letters of a mistyped word must not run as commands one by one. "jjj" is one key held.
		m.msg = printable("no command " + word + "; type ? for the keys")
		return None
	}
	for i := 0; i < len(word); i++ {
		if e := m.Press(string(word[i])); e != None {
			return e
		}
	}
	return None
}

func (m *Model) goTo(tab int) {
	m.tab = tab
	m.mode = browse
	m.search()
	m.clamp()
}

func (m *Model) ask(e Effect) Effect {
	on := m.snap.Switches.Enabled
	if e == SetAgent {
		on = m.snap.Switches.Agent
	}
	m.mode, m.asks, m.Want = confirm, e, !on
	return None
}

// body is how many rows the section itself gets.
func (m *Model) body() int { return max(m.Rows-3, 1) }

func (m *Model) clamp() {
	m.top[m.tab] = max(min(m.top[m.tab], len(m.lines())-m.body()), 0)
}

// lines returns the open section's text, without escape codes.
func (m *Model) lines() []string {
	key := fmt.Sprint(m.tab, m.Cols, m.full, m.gen)
	if key != m.key {
		o := report.TextOptions{Width: m.Cols, Full: m.full}
		split := func(o report.TextOptions) []string {
			return strings.Split(strings.TrimRight(report.Block(m.snap, Tabs[m.tab].id, o), "\n"), "\n")
		}
		m.key, m.plain = key, split(o)
		m.drawn = m.plain
		if m.Color {
			o.Color = true
			m.drawn = split(o)
		}
	}
	return m.plain
}

// search lists the lines matching the query. The match being looked at stays the current one when
// new data moves the text.
func (m *Model) search() {
	m.hits = nil
	if m.query == "" {
		return
	}
	want := strings.ToLower(m.query)
	for i, l := range m.lines() {
		if strings.Contains(strings.ToLower(l), want) {
			m.hits = append(m.hits, i)
		}
	}
	m.hit = max(min(m.hit, len(m.hits)-1), 0)
}

// find starts a new search at the first match on or below the top row.
func (m *Model) find() {
	m.search()
	for i, l := range m.hits {
		if l >= m.top[m.tab] {
			m.hit = i
			break
		}
	}
	m.jump(0)
}

func (m *Model) jump(by int) {
	m.search()
	switch {
	case m.query == "":
		m.msg = "nothing searched yet; press / to find text"
		return
	case len(m.hits) == 0:
		m.msg = fmt.Sprintf("%q is not in this section", m.query)
		return
	}
	m.hit = (m.hit + by + len(m.hits)) % len(m.hits)
	line := m.hits[m.hit]
	if top := m.top[m.tab]; line < top || line >= top+m.body() {
		m.top[m.tab] = line - m.body()/3
		m.clamp()
	}
	m.msg = fmt.Sprintf("match %d of %d for %q   n next  N previous  Esc clear", m.hit+1, len(m.hits), m.query)
}

// View returns exactly Rows rows of at most Cols visible columns.
func (m *Model) View() []string {
	m.search()
	m.clamp()
	rows := make([]string, 0, m.Rows)
	stamp := "read " + m.snap.Time.Local().Format("15:04:05") + " "
	status := report.Status(m.snap, report.TextOptions{Width: m.Cols})
	pad := m.Cols - len(status) - len(stamp)
	if m.Color {
		status = report.Status(m.snap, report.TextOptions{Width: m.Cols, Color: true})
	}
	if pad >= 2 {
		status += strings.Repeat(" ", pad) + stamp
	}
	rows = append(rows, status, m.tabBar())

	if m.mode == help {
		rows = append(rows, m.helpRows()...)
	} else {
		text, top := m.lines(), m.top[m.tab]
		current := -1
		if len(m.hits) > 0 {
			current = m.hits[m.hit]
		}
		for i := top; i < min(top+m.body(), len(text)); i++ {
			switch {
			case i != current:
				rows = append(rows, m.drawn[i])
			case m.Lines:
				rows = append(rows, ">"+strings.TrimPrefix(text[i], " "))
			default:
				rows = append(rows, "\x1b[7m"+text[i]+"\x1b[0m")
			}
		}
	}
	for len(rows) < m.Rows-1 {
		rows = append(rows, "")
	}
	rows = append(rows[:max(m.Rows-1, 0)], m.footer())
	for i := range rows {
		rows[i] = clip(rows[i], m.Cols)
	}
	return rows
}

// tabBar shows every section's key, and as many names as fit; the open one always has its name.
func (m *Model) tabBar() string {
	build := func(names bool) (plain, styled string) {
		for i, t := range Tabs {
			label := t.Key
			if names || i == m.tab {
				label += " " + t.Name
				if n := len(m.snap.Attention); t.id == "attention" && n > 0 {
					label += fmt.Sprintf("(%d)", n)
				}
			}
			if i == m.tab {
				plain += "[" + label + "]"
				styled += "\x1b[7m[" + label + "]\x1b[0m"
			} else {
				plain += " " + label + " "
				styled += " " + label + " "
			}
		}
		return plain, styled
	}
	plain, styled := build(true)
	if len(plain) > m.Cols {
		plain, styled = build(false)
	}
	if m.Lines {
		return plain
	}
	return styled
}

func (m *Model) footer() string {
	switch m.mode {
	case find:
		return " find: " + tail(m.input, m.Cols-9) + "_"
	case confirm:
		what, effect := "JunkMaxxer", ""
		if m.asks == SetAgent {
			what = "the agent"
		} else if !m.Want {
			effect = " (the service idles, the agent stops)"
		}
		to := map[bool]string{true: "ON", false: "OFF"}[m.Want]
		return " switch " + what + " " + to + effect + "?  y = yes, any other key = no"
	case help:
		return " any key closes this help"
	}
	if m.msg != "" {
		return " " + m.msg
	}
	n, top := len(m.lines()), m.top[m.tab]
	where := fmt.Sprintf(" %d-%d of %d", top+1, min(top+m.body(), n), n)
	for _, keys := range []string{
		"   arrows move  Space page  / find  w wrap  r refresh  o on/off  a agent  ? help  q quit",
		"   arrows move  Space page  / find  w wrap  ? help  q quit",
		"   arrows move  / find  ? help  q quit",
		"   ? help  q quit",
	} {
		if m.Lines {
			keys = strings.Replace(keys, "arrows move  Space page", "Enter page  tab next", 1)
			keys = strings.Replace(keys, "arrows move", "Enter page", 1)
		}
		if len(where)+len(keys) <= m.Cols {
			return where + keys
		}
	}
	return where
}

// helpRows lists the bindings, in two columns when one does not fit the height.
func (m *Model) helpRows() []string {
	var out []string
	for _, b := range Bindings {
		out = append(out, fmt.Sprintf(" %-17s %s", b.Show, b.Help))
	}
	room := m.body()
	if len(out) <= room {
		return out
	}
	half := (len(out) + 1) / 2
	width := m.Cols / 2
	var two []string
	for i := 0; i < half; i++ {
		l := clip(out[i], width-1)
		if i+half < len(out) {
			l = fmt.Sprintf("%-*s", width, l) + clip(out[i+half], width-1)
		}
		two = append(two, l)
	}
	return two[:min(len(two), room)]
}

func tail(s string, n int) string {
	if n > 0 && len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// clip cuts a row to a visible width, stepping over the colour codes in it.
func clip(s string, width int) string {
	seen, coloured := 0, false
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b {
			coloured = true
			for i < len(s) && s[i] != 'm' {
				i++
			}
			continue
		}
		if seen == width {
			if coloured {
				return s[:i] + "\x1b[0m"
			}
			return s[:i]
		}
		seen++
	}
	return s
}

func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return ' '
		}
		return r
	}, s)
}

// Diff returns the bytes that turn the rows on screen into the wanted ones: only rows that changed
// are sent, which is what keeps a held key smooth over a slow link and in a slow console. A nil
// old repaints everything.
func Diff(old, now []string) string {
	var b strings.Builder
	if old == nil {
		b.WriteString("\x1b[2J")
	}
	for i, row := range now {
		if i < len(old) && old[i] == row {
			continue
		}
		// Erase first: after a row that fills the width, erasing would take its last character.
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[2K%s", i+1, row)
	}
	return b.String()
}
