package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// A target that fails must fail the run and keep its own line, however many are built at once and
// in whatever order they end.
func TestEveryTargetIsBuiltOnceAndReported(t *testing.T) {
	var targets, want []string
	for i := range 40 {
		name := fmt.Sprintf("os%d/arch", i)
		targets = append(targets, name)
		status := "ok"
		switch i % 10 {
		case 3:
			status = "skip"
		case 7:
			status = "FAIL"
		}
		want = append(want, fmt.Sprintf("%-18s %-5s about %s", name, status, name))
	}
	want = append(want, "32 built, 4 skipped, 4 failed", "")
	for _, atOnce := range []int{0, 1, 4, 100} {
		var mu sync.Mutex
		built := map[string]int{}
		build := func(name string) (string, error) {
			mu.Lock()
			built[name]++
			n := len(built)
			mu.Unlock()
			time.Sleep(time.Duration(n%5) * time.Millisecond)
			switch {
			case strings.HasSuffix(name, "3/arch"):
				return "about " + name, errSkipped
			case strings.HasSuffix(name, "7/arch"):
				return "about " + name, errors.New("does not compile")
			}
			return "about " + name, nil
		}
		var out bytes.Buffer
		if buildAll(&out, targets, atOnce, build) {
			t.Errorf("%d at once: four targets failed and the run passed", atOnce)
		}
		if got := out.String(); got != strings.Join(want, "\n") {
			t.Errorf("%d at once:\n%s", atOnce, got)
		}
		for _, name := range targets {
			if built[name] != 1 {
				t.Errorf("%d at once: %s was built %d times", atOnce, name, built[name])
			}
		}
	}
	good := func(string) (string, error) { return "", nil }
	if !buildAll(&bytes.Buffer{}, targets, 4, good) {
		t.Error("nothing failed and the run did not pass")
	}
	needsNDK := func(string) (string, error) { return "", errSkipped }
	if !buildAll(&bytes.Buffer{}, targets, 4, needsNDK) {
		t.Error("a target that is skipped by name is not a failure")
	}
}
