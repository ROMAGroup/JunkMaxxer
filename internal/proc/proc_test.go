package proc

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// The test binary doubles as the command: with PROC_TEST_CHILD it prints a line, leaves a child
// that holds the output open for that long, and exits 3. PROC_TEST_END and PROC_TEST_CHILD_END are
// the moments until which the command and its child stay besides. The child goes earlier once the
// folder PROC_TEST_CHILD_DIR has a file "stop" or is gone, and the command writes its number there.
func TestMain(m *testing.M) {
	until := func(name string) time.Time {
		at, _ := time.Parse(time.RFC3339Nano, os.Getenv(name))
		return at
	}
	dir := os.Getenv("PROC_TEST_CHILD_DIR")
	if d, err := time.ParseDuration(os.Getenv("PROC_TEST_HOLD")); err == nil {
		time.Sleep(d)
		for end := until("PROC_TEST_CHILD_END"); time.Now().Before(end) && there(dir) && !there(filepath.Join(dir, "stop")); {
			time.Sleep(20 * time.Millisecond)
		}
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
		if err := os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			panic(err)
		}
		time.Sleep(time.Until(until("PROC_TEST_END")))
		os.Exit(3)
	}
	os.Exit(m.Run())
}

func there(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// endChild tells the child of the command that used dir to stop, and waits until it has. It runs this
// test's own binary, which Windows does not let go test delete before that: every test passes, and
// the run fails.
func endChild(t *testing.T, dir string) {
	var child *os.Process // found before it is told, while the number is still its own
	if b, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
		if pid, err := strconv.Atoi(string(b)); err == nil {
			child, _ = os.FindProcess(pid)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600); err != nil {
		t.Error(err)
	}
	if child == nil {
		return // it had ended, or the command was killed before it wrote the number
	}
	gone := make(chan struct{})
	go func() {
		child.Wait() // on Unix this only says that it is not our child, and there it does not matter
		close(gone)
	}()
	select {
	case <-gone:
	case <-time.After(10 * time.Second):
		t.Log("the child is still there 10 s after it was told to stop")
	}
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
				dir := t.TempDir()
				t.Cleanup(func() { endChild(t, dir) })
				early := min(timeout/3, 2*time.Second)
				start := time.Now()
				r, err := Run("", []string{exe}, []string{"PROC_TEST_CHILD=1ms", "PROC_TEST_CHILD_DIR=" + dir,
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
