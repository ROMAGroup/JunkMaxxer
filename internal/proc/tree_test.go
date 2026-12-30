package proc

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/leftover"
)

// beat is the command of the test below: it starts another one like itself, PROC_TEST_BELOW deep,
// and each writes to a file of its own for as long as it lives.
func beat(dir string) {
	below, _ := strconv.Atoi(os.Getenv("PROC_TEST_BELOW"))
	if below > 0 {
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "PROC_TEST_BELOW="+strconv.Itoa(below-1))
		if err := child.Start(); err != nil {
			panic(err)
		}
		leftover.Started(child.Process)
	}
	f, err := os.Create(filepath.Join(dir, strconv.Itoa(below)))
	if err != nil {
		panic(err)
	}
	go func() {
		for {
			f.WriteString(".")
			time.Sleep(10 * time.Millisecond)
		}
	}()
	leftover.Stay(time.Now().Add(5 * time.Minute))
}

// At the deadline the whole tree goes, not only the command: what stays keeps its RAM.
func TestTheDeadlineStopsWhatTheCommandStarted(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for timeout := 2 * time.Second; timeout < 2*time.Minute; timeout *= 2 {
		dir := t.TempDir()
		r, err := Run("", []string{exe}, []string{leftover.Setting(t), "PROC_TEST_BEAT=" + dir, "PROC_TEST_BELOW=2"}, timeout, &bytes.Buffer{}, 1)
		if err != nil || !r.TimedOut || r.ExitCode != -1 {
			t.Fatalf("%+v %v", r, err)
		}
		size := func(below string) int64 {
			st, err := os.Stat(filepath.Join(dir, below))
			if err != nil {
				return 0
			}
			return st.Size()
		}
		if size("0") == 0 {
			t.Logf("within %v the last one had not started, so this says nothing", timeout)
			continue
		}
		time.Sleep(200 * time.Millisecond) // ended, but perhaps not gone yet
		before := []int64{size("2"), size("1"), size("0")}
		time.Sleep(time.Second)
		if after := []int64{size("2"), size("1"), size("0")}; !slices.Equal(before, after) {
			t.Fatalf("still running after the deadline: the command, its child and that one's child wrote %v bytes, a second later %v", before, after)
		}
		return
	}
	t.Fatal("three programs never started before the deadline: this machine is very slow")
}

// A command that ended may have passed its number on. Here the other program has it.
func TestStopTreeLeavesTheNextOwnerOfANumberAlone(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ended := exec.Command(exe)
	ended.Env = append(os.Environ(), "PROC_TEST_HOLD=1ms")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	other := exec.Command(exe)
	other.Env = append(os.Environ(), "PROC_TEST_HOLD=1m")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	go func() { other.Wait(); close(gone) }()
	defer func() { other.Process.Kill(); <-gone }()

	ended.Process.Pid = other.Process.Pid
	if err := StopTree(ended.Process); !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("%v, want %v", err, os.ErrProcessDone)
	}
	select {
	case <-gone:
		t.Fatal("it ended a program that is not the command")
	case <-time.After(500 * time.Millisecond):
	}
}

// How long stopping takes is not the command's time, and a child that survives a timeout is not one
// that a finished command left.
func TestTheTimeOfACommandThatHadToBeStopped(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	far := time.Now().Add(5 * time.Minute).Format(time.RFC3339Nano)
	const stopping = 1500 * time.Millisecond
	for timeout := 2 * time.Second; timeout < 2*time.Minute; timeout *= 2 {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe)
		cmd.Env = append(os.Environ(), leftover.Setting(t), "PROC_TEST_CHILD=1ms", "PROC_TEST_END="+far, "PROC_TEST_CHILD_END="+far)
		var asked time.Time
		cmd.Cancel = func() error { asked = time.Now(); time.Sleep(stopping); return cmd.Process.Kill() }
		var log bytes.Buffer
		start := time.Now()
		r, _ := Time(ctx, cmd, &log)
		all := time.Since(start)
		if !r.TimedOut || r.LeftChildren || r.Wall < timeout/2 || !r.Start.Add(r.Wall).Before(asked.Add(stopping)) {
			t.Fatalf("within %v: %+v, asked to stop at %v, back after %v", timeout, r, asked, all)
		}
		if all > timeout+stopping+leftDelay/2 { // so the child was there, and held the output
			return
		}
		t.Logf("within %v the child had not started, so this says nothing", timeout)
	}
	t.Fatal("two programs never started before the deadline: this machine is very slow")
}

func TestDescendants(t *testing.T) {
	const table = "  PID  PPID\n    1     0\n   10     1\n   20    10\n   21    10\n   30    20\n   31    30\n   40    21\n   50     1\n   60    50\nx y\n 7\n"
	for _, c := range []struct {
		name      string
		table     string
		self, pid int
		want      []int
	}{
		{"parents first", table, 10, 20, []int{30, 31}},
		{"another branch", table, 10, 21, []int{40}},
		{"nothing below", table, 21, 40, nil},
		{"a number that is somebody else's by now", table, 10, 50, nil},
		{"not in the table", table, 10, 99, nil},
		{"no table", "", 10, 20, nil},
		{"a circle", "20 10\n30 20\n20 30\n30 30\n", 10, 20, []int{30}},
		{"never this process or the first one", "20 10\n10 20\n1 20\n0 20\n-5 20\n", 10, 20, nil},
	} {
		if got := descendants(c.table, c.self, c.pid); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// A command that jm runs for somebody goes through Command. These start a tool of their own.
func TestOnlyToolsOfItsOwnAreStartedWithoutCommand(t *testing.T) {
	own := map[string]int{ // how many places there are
		"internal/proc/tree.go":       3, // Command itself, taskkill and ps
		"internal/deploy/install.go":  1, // jm, whose `daemon install` starts the service: that has to stay
		"internal/gate/gate.go":       1, // go env
		"internal/remote/device.go":   1, // one of the system's tools
		"internal/remote/remote.go":   1, // whoami
		"internal/sandbox/sandbox.go": 1, // the container engine's client
		"internal/sandbox/session.go": 1, // the container engine's client
		"internal/term/term.go":       1, // stty or PowerShell
	}
	root := filepath.Join("..", "..")
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			b, err := os.ReadFile(p)
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if n := bytes.Count(b, []byte("exec.CommandContext(")); n != own[rel] {
				t.Errorf("%s has exec.CommandContext in %d places, not %d: it ends only the command at its deadline, so a command that somebody asked for goes through proc.Command", rel, n, own[rel])
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
