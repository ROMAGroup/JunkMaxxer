package judge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/sandbox"
	"junkmaxxer/internal/sandbox/sandboxtest"
)

// On the stand-in engine (commands really run on this machine): a lab's runs in container mode
// start one container per folder, go through exec after that, and remove the containers at the
// end. Isolation and the timing correction are proved against a real engine in CI.
func TestLabSessionsStartOncePerFolderAndCleanUp(t *testing.T) {
	engine, log := sandboxtest.FakeEngine(t)
	home := filepath.Join(t.TempDir(), "the-judges-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	base, variant := t.TempDir(), t.TempDir()
	sb := sandbox.Sandbox{Home: home, LookPath: func(string) (string, error) { return engine, nil },
		Config: sandbox.Config{Mode: sandbox.ModeContainer, Image: "img"}}
	run, done := LabSessions(sb)
	for range 3 {
		for _, dir := range []string{base, variant} {
			s, err := run([]string{"go", "version"}, dir, []string{"GOFLAGS=-p=1", "JM_SEED=1"}, time.Minute)
			if err != nil || s.ExitCode != 0 || s.OutputSHA == "" || s.WallSec <= 0 {
				t.Fatalf("%+v, %v", s, err)
			}
		}
	}
	done()
	starts, execs, removes := 0, 0, 0
	for _, c := range sandboxtest.Calls(t, log) {
		line := strings.Join(c, " ")
		switch {
		case c[0] == "run":
			starts++
			if !strings.Contains(line, " -d ") || !strings.Contains(line, "--network none") || strings.Contains(line, "the-judges-home") {
				t.Errorf("a session must start detached, without network, and never see the home: %s", line)
			}
		case c[0] == "exec" && strings.HasSuffix(line, "go version"):
			execs++
			if !strings.Contains(line, "-e GOFLAGS=-p=1") || strings.Contains(line, "JM_SEED") {
				t.Errorf("settings must arrive and JM_ names must not: %s", line)
			}
		case c[0] == "rm":
			removes++
		}
	}
	if starts != 2 || execs != 6 || removes != 2 {
		t.Fatalf("want 2 container starts, 6 runs by exec and 2 removals; got %d, %d, %d", starts, execs, removes)
	}
	// After done, the next run starts afresh instead of using a container that is gone.
	if s, err := run([]string{"go", "version"}, base, nil, time.Minute); err != nil || s.ExitCode != 0 {
		t.Fatalf("%+v, %v", s, err)
	}
	done()
}

func TestLabSessionsRefuseTheHome(t *testing.T) {
	engine, _ := sandboxtest.FakeEngine(t)
	home := t.TempDir()
	sb := sandbox.Sandbox{Home: home, LookPath: func(string) (string, error) { return engine, nil },
		Config: sandbox.Config{Mode: sandbox.ModeContainer, Image: "img"}}
	run, done := LabSessions(sb)
	defer done()
	if _, err := run([]string{"go", "version"}, home, nil, time.Minute); err == nil || !strings.Contains(err.Error(), "JM_HOME") {
		t.Fatalf("a session must never mount the judge's home: %v", err)
	}
}

// TestContainerLabSessions needs a real engine (see realEngine): one container serves many runs,
// the cost of exec is taken out of the timings, and a run that will not end takes its container
// with it without breaking the runs after it.
func TestContainerLabSessions(t *testing.T) {
	sb := realEngine(t, "JM_TEST_CONTAINER_IMAGE")
	dir := t.TempDir()
	write(t, dir, "in.txt", "from the host\n")
	run, done := LabSessions(sb)
	defer done()
	s, err := run([]string{"sh", "-c", "cat in.txt && echo $SETTING > out.txt"}, dir, []string{"SETTING=arrived"}, 3*time.Minute)
	if err != nil || s.ExitCode != 0 || s.OutputSHA == "" {
		t.Fatalf("%+v, %v", s, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "out.txt")); err != nil || strings.TrimSpace(string(b)) != "arrived" {
		t.Fatalf("the folder is mounted read-write and settings arrive: %q, %v", b, err)
	}
	best := 1e9
	for range 5 {
		s, err := run([]string{"true"}, dir, nil, time.Minute)
		if err != nil || s.ExitCode != 0 {
			t.Fatalf("%+v, %v", s, err)
		}
		best = min(best, s.WallSec)
	}
	t.Logf("`true` in a session after the exec overhead is subtracted: best of five %.3fs", best)
	if best > 0.05 {
		t.Fatalf("a command that does nothing still measures %.3fs: the exec overhead is not being subtracted", best)
	}
	if s, err := run([]string{"sleep", "300"}, dir, nil, 3*time.Second); err != nil || !s.TimedOut {
		t.Fatalf("a timeout must be reported: %+v, %v", s, err)
	}
	if s, err := run([]string{"sh", "-c", "exit 3"}, dir, nil, time.Minute); err != nil || s.ExitCode != 3 {
		t.Fatalf("after a timed-out run the next one must get a fresh container: %+v, %v", s, err)
	}
}
