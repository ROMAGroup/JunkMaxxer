package report

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// rewrite replaces every string reachable from v (fields, slices, map keys) with fn of it. Tests
// use it to push hostile text through every field at once, so a field added later is covered
// without anyone remembering to add it to a test.
func rewrite(v reflect.Value, fn func(string) string) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			rewrite(v.Elem(), fn)
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			return
		}
		for i := 0; i < v.NumField(); i++ {
			rewrite(v.Field(i), fn)
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			rewrite(v.Index(i), fn)
		}
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String || v.IsNil() {
			return
		}
		out := reflect.MakeMap(v.Type())
		for _, k := range v.MapKeys() {
			out.SetMapIndex(reflect.ValueOf(fn(k.String())).Convert(v.Type().Key()), v.MapIndex(k))
		}
		v.Set(out)
	case reflect.String:
		if v.CanSet() {
			v.SetString(fn(v.String()))
		}
	}
}

// hostile is the fixture with text appended to every string in it.
func hostile(suffix string) Snapshot {
	s := fixture()
	rewrite(reflect.ValueOf(&s).Elem(), func(old string) string { return old + suffix })
	return s
}

var ansiCode = regexp.MustCompile("\x1b\\[[0-9;]*m")

func TestDashboardIsPrintableASCIIWithinItsWidth(t *testing.T) {
	// Text from models and commands can hold anything: accents, symbols, tabs, newlines, and escape
	// codes that would repaint a terminal.
	snaps := map[string]Snapshot{"plain": fixture(), "hostile": hostile(" caf\u00e9 \u2713 \x1b[31mred\nnext\tline \u65e5\u672c")}
	for name, s := range snaps {
		for _, width := range []int{60, 72, 80, 100, 140, 240} {
			out := Text(s, TextOptions{Width: width})
			for n, line := range strings.Split(out, "\n") {
				if len(line) > width {
					t.Errorf("%s at width %d: line %d is %d wide: %q", name, width, n+1, len(line), line)
				}
				for i := 0; i < len(line); i++ {
					if line[i] < 0x20 || line[i] > 0x7e {
						t.Fatalf("%s at width %d: line %d holds byte %#x: %q", name, width, n+1, line[i], line)
					}
				}
			}
		}
	}
}

func TestDashboardWidthIsClampedToSomethingReadable(t *testing.T) {
	longest := func(o TextOptions) int {
		n := 0
		for _, l := range strings.Split(Text(fixture(), o), "\n") {
			n = max(n, len(l))
		}
		return n
	}
	if got := longest(TextOptions{}); got != defaultWidth {
		t.Errorf("default width %d, want %d", got, defaultWidth)
	}
	if got := longest(TextOptions{Width: 5}); got != minWidth {
		t.Errorf("width 5 rendered %d wide, want the minimum %d", got, minWidth)
	}
	if got := longest(TextOptions{Width: 9999}); got != maxWidth {
		t.Errorf("width 9999 rendered %d wide, want the maximum %d", got, maxWidth)
	}
}

func TestDashboardHasColourOnlyWhenAskedAndColourChangesNoText(t *testing.T) {
	s := fixture()
	plainOut := Text(s, TextOptions{Width: 90})
	if strings.Contains(plainOut, "\x1b") {
		t.Fatal("escape codes without -color")
	}
	coloured := Text(s, TextOptions{Width: 90, Color: true})
	if !strings.Contains(coloured, "\x1b[32mON\x1b[0m") {
		t.Error("with colour, an ON switch should be green")
	}
	if got := ansiCode.ReplaceAllString(coloured, ""); got != plainOut {
		t.Error("colour changed the layout: stripping the codes must give the plain dashboard")
	}
}

func TestStatusHeaderSaysSwitchesServiceAndLastCheck(t *testing.T) {
	header := func(s Snapshot) string {
		lines := strings.Split(Text(s, TextOptions{Width: 120}), "\n")
		return lines[2]
	}
	s := fixture()
	if got := header(s); !strings.Contains(got, "jm ON") || !strings.Contains(got, "agent ON") || !strings.Contains(got, "service UP watching") ||
		!strings.Contains(got, "check INCOMPLETE 2h ago") || !strings.Contains(got, "throttle 50%") {
		t.Errorf("header: %q", got)
	}
	s.Switches.Enabled, s.Switches.AgentMayRun, s.Service.Alive = false, false, false
	s.Gate.Verdict = "PASS"
	if got := header(s); !strings.Contains(got, "jm off") || !strings.Contains(got, "agent ON (waits: jm is off)") || !strings.Contains(got, "service down") || !strings.Contains(got, "check PASS") {
		t.Errorf("header with jm off: %q", got)
	}
	// Switched on with a dead service is the state an operator most needs to see.
	s.Switches.Enabled = true
	s.Derive()
	out := Text(s, TextOptions{Width: 120})
	if !strings.Contains(out, "service DOWN") || !strings.Contains(out, "switched on but the service is not running") {
		t.Errorf("a dead service behind an ON switch is not called out:\n%s", out)
	}
}

func TestNarrowHeaderWrapsBetweenItemsInsteadOfCuttingOne(t *testing.T) {
	out := Text(fixture(), TextOptions{Width: 60})
	head := strings.SplitN(out, "\n\n", 2)[0]
	for _, want := range []string{"jm ON", "agent ON", "service UP watching", "check INCOMPLETE 2h ago", "throttle 50%"} {
		if !strings.Contains(head, want) {
			t.Errorf("status item %q was lost at width 60:\n%s", want, head)
		}
	}
}

