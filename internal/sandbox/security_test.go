package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"junkmaxxer/internal/policy"
)

// Settings that are there but cannot be read must stop the work. Reading them as "mode none" would
// run judged code on the machine the operator meant to keep it off.
func TestUnreadableSettingsAreNotModeNone(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(Path(home), 0o700); err != nil { // a folder: exists, and is no file to read
		t.Fatal(err)
	}
	if c, err := Load(home); err == nil {
		t.Errorf("Load gave %+v", c)
	}
	if s, err := Open(home); err == nil {
		t.Errorf("Open gave %+v", s.Config)
	}
}

// The memory cap comes from the policy. With a policy that cannot be read the cap is unknown, not
// absent, so no container is started.
func TestNoContainerWithoutItsDeclaredCap(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(policy.Path(home), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Save(home, Config{Mode: ModeContainer, Image: "img"}); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(home); err == nil {
		t.Fatalf("opened with memory cap %d MB", s.Config.MemoryMB)
	}
	if err := Save(home, Config{Mode: ModeContainer, Image: "img", MemoryMB: 512}); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(home); err != nil || s.Config.MemoryMB != 512 {
		t.Fatalf("a cap of its own needs no policy: %+v, %v", s.Config, err)
	}
	// No policy at all declares no cap, which is a normal way to start.
	fresh := t.TempDir()
	if err := Save(fresh, Config{Mode: ModeContainer, Image: "img"}); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(fresh); err != nil || s.Config.MemoryMB != 0 {
		t.Fatalf("%+v, %v", s.Config, err)
	}
}

// DOCKER_HOST may put the engine's socket anywhere; a folder that holds it is the engine.
func TestTheSocketNamedByDockerHostIsNeverMounted(t *testing.T) {
	home, work, sockets := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", "")
	spec := Spec{Argv: []string{"true"}, Dir: work, Mounts: []Mount{{Host: work}, {Host: sockets}}}
	t.Setenv("DOCKER_HOST", "")
	if _, err := container(home).Container(spec); err != nil {
		t.Fatalf("control: %v", err)
	}
	t.Setenv("DOCKER_HOST", "unix://"+filepath.ToSlash(filepath.Join(sockets, "engine.sock")))
	if _, err := container(home).Container(spec); err == nil || !strings.Contains(err.Error(), "control socket") {
		t.Fatalf("%v", err)
	}
}

// Commands in a kept-alive session are held to the same rules as one-off ones.
func TestSessionCommandsAreChecked(t *testing.T) {
	work, elsewhere := t.TempDir(), t.TempDir()
	r, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	mount, err := splitHost(r)
	if err != nil {
		t.Fatal(err)
	}
	se := &Session{engine: "docker", name: "jm-x", mounts: []hostPath{mount}}
	if c, err := se.Exec([]string{"true"}, work, []string{"A=1"}); err != nil || strings.Join(c.Argv, " ") != "docker exec -w /jm/m0 -e A=1 jm-x true" {
		t.Fatalf("control: %q, %v", c.Argv, err)
	}
	if c, err := se.Exec([]string{"true"}, elsewhere, nil); err == nil {
		t.Errorf("a folder that is not mounted was accepted: %q", c.Argv)
	}
	// A bare name would make the engine copy the host's value in; a name with a dash reads as an option.
	for _, kv := range []string{"PATH", "=x", "--privileged=true", "A B=1"} {
		if c, err := se.Exec([]string{"true"}, work, []string{kv}); err == nil {
			t.Errorf("setting %q was accepted: %q", kv, c.Argv)
		}
	}
}
