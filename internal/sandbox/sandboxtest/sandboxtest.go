// Package sandboxtest gives tests a container engine to run against on machines that have none.
//
// FakeEngine builds the stand-in in ./fakeengine. Read that program's comment before relying on
// it: it runs commands on the host and proves command plumbing only, never isolation.
package sandboxtest

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

var (
	built      sync.Once
	enginePath string
	buildErr   error
)

// FakeEngine builds the stand-in engine and returns its path and the file it logs its
// invocations to. The test is skipped when there is no Go toolchain to build it with.
func FakeEngine(t testing.TB) (engine, log string) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not on PATH")
	}
	// Built once per test binary, not once per test: the build is seconds, and a package with a
	// dozen tests on the stand-in was spending most of its time compiling the same program.
	built.Do(func() {
		// One copy per version of the stand-in's source, kept in the OS temp folder and reused
		// by later test runs, so runs neither rebuild it nor pile up copies.
		_, self, _, _ := runtime.Caller(0)
		src, err := os.ReadFile(filepath.Join(filepath.Dir(self), "fakeengine", "main.go"))
		if err != nil {
			buildErr = err
			return
		}
		sum := sha256.Sum256(src)
		dir := filepath.Join(os.TempDir(), "jm-fakeengine-"+hex.EncodeToString(sum[:6]))
		// The test binary's own extension is the executable extension of this system.
		enginePath = filepath.Join(dir, "fakeengine"+filepath.Ext(os.Args[0]))
		if _, err := os.Stat(enginePath); err == nil {
			return
		}
		if buildErr = os.MkdirAll(dir, 0o755); buildErr != nil {
			return
		}
		// Built beside its final name and renamed, so a test binary running at the same time
		// never starts a half-written program.
		tmp := filepath.Join(dir, fmt.Sprintf("build-%d%s", os.Getpid(), filepath.Ext(os.Args[0])))
		if out, err := exec.Command("go", "build", "-o", tmp, "junkmaxxer/internal/sandbox/sandboxtest/fakeengine").CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("%v\n%s", err, out)
			return
		}
		if err := os.Rename(tmp, enginePath); err != nil {
			os.Remove(tmp)
			if _, serr := os.Stat(enginePath); serr != nil { // not there: the rename really failed
				buildErr = err
			}
		}
	})
	if buildErr != nil {
		t.Fatalf("build the stand-in engine: %v", buildErr)
	}
	engine = enginePath
	dir := t.TempDir()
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
