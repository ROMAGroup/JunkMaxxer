package tui

import (
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/report"
)

var ansi = regexp.MustCompile("\x1b\\[[0-9;]*m")

// busy is a machine with enough recorded to scroll, and text that would break a careless terminal.
func busy() report.Snapshot {
	s := report.Snapshot{Time: time.Now(), Switches: report.Switches{Enabled: true}}
	for i := 0; i < 60; i++ {
		s.Attention = append(s.Attention, fmt.Sprintf("alert %02d caf\u00e9 \x1b[2J\x1b[31m\tred\n", i)+strings.Repeat("long text ", 30)+fmt.Sprintf("tail%02d", i))
	}
	s.Service.Known = true
	for i := 0; i < 50; i++ {
		s.Service.Log = append(s.Service.Log, fmt.Sprintf("cycle %d", i))
	}
	return s
}

func open(t *testing.T, tab string) *Model {
	t.Helper()
	m := New(busy(), 24, 80, false)
	if err := m.Open(tab); err != nil {
		t.Fatal(err)
	}
	return m
}

func press(m *Model, keys ...string) (e Effect) {
	for _, k := range keys {
		e = m.Press(k)
	}
	return e
}

func footer(m *Model) string { v := m.View(); return v[len(v)-1] }

func TestViewFillsTheScreenExactlyAtEverySize(t *testing.T) {
	for _, snap := range []report.Snapshot{{}, busy()} {
		for _, size := range [][2]int{{2, 2}, {3, 10}, {5, 20}, {10, 40}, {24, 80}, {30, 100}, {60, 240}, {200, 400}} {
			for _, keys := range [][]string{{}, {"G"}, {"w", "G"}, {"?"}, {"/", "a"}, {"/", "a", "enter"}, {"o"}, {"a"}} {
				for _, tab := range Tabs {
					for _, color := range []bool{false, true} {
						m := New(snap, size[0], size[1], color)
						_ = m.Open(tab.Key)
						press(m, keys...)
						v := m.View()
						if len(v) != size[0] {
							t.Fatalf("%v %s %v: %d rows", size, tab.Name, keys, len(v))
						}
						for i, row := range v {
							plain := ansi.ReplaceAllString(row, "")
							if len(plain) > size[1] {
								t.Fatalf("%v %s %v: row %d is %d wide: %q", size, tab.Name, keys, i, len(plain), plain)
							}
							for _, r := range plain {
								if r < 0x20 || r > 0x7e {
									t.Fatalf("%v %s %v: row %d holds %q", size, tab.Name, keys, i, r)
								}
							}
						}
					}
				}
			}
		}
	}
}

// Every key the help lists must do something: ask for an effect or change what is shown.
func TestEveryListedKeyDoesSomething(t *testing.T) {
	seen := map[string]string{}
	for _, b := range Bindings {
		for _, k := range b.Keys {
			if other, dup := seen[k]; dup {
				t.Errorf("%q is bound twice: %s and %s", k, other, b.Help)
			}
			seen[k] = b.Help
			m := open(t, "alerts")
			press(m, "/", "a", "l", "e", "r", "t", "enter", "f", "f") // mid-section, with a search on
			before := strings.Join(m.View(), "\n")
			if k == "2" {
				m = open(t, "all") // the key of the open section has nothing to change
				before = strings.Join(m.View(), "\n")
			}
			e := m.Press(k)
			if e == None && strings.Join(m.View(), "\n") == before {
				t.Errorf("%q (%s) changed nothing", k, b.Help)
			}
		}
	}
}

func TestSectionsOpenByKeyAndWrapAround(t *testing.T) {
	m := open(t, "all")
	press(m, "left")
	if Tabs[m.tab].Name != "Check" {
		t.Errorf("left of the first section is %s", Tabs[m.tab].Name)
	}
	press(m, "tab", "tab")
	if Tabs[m.tab].Name != "Alerts" {
		t.Errorf("two sections on is %s", Tabs[m.tab].Name)
	}
	for i, tab := range Tabs {
		press(m, tab.Key)
		if m.tab != i {
			t.Errorf("key %s opened %s", tab.Key, Tabs[m.tab].Name)
		}
	}
	if err := m.Open("nope"); err == nil || !strings.Contains(err.Error(), "alerts") {
		t.Errorf("an unknown section must list the known ones: %v", err)
	}
}

