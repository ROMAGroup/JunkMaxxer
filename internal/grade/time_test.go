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
// GRADE_TEST_SLEEP the command says so and then runs on for that long. It notes in the file
// GRADE_TEST_ENDED when it was done.
func TestMain(m *testing.M) {
	done := func() { os.Stdout.WriteString("done:" + os.Getenv("JM_SEED") + "\n") }
	late := os.Getenv("GRADE_TEST_LATE") != ""
	if d, err := time.ParseDuration(os.Getenv("GRADE_TEST_HOLD")); err == nil {
		time.Sleep(d)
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
		if f := os.Getenv("GRADE_TEST_ENDED"); f != "" {
			_ = os.WriteFile(f, []byte(time.Now().Format(time.RFC3339Nano)), 0o600)
		}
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
// A run says something about that only if the deadline passed while just the child was left. How long
// a program takes to start differs a hundredfold between machines and moments, so the deadline is
// set by what the last run took, and a run that missed that moment is repeated.
func TestAChildLeftBehindDoesNotTurnAPassIntoATimeout(t *testing.T) {
	t.Setenv("GRADE_TEST_CHILD", "3s")
	timeout, wrong := 2*time.Second, 0
	for range 12 {
		note := filepath.Join(t.TempDir(), "ended")
		t.Setenv("GRADE_TEST_ENDED", note)
		start := time.Now()
		r := graded(t, timeout)
		all := time.Since(start)
		b, _ := os.ReadFile(note)
		ended, err := time.Parse(time.RFC3339Nano, string(b))
		if err != nil { // stopped before it was done
			timeout *= 2
			continue
		}
		own := ended.Sub(start)
		if own+500*time.Millisecond < timeout && timeout < all {
			if !r.TimedOut && r.ExitCode == 0 && r.Completed && r.Seconds < timeout.Seconds() {
				return
			}
			// The system can be slow to end a program that is done, so once is not enough.
			if wrong++; wrong == 3 {
				t.Fatalf("done after %v of %v, and judged %+v", own, timeout, r)
			}
		}
		timeout = own + 1500*time.Millisecond
	}
	t.Fatal("this machine is too uneven to tell: in no run did the deadline pass while only the child was left")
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
