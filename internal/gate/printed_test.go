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
		if i < 0 || got[i+1] != "  | stack 0" || !slices.Contains(got, "  | stack 8") || got[len(got)-1] != "  | stack 39" || len(got) > 3+3*keptLines {
			t.Errorf("%d lines before: %q", before, got)
		}
	}
	// A test that only talks of one hides neither the real one after it nor why it failed.
	for _, at := range []int{1, 20} {
		p := printed{}
		say(p, "a TestX", at, "recovered panic: case")
		p.add("a TestX", "got 3, want 4\n")
		say(p, "a TestX", 22-at, "recovered panic: case")
		if got := p.explain([]string{"a TestX"}, []string{"a"}); !slices.Contains(got, "  | got 3, want 4") {
			t.Errorf("after %d: %q", at, got)
		}
	}
	p := printed{}
	say(p, "a TestX", 40, "panic: word")
	p.add("a TestX", strings.Repeat("x", 500)+"fatal error: boom\n")
	say(p, "a TestX", 40, "stack")
	got := p.explain(nil, []string{"a"})
	if !slices.Contains(got, "  | fatal error: boom") || !slices.Contains(got, "  | panic: word 0") {
		t.Errorf("%q", got)
	}
	// Shown and not kept are all there were: 40 words, the long line in two, 40 of the stack.
	sum := 0
	for _, s := range got[1:] {
		n := 1
		fmt.Sscanf(s, "  (%d lines not kept)", &n)
		sum += n
	}
	if sum != 82 {
		t.Errorf("%d lines in all: %q", sum, got)
	}
}

func TestALineWithoutAnEndDoesNotGrow(t *testing.T) {
	p := printed{}
	for range 1000 {
		p.add("a TestX", strings.Repeat("x", 1000))
	}
	if l := p["a TestX"]; len(l.first) != 1 || len(l.now.text) != keptWidth {
		t.Errorf("%d lines, the latest of %d", len(l.first), len(l.now.text))
	}
	p.add("a TestY", "=== want\n=== RUN   TestY\n")
	if got := p["a TestY"].show(); !slices.Equal(got, []string{"  | === want"}) {
		t.Errorf("%q", got)
	}
}

func TestNoKindOfFailureCrowdsOutTheOthers(t *testing.T) {
	p := printed{}
	var failures, pkgs []string
	for i := range 20 {
		failures = append(failures, fmt.Sprintf("a TestF/%d", i))
		pkgs = append(pkgs, fmt.Sprintf("b%02d", i))
		p.add(failures[i], "said\n")
		p.add(pkgs[i]+" ", "FAIL [build failed]\n")
		p.add(fmt.Sprintf("z TestHangs%02d", i), "waits\n")
	}
	p.add("a ", "FAIL\n")
	p.add("ab TestOther", "of a package that passed\n")
	heads := func() (out []string) {
		for _, s := range p.explain(failures, append(pkgs, "a", "z")) {
			if name, ok := strings.CutPrefix(s, "printed by "); ok {
				out = append(out, strings.TrimSuffix(name, ":"))
			}
		}
		return out
	}
	want := []string{"z TestHangs00", "z TestHangs01", "z TestHangs02", "z TestHangs03", "b00", "b01", "a TestF/0", "a TestF/1"}
	if got := heads(); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	// A package's own output is of use next to a failed test only if it panicked, as TestMain can.
	p.add("a ", "panic: in TestMain\n")
	if got := heads(); got[4] != "a" {
		t.Errorf("%q", got)
	}
}

func TestTheOutputOfToolsIsCleaned(t *testing.T) {
	if got := lastLines([]byte("gone\n\x1b[31mred\r\n\u202e∀ x\n"), 2); !slices.Equal(got, []string{"[31mred", "∀ x"}) {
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
	p = printed{}
	p.add("a ", "FAIL\n")
	if got := p.explain(nil, []string{"a"}); !slices.Equal(got, []string{"printed by a:", "  | FAIL"}) {
		t.Errorf("%q", got)
	}
}
