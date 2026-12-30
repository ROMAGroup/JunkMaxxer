package leftover

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// The test binary doubles as the command and as the child that it leaves behind.
func TestMain(m *testing.M) {
	switch os.Getenv("LEFTOVER_TEST_ROLE") {
	case "child": // told to stop, it still needs a moment
		Stay(time.Now().Add(time.Minute))
		time.Sleep(2 * time.Second)
		os.Exit(0)
	case "command":
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "LEFTOVER_TEST_ROLE=child")
		if err := child.Start(); err != nil {
			panic(err)
		}
		Started(child.Process)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// The child's program can be deleted once the test that needed the child is over. Only Windows
// refuses that while it runs, so elsewhere this shows only that the helper runs.
func TestTheChildIsGoneWithItsTest(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), "copy.exe")
	if err := os.WriteFile(exe, b, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMP", filepath.Join(t.TempDir(), "[x]")) // a folder whose name is also a pattern
	t.Setenv("TMPDIR", os.Getenv("TMP"))
	t.Setenv("GOTMPDIR", os.Getenv("TMP"))
	if err := os.Mkdir(os.Getenv("TMP"), 0o700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	t.Run("leaves a child", func(t *testing.T) {
		cmd := exec.Command(exe)
		cmd.Env = append(os.Environ(), "LEFTOVER_TEST_ROLE=command", Setting(t))
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
	})
	over := time.Now()
	for err = os.Remove(exe); err != nil && time.Since(over) < time.Second; err = os.Remove(exe) {
		time.Sleep(50 * time.Millisecond) // a virus scanner may hold a new program for a moment
	}
	if err != nil {
		t.Fatalf("the child was not waited for: %v", err)
	}
	if took := time.Since(start); took > 40*time.Second {
		t.Fatalf("the child was not told to stop: it took %v", took)
	}
}