func TestScrollStopsAtBothEndsAndIsKeptPerSection(t *testing.T) {
	m := open(t, "alerts")
	press(m, "up", "pgup")
	if m.top[m.tab] != 0 {
		t.Error("scrolled above the first line")
	}
	press(m, "G", "down", "pgdn")
	if want := len(m.lines()) - m.body(); m.top[m.tab] != want {
		t.Errorf("end is %d, want %d", m.top[m.tab], want)
	}
	at := m.top[m.tab]
	press(m, "3", "2")
	if m.top[m.tab] != at {
		t.Error("coming back to a section lost the place")
	}
	m.SetSnapshot(busy())
	if m.View(); m.top[m.tab] != at {
		t.Error("new data moved the reader")
	}
	m.SetSnapshot(report.Snapshot{})
	if m.View(); m.top[m.tab] != 0 {
		t.Error("a section that shrank must not be scrolled past its end")
	}
}

func TestPagingShowsEveryLine(t *testing.T) {
	m := open(t, "alerts")
	shown := map[string]bool{}
	for i := 0; i < 100; i++ {
		for _, r := range m.View() {
			shown[r] = true
		}
		press(m, " ")
	}
	for _, l := range m.lines() {
		if !shown[l] {
			t.Errorf("paging skipped %q", l)
		}
	}
}

func TestSearchFindsMovesAndClears(t *testing.T) {
	m := open(t, "alerts")
	press(m, "/", "A", "L", "x", "backspace", "E", "R", "T", " ", "4", "enter")
	if f := footer(m); !strings.Contains(f, "match 1 of 10") {
		t.Fatalf("footer %q", f)
	}
	visible := func(s string) bool { return strings.Contains(strings.Join(m.View()[2:23], "\n"), s) }
	if !visible("alert 40") {
		t.Error("the match is not on screen")
	}
	press(m, "N")
	if !visible("alert 49") || !strings.Contains(footer(m), "match 10 of 10") {
		t.Errorf("previous from the first must be the last: %q", footer(m))
	}
	press(m, "n")
	if !visible("alert 40") {
		t.Error("next from the last must be the first")
	}
	press(m, "/", "z", "z", "enter")
	if !strings.Contains(footer(m), "not in this section") {
		t.Errorf("footer %q", footer(m))
	}
	press(m, "esc", "n")
	if !strings.Contains(footer(m), "nothing searched") {
		t.Errorf("footer %q", footer(m))
	}
	if e := press(m, "/", "q"); e != None {
		t.Error("q typed into a search must not quit")
	}
}

func TestCutTextCanBeReadInFull(t *testing.T) {
	m := open(t, "alerts")
	if strings.Contains(strings.Join(m.lines(), "\n"), "tail00") {
		t.Fatal("the fixture's long text was meant to be cut")
	}
	press(m, "w")
	if !strings.Contains(strings.Join(m.lines(), "\n"), "tail00") {
		t.Error("w does not show the end of a long text")
	}
}

func TestSwitchesNeedAYes(t *testing.T) {
	for key, want := range map[string]Effect{"o": SetMain, "a": SetAgent} {
		m := open(t, "all")
		if e := m.Press(key); e != None {
			t.Fatalf("%s acted without asking", key)
		}
		if !strings.Contains(footer(m), "y = yes") {
			t.Errorf("no question shown: %q", footer(m))
		}
		for _, no := range []string{"n", "enter", " ", "esc", key} {
			press(m, "esc")
			m.Press(key)
			if e := m.Press(no); e != None {
				t.Errorf("%s then %q acted", key, no)
			}
		}
		m.Press(key)
		if e := m.Press("y"); e != want {
			t.Errorf("%s then y gave %v", key, e)
		}
		if m.Want != (key == "a") { // the fixture has JunkMaxxer on and the agent off
			t.Errorf("%s asks for %v", key, m.Want)
		}
	}
}

func TestCtrlCQuitsFromEveryState(t *testing.T) {
	for _, keys := range [][]string{{}, {"?"}, {"/", "x"}, {"o"}} {
		m := open(t, "all")
		press(m, keys...)
		if m.Press("ctrl-c") != Quit {
			t.Errorf("not after %v", keys)
		}
	}
}

func TestHelpListsEveryBinding(t *testing.T) {
	m := New(busy(), 30, 100, false)
	press(m, "?")
	v := strings.Join(m.View(), "\n")
	for _, b := range Bindings {
		if !strings.Contains(v, b.Show) || !strings.Contains(v, b.Help) {
			t.Errorf("help lacks %s", b.Show)
		}
	}
	m = New(busy(), 24, 80, false) // the smallest common terminal
	press(m, "?")
	v = strings.Join(m.View(), "\n")
	for _, b := range Bindings {
		if !strings.Contains(v, b.Show) {
			t.Errorf("help on 80x24 lacks %s", b.Show)
		}
	}
}

