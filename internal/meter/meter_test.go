package meter

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/leftover"
)

// The test binary doubles as the measured child: with JM_METER_HELPER set it prints lines and exits.
func TestMain(m *testing.M) {
	if n := os.Getenv("JM_METER_HELPER"); n != "" {
		lines, _ := strconv.Atoi(n)
		for i := 1; i <= lines; i++ {
			fmt.Printf("line %d\n", i)
		}
		fmt.Fprint(os.Stderr, "partial-no-newline")
		code, _ := strconv.Atoi(os.Getenv("JM_METER_EXIT"))
		if d := os.Getenv("JM_METER_CHILD"); d != "" {
			child := exec.Command(os.Args[0])
			child.Env = append(os.Environ(), "JM_METER_CHILD=", "JM_METER_HOLD="+d)
			child.Stdout = os.Stdout
			if err := child.Start(); err != nil {
				panic(err)
			}
			leftover.Started(child.Process)
		}
		if d, err := time.ParseDuration(os.Getenv("JM_METER_HOLD")); err == nil {
			leftover.Stay(time.Now().Add(d))
			fmt.Println("late line")
		}
		if os.Getenv("JM_METER_SLEEP") != "" {
			leftover.Stay(time.Now().Add(10 * time.Second)) // the child has this setting too
		}
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func helper(t *testing.T, opt Options, env ...string) Result {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	opt.Env = append(append(opt.Env, leftover.Setting(t)), env...)
	if opt.LogPath == "" {
		opt.LogPath = filepath.Join(t.TempDir(), "run.log")
	}
	r, err := Run([]string{exe}, opt)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestTailAndLog(t *testing.T) {
	r := helper(t, Options{TailLines: 3}, "JM_METER_HELPER=100", "JM_METER_EXIT=0")
	if r.ExitCode != 0 {
		t.Fatalf("exit %d", r.ExitCode)
	}
	want := []string{"line 99", "line 100", "partial-no-newline"}
	if strings.Join(r.Tail, "|") != strings.Join(want, "|") {
		t.Fatalf("tail %q, want %q", r.Tail, want)
	}
	b, err := os.ReadFile(r.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "line 1\n") || int64(len(b)) != r.LogBytes || r.LogTruncated {
		t.Fatalf("log incomplete: %d bytes, reported %d, truncated %v", len(b), r.LogBytes, r.LogTruncated)
	}
	if r.WallSec <= 0 {
		t.Fatal("no wall time measured")
	}
}

func TestLogCapTruncates(t *testing.T) {
	r := helper(t, Options{LogCap: 50}, "JM_METER_HELPER=100", "JM_METER_EXIT=0")
	if !r.LogTruncated || r.LogBytes != 50 {
		t.Fatalf("truncated=%v bytes=%d, want true/50", r.LogTruncated, r.LogBytes)
	}
	if st, _ := os.Stat(r.LogPath); st.Size() != 50 {
		t.Fatalf("log file is %d bytes", st.Size())
	}
	if r.Tail[len(r.Tail)-1] != "partial-no-newline" {
		t.Fatal("tail must still see output past the log cap")
	}
}

func TestExitCodeReported(t *testing.T) {
	r := helper(t, Options{}, "JM_METER_HELPER=1", "JM_METER_EXIT=3")
	if r.ExitCode != 3 {
		t.Fatalf("exit %d, want 3", r.ExitCode)
	}
	if d := Diagnose(r, 1, 4); !strings.Contains(d[0], "exit 3") {
		t.Fatalf("diagnosis %v", d)
	}
}

func TestTimeout(t *testing.T) {
	t.Parallel()
	r := helper(t, Options{Timeout: 300 * time.Millisecond}, "JM_METER_HELPER=1", "JM_METER_SLEEP=1")
	if !r.TimedOut || r.ExitCode != -1 {
		t.Fatalf("timedout=%v exit=%d", r.TimedOut, r.ExitCode)
	}
}

// A command that leaves a child behind is timed up to its own end.
func TestAChildLeftBehindIsNotTimed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		hold string
		left bool
	}{{"2s", false}, {"20s", true}} {
		t.Run(c.hold, func(t *testing.T) {
			t.Parallel()
			r := helper(t, Options{}, "JM_METER_HELPER=1", "JM_METER_CHILD="+c.hold)
			if r.WallSec > 1.5 || r.LeftChildren != c.left || r.ExitCode != 0 {
				t.Fatalf("wall=%.2f left=%v exit=%d", r.WallSec, r.LeftChildren, r.ExitCode)
			}
			// What the child still prints within the delay is kept.
			if got := strings.Contains(strings.Join(r.Tail, "\n"), "late line"); got == c.left {
				t.Fatalf("tail %q", r.Tail)
			}
		})
	}
}

func TestADeadlineAfterTheCommandEndedIsNoTimeout(t *testing.T) {
	t.Parallel()
	r := helper(t, Options{Timeout: 2 * time.Second}, "JM_METER_HELPER=1", "JM_METER_CHILD=3s")
	if r.TimedOut || r.ExitCode != 0 {
		t.Fatalf("wall=%.2f timedout=%v exit=%d", r.WallSec, r.TimedOut, r.ExitCode)
	}
	// One that really runs out of time is that, whatever it leaves behind.
	r = helper(t, Options{Timeout: time.Second}, "JM_METER_HELPER=1", "JM_METER_CHILD=9s", "JM_METER_SLEEP=1")
	if !r.TimedOut || r.LeftChildren || r.WallSec > 3 {
		t.Fatalf("wall=%.2f timedout=%v left=%v", r.WallSec, r.TimedOut, r.LeftChildren)
	}
}

func TestMissingCommand(t *testing.T) {
	_, err := Run([]string{"jm-no-such-command-xyz"}, Options{LogPath: filepath.Join(t.TempDir(), "l.log")})
	if err == nil {
		t.Fatal("expected start error")
	}
}

func TestDiagnose(t *testing.T) {
	cases := []struct {
		r    Result
		want string
	}{
		{Result{WallSec: 0.2}, "too short"},
		{Result{WallSec: 10, CPUPerWall: 1.9}, "compute-bound"},
		{Result{WallSec: 10, CPUPerWall: 0.1}, "mostly idle"},
		{Result{WallSec: 10, CPUPerWall: 1.0}, "mixed"},
	}
	for _, c := range cases {
		d := Diagnose(c.r, 2, 8)
		if !strings.Contains(strings.Join(d, " "), c.want) {
			t.Errorf("%+v: %v, want %q", c.r, d, c.want)
		}
	}
}

func TestTailBoundsHugeLine(t *testing.T) {
	tl := newTail(2)
	tl.write([]byte(strings.Repeat("x", 100000) + "\nok\n"))
	got := tl.lines()
	if len(got) != 2 || len(got[0]) != maxLineBytes || got[1] != "ok" {
		t.Fatalf("got %d lines, first len %d", len(got), len(got[0]))
	}
}