func TestSparkScalesFromLowestToHighestValue(t *testing.T) {
	rows := spark([]float64{10, 20, 30}, 10)
	if len(rows) != sparkRows {
		t.Fatalf("rows: %d", len(rows))
	}
	if got := strings.Join(rows, "/"); got != "  |/ :|/.||" {
		t.Errorf("rising series drew %q", got)
	}
	// A flat series has no range; it must not divide by zero or look like a floor or a ceiling.
	if got := strings.Join(spark([]float64{5, 5}, 10), "/"); got != "  /::/||" {
		t.Errorf("flat series drew %q", got)
	}
	// More samples than columns: the newest are kept.
	if got := spark([]float64{1, 2, 3, 100}, 2); len(got[0]) != 2 || got[0][1] != '|' {
		t.Errorf("did not keep the newest samples: %q", got)
	}
}

func TestBarNeverShowsASmallValueAsNothing(t *testing.T) {
	cases := []struct {
		frac float64
		want string
	}{
		{0, "[..........]"}, {0.001, "[#.........]"}, {0.5, "[#####.....]"}, {1, "[##########]"}, {7, "[##########]"}, {-1, "[..........]"},
	}
	for _, c := range cases {
		if got := bar(c.frac, 12); got != c.want {
			t.Errorf("bar(%v) = %s, want %s", c.frac, got, c.want)
		}
	}
}

func TestSig3KeepsThreeSignificantFigures(t *testing.T) {
	cases := map[float64]string{
		0: "0", 1: "1", 12: "12", 123: "123", 1234: "1230", 9999: "10000", 12345: "12.3k", 1234567: "1.23M", 2.5e9: "2.5G",
		1.5: "1.5", 12.34: "12.3", 0.5: "0.5", 0.01234: "0.0123", 0.000456: "0.000456", 99.96: "100", -8.814: "-8.81", 41.02: "41",
	}
	for in, want := range cases {
		if got := sig3(in); got != want {
			t.Errorf("sig3(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestAgesAreCompactAndSaySoWhenAhead(t *testing.T) {
	now := fixtureNow
	cases := []struct {
		d    time.Duration
		want string
	}{
		{0, "0s"}, {45 * time.Second, "45s"}, {12 * time.Minute, "12m"}, {3 * time.Hour, "3h"}, {50 * time.Hour, "2d"}, {-12 * time.Minute, "+12m"},
	}
	for _, c := range cases {
		if got := age(now, now.Add(-c.d)); got != c.want {
			t.Errorf("age(%v) = %q, want %q", c.d, got, c.want)
		}
	}
	if age(now, time.Time{}) != "" || ageWords(now, time.Time{}) != "never" {
		t.Error("a time that was never set must not render as an age")
	}
}

func TestCleanFoldsCommonPunctuationAndMasksTheRest(t *testing.T) {
	if got := clean("it\u2019s 5\u00d7 \u2192 done\u2026\n next"); got != "it's 5x -> done... next" {
		t.Errorf("clean = %q", got)
	}
	if got := clean("\u65e5\u672c \x1b[0m"); got != "?? ?[0m" {
		t.Errorf("clean = %q", got)
	}
}

func reflectValue(s *Snapshot) reflect.Value { return reflect.ValueOf(s).Elem() }

func TestBlocksTogetherAreTheDashboard(t *testing.T) {
	s := fixture()
	all := Block(s, "all", TextOptions{Width: 100})
	for _, b := range blocks {
		if b.id == "setup" {
			continue // the fixture has everything set up; TestFreshMachine covers this block
		}
		one := strings.TrimSpace(Block(s, b.id, TextOptions{Width: 100}))
		if one == "" {
			t.Errorf("%s is empty", b.id)
		}
		if !strings.Contains(all, one) {
			t.Errorf("%s on its own differs from its part of the whole:\n%s", b.id, one)
		}
		if empty := Block(Snapshot{}, b.id, TextOptions{Width: 100}); strings.TrimSpace(empty) == "" {
			t.Errorf("%s says nothing on a fresh machine", b.id)
		}
	}
}

func TestFullTextCutsNothing(t *testing.T) {
	// Every string gets a long tail; in full mode each tail must be there, however it was wrapped.
	s := hostile(strings.Repeat(" padding", 30) + " endmark")
	squash := func(o TextOptions) string { return strings.Join(strings.Fields(Block(s, "all", o)), "") }
	cut, full := squash(TextOptions{Width: 80}), squash(TextOptions{Width: 80, Full: true})
	if a, b := strings.Count(cut, "endmark"), strings.Count(full, "endmark"); b <= a {
		t.Errorf("full mode shows %d endings, cut mode %d", b, a)
	}
	for _, l := range strings.Split(Block(s, "all", TextOptions{Width: 80, Full: true}), "\n") {
		if len(l) > 80 {
			t.Errorf("%d wide: %q", len(l), l)
		}
	}
	for _, a := range s.Attention {
		if !strings.Contains(full, strings.Join(strings.Fields(clean(a)), "")) {
			t.Errorf("not in full: %q", a)
		}
	}
}