func TestLineModeCommands(t *testing.T) {
	m := open(t, "all")
	m.Lines = true
	do := func(line string) Effect { return m.Command(line + "\r\n") }
	do("alerts")
	if Tabs[m.tab].Name != "Alerts" {
		t.Error("a section name must open it")
	}
	do("")
	if m.top[m.tab] != m.body()-1 {
		t.Error("Enter alone must page down")
	}
	do("home")
	do("jjj")
	if m.top[m.tab] != 3 {
		t.Errorf("jjj moved to %d", m.top[m.tab])
	}
	do("/alert 4")
	if !strings.Contains(footer(m), "match 1 of 10") {
		t.Errorf("footer %q", footer(m))
	}
	// A mistyped word must do nothing: "banana" holds b, a and n, "hello" holds o.
	at := m.top
	for _, w := range []string{"banana", "hello", "oy", "yes"} {
		if e := do(w); e != None || m.mode != browse || m.top != at || !strings.Contains(footer(m), "no command") {
			t.Errorf("%q acted: %q", w, footer(m))
		}
	}
	do("o")
	if do("yes") != SetMain {
		t.Error("o then yes must switch")
	}
	for _, w := range []string{"q", "quit", "exit"} {
		if do(w) != Quit {
			t.Errorf("%s does not quit", w)
		}
	}
	if v := strings.Join(m.View(), "\n"); strings.Contains(v, "\x1b") {
		t.Error("line mode must not send escape codes")
	}
}

func TestDiffSendsOnlyChangedRows(t *testing.T) {
	a := []string{"one", "two", "three"}
	if got := Diff(a, []string{"one", "2", "three"}); got != "\x1b[2;1H\x1b[2K2" {
		t.Errorf("%q", got)
	}
	if got := Diff(a, a); got != "" {
		t.Errorf("an unchanged screen sent %q", got)
	}
	if got := Diff(nil, a); !strings.HasPrefix(got, "\x1b[2J") || strings.Count(got, "\x1b[2K") != 3 {
		t.Errorf("%q", got)
	}
}

func TestDecoder(t *testing.T) {
	cases := map[string][]string{
		"jq":                    {"j", "q"},
		"\x1b[A\x1bOB":          {"up", "down"},
		"\x1b[1;5C\x1b[D":       {"right", "left"},
		"\x1b[5~\x1b[6~":        {"pgup", "pgdn"},
		"\x1b[H\x1b[F\x1b[1~":   {"home", "end", "home"},
		"\x1b[Z\t\r\x7f\x08":    {"shift-tab", "tab", "enter", "backspace", "backspace"},
		"\x03\x04\x0c":          {"ctrl-c", "ctrl-d", "ctrl-l"},
		"\x1b[15~\x1b[200~x":    {"x"}, // F5 and a paste marker: dropped whole, not typed as commands
		"\x1bq":                 nil,   // Alt+q is not q
		"caf\u00e9":             {"c", "a", "f"},
		"\x1b[24;80Rj\x1b[1;2R": {"j"},
	}
	for in, want := range cases {
		// Whole, and split at every point: a slow link may deliver a key in pieces.
		for cut := 0; cut < len(in); cut++ {
			var rows, cols int
			d := Decoder{Size: func(r, c int) { rows, cols = r, c }}
			got := append(d.Feed([]byte(in[:cut])), d.Feed([]byte(in[cut:]))...)
			if !(len(got) == 0 && len(want) == 0) && !reflect.DeepEqual(got, want) {
				t.Errorf("%q cut at %d: %q, want %q", in, cut, got, want)
			}
			if d.Pending() {
				t.Errorf("%q left something behind", in)
			}
			if strings.Contains(in, "24;80R") && (rows != 24 || cols != 80) {
				t.Errorf("size %dx%d", rows, cols)
			}
		}
	}
	d := Decoder{}
	if got := d.Feed([]byte("\x1b")); got != nil || !d.Pending() {
		t.Error("a lone Escape byte is not decided yet")
	}
	if got := d.Flush(); !reflect.DeepEqual(got, []string{"esc"}) || d.Pending() {
		t.Errorf("%q", got)
	}
	d.Feed([]byte("\x1b[" + strings.Repeat("1", 500)))
	if d.Pending() {
		t.Error("an endless sequence must be given up")
	}
}

func TestOperatorGuideListsEveryKey(t *testing.T) {
	b, err := os.ReadFile("../../REPORT.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range Bindings {
		if !strings.Contains(string(b), "| `"+x.Show+"` | "+x.Help+" |") {
			t.Errorf("REPORT.md lacks the row for %s: %s", x.Show, x.Help)
		}
	}
}

func TestAMessageCannotDriveTheTerminal(t *testing.T) {
	m := open(t, "all")
	m.Say("not changed: \x1b]0;t\x07")
	if strings.ContainsAny(strings.Join(m.View(), ""), "\x07") || !strings.Contains(footer(m), "]0;t") {
		t.Errorf("%q", footer(m))
	}
}
