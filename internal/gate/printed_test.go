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
