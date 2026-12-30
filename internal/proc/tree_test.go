package proc

import (
	"bytes"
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
	own := map[string]string{
		"internal/proc/tree.go":       "Command itself, taskkill and ps",
		"internal/deploy/install.go":  "jm, whose `daemon install` starts the service: that has to stay",
		"internal/gate/gate.go":       "go env",
		"internal/remote/device.go":   "one of the system's tools",
		"internal/remote/remote.go":   "whoami",
		"internal/sandbox/sandbox.go": "the container engine's client",
		"internal/sandbox/session.go": "the container engine's client",
		"internal/term/term.go":       "stty or PowerShell",
	}
	root := filepath.Join("..", "..")
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			b, err := os.ReadFile(p)
			rel, _ := filepath.Rel(root, p)
			if rel = filepath.ToSlash(rel); own[rel] == "" && bytes.Contains(b, []byte("exec.CommandContext(")) {
				t.Errorf("%s: exec.CommandContext ends only the command at its deadline, use proc.Command", rel)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
