// Package leftover is for tests of a command that leaves a child running. Such a child runs the
// test's own binary, and Windows does not let go test delete a program that runs: every test passes
// and the run fails. So the test that needed the child ends it, and waits until it is gone.
//
// Only tests import this package.
package leftover

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// env names the folder through which the test and the child find each other.
const env = "LEFTOVER_TEST_DIR"

// Setting is for the environment of the command. The children that it reports with Started, and
// that wait with Stay, are ended when t is over.
func Setting(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() { end(t, dir) }) // before the folder goes
	return env + "=" + dir
}

// Started is called by the command for a child that it leaves behind.
func Started(child *os.Process) {
	if err := os.WriteFile(filepath.Join(os.Getenv(env), strconv.Itoa(child.Pid)+".pid"), nil, 0o600); err != nil {
		panic(err)
	}
}

// Stay is called by the child: it returns at the given moment, or once the test is over.
func Stay(until time.Time) {
	dir := os.Getenv(env)
	for time.Now().Before(until) && there(dir) && !there(filepath.Join(dir, "stop")) {
		time.Sleep(20 * time.Millisecond)
	}
}

func there(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func end(t *testing.T, dir string) {
	var children []*os.Process // found before they are told, while the numbers are still theirs
	names, _ := filepath.Glob(filepath.Join(dir, "*.pid"))
	for _, name := range names {
		if pid, err := strconv.Atoi(filepath.Base(name[:len(name)-len(".pid")])); err == nil {
			if p, err := os.FindProcess(pid); err == nil { // on Windows an error means that it has ended
				children = append(children, p)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600); err != nil {
		t.Error(err)
	}
	gone := make(chan struct{})
	go func() {
		for _, p := range children {
			p.Wait() // on Unix this only says that it is not our child, and there it does not matter
		}
		close(gone)
	}()
	select {
	case <-gone:
	case <-time.After(time.Minute):
		t.Error("a child that the command left behind is still there a minute after it was told to stop")
	}
}
