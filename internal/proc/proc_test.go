package proc

import (
	"bytes"
	"os"
	"os/exec"
	"testing"
	"time"

	"junkmaxxer/internal/leftover"
)

// The test binary doubles as the command: with PROC_TEST_CHILD it prints a line, leaves a child
// that holds the output open for that long, and exits 3. PROC_TEST_END and PROC_TEST_CHILD_END are
// the moments until which the command and its child stay besides; the child goes with its test.
func TestMain(m *testing.M) {
	until := func(name string) time.Time {
		at, _ := time.Parse(time.RFC3339Nano, os.Getenv(name))
		return at
	}
	if d, err := time.ParseDuration(os.Getenv("PROC_TEST_HOLD")); err == nil {
		time.Sleep(d)
		leftover.Stay(until("PROC_TEST_CHILD_END"))
		os.Exit(0)
	}
	if d := os.Getenv("PROC_TEST_CHILD"); d != "" {
		os.Stdout.WriteString("printed\n")
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "PROC_TEST_HOLD="+d)
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			panic(err)
		}
		leftover.Started(child.Process)
		time.Sleep(time.Until(until("PROC_TEST_END")))
		os.Exit(3)
	}
	if dir := os.Getenv("PROC_TEST_BEAT"); dir != "" {
		beat(dir)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// The deadline passes while only the child is left: the command had already ended, with 3.
//
// The command ends 1 to 2 s before the deadline and the child some time after it, by the clock, so
// how long they took to start makes no difference. A command that was still there at the deadline
// says nothing, and the next one gets twice the time.
func TestAChildLeftBehindIsNeitherTimedNorATimeout(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, after := range []time.Duration{2 * time.Second, 20 * time.Second} { // the second is not waited for
		t.Run(after.String(), func(t *testing.T) {
			t.Parallel()
			for timeout := 3 * time.Second; timeout < 2*time.Minute; timeout *= 2 {
				var log bytes.Buffer
				early := min(timeout/3, 2*time.Second)
				start := time.Now()
				r, err := Run("", []string{exe}, []string{leftover.Setting(t), "PROC_TEST_CHILD=1ms",
					"PROC_TEST_END=" + start.Add(timeout-early).Format(time.RFC3339Nano),
					"PROC_TEST_CHILD_END=" + start.Add(timeout+after).Format(time.RFC3339Nano)}, timeout, &log, 100)
				all := time.Since(start)
				if err == nil && r.TimedOut && r.Seconds >= (timeout-early/2).Seconds() {
					t.Logf("too slow for %v, so this says nothing: %+v", timeout, r)
					continue
				}
				if err != nil || r.TimedOut || r.ExitCode != 3 || r.Seconds >= timeout.Seconds() || log.String() != "printed\n" {
					t.Fatalf("within %v: %+v %v, log %q", timeout, r, err, log.String())
				}
				if all < timeout {
					t.Fatalf("back after %v, with a deadline of %v and a child that stays %v longer", all, timeout, after)
				}
				return
			}
			t.Fatal("never ended before its deadline: this machine is very slow, or the child's time counts as the command's")
		})
	}
}

func TestACommandPastItsDeadlineIsATimeout(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r, err := Run("", []string{exe}, []string{"PROC_TEST_HOLD=20s"}, time.Second, &bytes.Buffer{}, 1)
	if err != nil || !r.TimedOut || r.ExitCode != -1 || r.Seconds > 10 {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestACommandThatCannotStartIsAnError(t *testing.T) {
	if r, err := Run("", []string{"jm-no-such-command-xyz"}, nil, time.Second, &bytes.Buffer{}, 1); err == nil {
		t.Fatalf("%+v", r)
	}
}

func TestACommandThatCannotStartIsAnErrorAfterTheDeadlineToo(t *testing.T) {
	if r, err := Run("", []string{"jm-no-such-command-xyz"}, nil, time.Nanosecond, &bytes.Buffer{}, 1); err == nil {
		t.Fatalf("%+v", r)
	}
}
