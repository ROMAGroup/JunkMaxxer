package proc

import (
	"bytes"
	"os"
	"os/exec"
	"testing"
	"time"
)

// The test binary doubles as the command: with PROC_TEST_CHILD it prints a line, leaves a child
// that holds the output open for that long, and exits 3.
func TestMain(m *testing.M) {
	if d, err := time.ParseDuration(os.Getenv("PROC_TEST_HOLD")); err == nil {
		time.Sleep(d)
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
		os.Exit(3)
	}
	os.Exit(m.Run())
}

// The deadline passes while only the child is left: the command had already ended, with 3.
func TestAChildLeftBehindIsNeitherTimedNorATimeout(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, hold := range []string{"3s", "20s"} {
		t.Run(hold, func(t *testing.T) {
			t.Parallel()
			var log bytes.Buffer
			r, err := Run("", []string{exe}, []string{"PROC_TEST_CHILD=" + hold}, 2*time.Second, &log, 100)
			if err != nil || r.TimedOut || r.ExitCode != 3 || r.Seconds > 1.5 || log.String() != "printed\n" {
				t.Fatalf("%+v %v, log %q", r, err, log.String())
			}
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
