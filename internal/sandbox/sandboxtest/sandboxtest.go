// Package sandboxtest gives tests a container engine to run against on machines that have none.
//
// FakeEngine builds the stand-in in ./fakeengine. Read that program's comment before relying on
// it: it runs commands on the host and proves command plumbing only, never isolation.
package sandboxtest

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// FakeEngine builds the stand-in engine and returns its path and the file it logs its
// invocations to. The test is skipped when there is no Go toolchain to build it with.
func FakeEngine(t testing.TB) (engine, log string) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not on PATH")
	}
	dir := t.TempDir()
	// The test binary's own extension is the executable extension of this system.
	engine = filepath.Join(dir, "fakeengine"+filepath.Ext(os.Args[0]))
	out, err := exec.Command("go", "build", "-o", engine, "junkmaxxer/internal/sandbox/sandboxtest/fakeengine").CombinedOutput()
	if err != nil {
		t.Fatalf("build the stand-in engine: %v\n%s", err, out)
	}
	log = filepath.Join(dir, "engine.log")
	t.Setenv("FAKE_ENGINE_LOG", log)
	return engine, log
}

// Calls returns the argument lists the stand-in engine was started with, oldest first.
func Calls(t testing.TB, log string) [][]string {
	t.Helper()
	f, err := os.Open(log)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out [][]string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var a []string
		if err := json.Unmarshal(sc.Bytes(), &a); err != nil {
			t.Fatalf("engine log: %v", err)
		}
		out = append(out, a)
	}
	return out
}
