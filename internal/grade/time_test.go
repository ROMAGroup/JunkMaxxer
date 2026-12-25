package grade

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// The test binary doubles as the graded command. It leaves a child that holds the output open, says
// it is done, and exits 0. With GRADE_TEST_LATE the child says so instead, when it ends; with
// GRADE_TEST_SLEEP the command says so and then runs on for that long. GRADE_TEST_END
// and GRADE_TEST_CHILD_END are the moments until which the command and its child stay.
func TestMain(m *testing.M) {
	done := func() { os.Stdout.WriteString("done:" + os.Getenv("JM_SEED") + "\n") }
	stay := func(name string) {
		if at, err := time.Parse(time.RFC3339Nano, os.Getenv(name)); err == nil {
			time.Sleep(time.Until(at))
		}
	}
	late := os.Getenv("GRADE_TEST_LATE") != ""
	if d, err := time.ParseDuration(os.Getenv("GRADE_TEST_HOLD")); err == nil {
		time.Sleep(d)
		stay("GRADE_TEST_CHILD_END")
		if late {
			done()
		}
		os.Exit(0)
	}
	if d, err := time.ParseDuration(os.Getenv("GRADE_TEST_SLEEP")); err == nil {
		done()
		time.Sleep(d)
		os.Exit(0)
	}
	if d := os.Getenv("GRADE_TEST_CHILD"); d != "" {
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "GRADE_TEST_HOLD="+d)
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			panic(err)
		}
		if !late {
			done()
		}
		stay("GRADE_TEST_END")
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func graded(t *testing.T, timeout time.Duration, argv ...string) RunResult {
	t.Helper()
	if len(argv) == 0 {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		argv = []string{exe}
	}
	r, err := runOnce("", argv, "abc", "done", timeout, filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Work that finished in time must not fail because a child it left behind outlived the deadline, and
// the child's time is not the command's.
//
// The command ends a moment before the deadline and the child a second after it, by the clock, so
// how long they took to start makes no difference. Where even that moment has passed before the
// command was done, the run says nothing, and the next one gets twice the time.
func TestAChildLeftBehindDoesNotTurnAPassIntoATimeout(t *testing.T) {
	t.Setenv("GRADE_TEST_CHILD", "1ms")
	for timeout := 3 * time.Second; timeout < 2*time.Minute; timeout *= 2 {
		early := min(timeout/3, 3*time.Second) // less than the 5 s that a child's output is read for
		start := time.Now()
		t.Setenv("GRADE_TEST_END", start.Add(timeout-early).Format(time.RFC3339Nano))
		t.Setenv("GRADE_TEST_CHILD_END", start.Add(timeout+time.Second).Format(time.RFC3339Nano))
		r := graded(t, timeout)
		all := time.Since(start)
		switch {
		case r.TimedOut && r.Seconds >= (timeout-early/2).Seconds():
			t.Logf("too slow for %v, so this says nothing: %+v", timeout, r)
		case r.TimedOut || r.ExitCode != 0 || !r.Completed || r.Seconds >= timeout.Seconds():
			t.Fatalf("a pass within %v was judged %+v", timeout, r)
		case all < timeout:
			t.Fatalf("the child was gone after %v, before the deadline of %v", all, timeout)
		default:
			return
		}
	}
	t.Fatal("the command was never done in time")
}

// Leaving the work to a child buys no time: what it finishes after the deadline is not finished.
func TestAChildLeftBehindCannotFinishAfterTheDeadline(t *testing.T) {
	t.Setenv("GRADE_TEST_CHILD", "3s")
	t.Setenv("GRADE_TEST_LATE", "1")
	if r := graded(t, 2*time.Second); r.Completed {
		t.Fatalf("%+v", r)
	}
	if r := graded(t, 20*time.Second); !r.Completed || r.ExitCode != 0 {
		t.Fatalf("a child that ends in time still counts: %+v", r)
	}
}

func TestARunPastItsDeadlineIsATimeout(t *testing.T) {
	t.Setenv("GRADE_TEST_SLEEP", "20s")
	if r := graded(t, time.Second); !r.TimedOut || r.ExitCode != -1 || r.Seconds > 10 {
		t.Fatalf("%+v", r)
	}
	if r := graded(t, time.Second, "jm-no-such-command-xyz"); r.TimedOut || r.ExitCode != -1 || r.Completed {
		t.Fatalf("no such command: %+v", r)
	}
}
