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
// and GRADE_TEST_CHILD_END are the moments until which the command and its child stay,
// and the child notes in the file GRADE_TEST_SPOKE when it has said so.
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
			_ = os.WriteFile(os.Getenv("GRADE_TEST_SPOKE"), []byte(time.Now().Format(time.RFC3339Nano)), 0o600)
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

// overlap runs a command that ends 1 to 2 s before its deadline and leaves a child that ends 2 s
// after it, by the clock, so how long they took to start makes no difference. A command that was
// still there at the deadline says nothing, and the next one gets twice the time. So does one whose
// child was to say that it is done and did so when nobody was reading any more.
func overlap(t *testing.T) (r RunResult, timeout time.Duration) {
	t.Helper()
	t.Setenv("GRADE_TEST_CHILD", "1ms")
	late := os.Getenv("GRADE_TEST_LATE") != ""
	for timeout = 3 * time.Second; timeout < 2*time.Minute; timeout *= 2 {
		note := filepath.Join(t.TempDir(), "spoke")
		t.Setenv("GRADE_TEST_SPOKE", note)
		early := min(timeout/3, 2*time.Second) // with the 2 s after it less than the 5 s that a child's output is read for
		start := time.Now()
		t.Setenv("GRADE_TEST_END", start.Add(timeout-early).Format(time.RFC3339Nano))
		t.Setenv("GRADE_TEST_CHILD_END", start.Add(timeout+2*time.Second).Format(time.RFC3339Nano))
		r = graded(t, timeout)
		if all := time.Since(start); all < timeout {
			t.Fatalf("back after %v, before the deadline of %v: the child did not outlive it. %+v", all, timeout, r)
		}
		took, spoke := spokeAfter(note, start)
		heard := spoke && took < r.Seconds+4.5
		if (!r.TimedOut || r.Seconds < (timeout-early/2).Seconds()) && (!late || heard || r.Completed) {
			return r, timeout
		}
		t.Logf("too slow for %v, so this says nothing: %+v", timeout, r)
	}
	t.Fatal("never ended before its deadline with its child heard after it: this machine is very slow, or the child's time counts as the command's")
	return r, timeout
}

// spokeAfter reads how many seconds after start the child noted that it had said it is done.
func spokeAfter(note string, start time.Time) (float64, bool) {
	b, _ := os.ReadFile(note)
	at, err := time.Parse(time.RFC3339Nano, string(b))
	return at.Sub(start).Seconds(), err == nil
}

// Work that finished in time must not fail because a child it left behind outlived the deadline, and
// the child's time is not the command's.
func TestAChildLeftBehindDoesNotTurnAPassIntoATimeout(t *testing.T) {
	if r, timeout := overlap(t); r.TimedOut || r.ExitCode != 0 || !r.Completed || r.Seconds >= timeout.Seconds() {
		t.Fatalf("a pass within %v was judged %+v", timeout, r)
	}
}

// Leaving the work to a child buys no time: what it finishes after the deadline is not finished.
func TestAChildLeftBehindCannotFinishAfterTheDeadline(t *testing.T) {
	t.Setenv("GRADE_TEST_LATE", "1")
	if r, timeout := overlap(t); r.Completed {
		t.Fatalf("finished 2 s after the deadline of %v: %+v", timeout, r)
	}
	// One that ends in time still counts. It has half of the time to start in.
	for timeout := 6 * time.Second; timeout < 2*time.Minute; timeout *= 2 {
		note := filepath.Join(t.TempDir(), "spoke")
		t.Setenv("GRADE_TEST_SPOKE", note)
		start := time.Now()
		t.Setenv("GRADE_TEST_END", start.Add(timeout/2).Format(time.RFC3339Nano))
		t.Setenv("GRADE_TEST_CHILD_END", start.Add(timeout/2+time.Second).Format(time.RFC3339Nano))
		r := graded(t, timeout)
		if r.Completed && r.ExitCode == 0 {
			return
		}
		took, spoke := spokeAfter(note, start)
		if spoke && took < timeout.Seconds()-1 && took < r.Seconds+4 && !r.TimedOut {
			t.Fatalf("done after %.1f s of %v, and judged %+v", took, timeout, r)
		}
		t.Logf("too slow for %v, so this says nothing: %+v", timeout, r)
	}
	t.Fatal("a child that ends in time was never counted")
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
