package grade

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// The test binary doubles as the graded command. It leaves a child that holds the output open, says
// it is done, and exits 0.
func TestMain(m *testing.M) {
	if d, err := time.ParseDuration(os.Getenv("GRADE_TEST_HOLD")); err == nil {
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
		os.Stdout.WriteString("done:" + os.Getenv("JM_SEED") + "\n")
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// Work that finished in time must not fail because a child it left behind outlived the deadline.
func TestAChildLeftBehindDoesNotTurnAPassIntoATimeout(t *testing.T) {
	t.Setenv("GRADE_TEST_CHILD", "3s")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	r, err := runOnce(dir, []string{exe}, "abc", "done", 2*time.Second, filepath.Join(dir, "log"))
	if err != nil || r.TimedOut || r.ExitCode != 0 || !r.Completed || r.Seconds > 1.5 {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = runOnce(dir, []string{"jm-no-such-command-xyz"}, "abc", "done", 2*time.Second, filepath.Join(dir, "log"))
	if err != nil || r.TimedOut || r.ExitCode != -1 || r.Completed {
		t.Fatalf("no such command: %+v %v", r, err)
	}
}
