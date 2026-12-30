package gate

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// A failure that does not come back is explained only by what it said.
func TestAFailedTestIsShownWithWhatItPrinted(t *testing.T) {
	home, root := fixture(t)
	write(t, root, "add_test.go", `package fixture

import "testing"

func TestGood(t *testing.T) { t.Log("nobody needs this") }

func TestWrong(t *testing.T) {
	t.Run("part", func(t *testing.T) { t.Errorf("got %d\nwant %d", 3, 4) })
	print("\x1b[2Jpackage failed: other")
}
`)
	c := status(check(t, home, root), "go test")
	all := strings.Join(c.Details, "\n")
	for _, want := range []string{"printed by fixture TestWrong/part:\n  | ", "add_test.go:8: got 3\n  | ", " want 4\n", "package failed: other"} {
		if !strings.Contains(all, want) {
			t.Errorf("%q is not in\n%s", want, all)
		}
	}
	if c.Status != Fail || strings.Contains(all, "nobody needs this") || strings.Contains(all, "\x1b") || slices.Contains(c.Details, "package failed: other") {
		t.Errorf("%s %s\n%s", c.Status, c.Summary, all)
	}
}

// A forged result can have any name, so the names are cleaned as well.
func TestNothingThatATestPrintsReachesTheTerminalRaw(t *testing.T) {
	home, root := fixture(t)
	write(t, root, "add_test.go", `package fixture

import (
	"fmt"
	"os"
	"testing"
)

func TestWrong(t *testing.T) { t.Error("\x1b[2Jred \u202e") }

func TestZ(t *testing.T) {
	fmt.Print("\n\x16--- FAIL: \x1b[8m\rPASS (0.00s)\n\x16=== RUN   \x1b[8m\rPASS\nhello\n")
	os.Exit(3)
}
`)
	c := status(check(t, home, root), "go test")
	if all := strings.Join(c.Details, "\n"); c.Status != Fail || strings.ContainsAny(all, "\x1b\r\u202e") || !strings.Contains(all, "red") || !strings.Contains(all, "hello") {
		t.Errorf("%s %q", c.Status, all)
	}
}

func TestATestThatNeverEndedIsShownWithWhatItPrinted(t *testing.T) {
	old := testLimit
	testLimit = time.Second
	defer func() { testLimit = old }()
	home, root := fixture(t)
	write(t, root, "add_test.go", "package fixture\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestHangs(t *testing.T) {\n\tprintln(\"waits for ever\")\n\ttime.Sleep(time.Hour)\n}\n")
	c := status(check(t, home, root), "go test")
	if all := strings.Join(c.Details, "\n"); !strings.Contains(all, "  | waits for ever\n") || !strings.Contains(all, "test timed out") {
		t.Errorf("%s %s\n%s", c.Status, c.Summary, all)
	}
}

func TestOnlyTheFirstAndTheLastLinesAreKept(t *testing.T) {
	p := printed{}
	p.add("a TestX", "=== RUN   TestX\n")
	for i := range 100 {
		p.add("a TestX", fmt.Sprintf("line %d", i)) // in two parts
		p.add("a TestX", ".\n")
	}
	p.add("a TestX", strings.Repeat("ü", 5000))
	got := p.explain([]string{"a TestX", "a TestSilent"}, []string{"a"})
	if len(got) != 1+keptLines+1+keptLines || got[0] != "printed by a TestX:" || got[1] != "  | line 0." || got[keptLines] != "  | line 9." ||
		got[keptLines+1] != "  (81 lines not kept)" || got[keptLines+2] != "  | line 91." || got[len(got)-2] != "  | line 99." || got[len(got)-1] != "  | "+strings.Repeat("ü", keptWidth) {
		t.Errorf("%q", got)
	}
}

// The message of a panic is what matters most, wherever it comes.
func TestThePanicIsKept(t *testing.T) {
	say := func(p printed, key string, n int, what string) {
		for i := range n {
			p.add(key, fmt.Sprintf("%s %d\n", what, i))
		}
	}
	for _, before := range []int{0, 3, 10, 15, 50} {
		p := printed{}
		say(p, "a TestX", before, "step")
		p.add("a TestX", "no line end")
		p.add("a TestX", "panic: boom\n")
		say(p, "a TestX", 40, "stack")
		got := p.explain(nil, []string{"a"})
		i := slices.Index(got, "  | panic: boom")
		if i < 0 || got[i+1] != "  | stack 0" || got[i+keptLines-1] != "  | stack 8" || got[len(got)-1] != "  | stack 39" || len(got) > 3+3*keptLines {
			t.Errorf("%d lines before: %q", before, got)
		}
	}
	// A test that only talks of one does not hide the real one after it.
	p := printed{}
	p.add("a TestX", "panic: a word\n")
	say(p, "a TestX", 40, "step")
	p.add("a TestX", "fatal error: boom\n")
	if got := p.explain(nil, []string{"a"}); !slices.Contains(got, "  | fatal error: boom") || !slices.Contains(got, "  (41 lines not kept)") {
		t.Errorf("%q", got)
	}
}

func TestALineWithoutAnEndDoesNotGrow(t *testing.T) {
	p := printed{}
	for range 1000 {
		p.add("a TestX", strings.Repeat("x", 1000))
	}
	if l := p["a TestX"]; len(l.first) != 1 || len(l.first[0]) != keptWidth {
		t.Errorf("%d lines, the first of %d", len(l.first), len(l.first[0]))
	}
	p.add("a TestY", "=== want\n=== RUN   TestY\n")
	if l := p["a TestY"]; !slices.Equal(l.first, []string{"=== want"}) {
		t.Errorf("%q", l.first)
	}
}

func TestATestThatHangsIsNotCrowdedOut(t *testing.T) {
	p := printed{}
	var failures []string
	for i := range 20 {
		key := fmt.Sprintf("a TestF/%d", i)
		p.add(key, "said\n")
		failures = append(failures, key)
	}
	p.add("a TestHangs", "waits\n")
	p.add("a ", "FAIL\n")
	p.add("ab TestOther", "of a package that passed\n")
	got := p.explain(failures, []string{"a"})
	if got[0] != "printed by a TestHangs:" || slices.Contains(got, "  | FAIL") || strings.Contains(strings.Join(got, "\n"), "TestOther") {
		t.Errorf("%q", got)
	}
	// Unless the package itself panicked, as TestMain can after a failed test.
	p.add("a ", "panic: in TestMain\n")
	if got := p.explain(failures, []string{"a"}); !slices.Contains(got, "  | panic: in TestMain") {
		t.Errorf("%q", got)
	}
}

func TestManyFailuresDoNotFillTheReport(t *testing.T) {
	p := printed{}
	var failures []string
	for i := range 100 {
		key := fmt.Sprintf("a Test%d", i)
		p.add(key, "said\n")
		failures = append(failures, key)
	}
	p.add("a ", "FAIL\n")
	got := p.explain(failures, []string{"a"})
	if len(got) != 2*keptTests+1 || got[len(got)-1] != "(92 more printed something; run them alone to see it)" {
		t.Errorf("%q", got)
	}
	// Without a failed test the package's own output is all there is.
	if got := p.explain(nil, []string{"a"}); got[0] != "printed by a:" || got[1] != "  | FAIL" {
		t.Errorf("%q", got)
	}
}
