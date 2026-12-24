package main

import (
	"encoding/json"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/daemon"
	"junkmaxxer/internal/deploy"
)

func TestParseMixed(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	n := fs.Float64("ram-gb", 0, "")
	rest, err := parseMixed(fs, []string{"a", "-ram-gb", "4", "b"})
	if err != nil || *n != 4 || strings.Join(rest, " ") != "a b" {
		t.Fatal(rest, *n, err)
	}
	if _, err := parseMixed(fs, []string{"a", "-nope"}); err == nil {
		t.Error("unknown flag accepted")
	}
}

func TestAskRAM(t *testing.T) {
	for in, want := range map[string]float64{"4\n": 4, "0,5\n": 0.5, " 8 gb\r\n": 8, "\n": 0, "": 0, "lots\n16\n": 16, "-1\n0\nNaN\n": 0, "x": 0, "2": 2} {
		if got := askRAM(strings.NewReader(in), io.Discard, true); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
	if askRAM(strings.NewReader("4\n"), io.Discard, false) != 0 {
		t.Error("asked where nobody can answer")
	}
}

func TestJoinSaysWhatIsWrongBeforeItTouchesAnything(t *testing.T) {
	home := filepath.Join(t.TempDir(), "h")
	t.Setenv("JM_HOME", home)
	for _, c := range []struct{ args, want string }{
		{"", "usage"}, {"127.0.0.1", "pairing code is missing"}, {"127.0.0.1 nope", "code"}, {"a b c", "usage"},
		{"-self -kit x", "usage"}, {"-kit " + t.TempDir(), "kit.json"},
	} {
		if err := cmdJoin(strings.Fields(c.args)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("join %s: %v", c.args, err)
		}
	}
	for _, args := range []string{"extra", "-addr nonsense", "-addr 127.0.0.1:0", "kit", "ssh", "-ram-gb -1", "kit -dir /nowhere/at/all"} {
		if err := cmdDeploy(strings.Fields(args)); err == nil {
			t.Errorf("deploy %s: accepted", args)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "bin")); err == nil {
		t.Error("something was installed")
	}
}

// A device without a sign-in launcher (no Startup folder, systemd or launchd) must still be able
// to get rid of JunkMaxxer.
func TestRemoveWhereNoServiceCanBeInstalled(t *testing.T) {
	home := t.TempDir()
	for _, k := range []string{"JM_HOME", "APPDATA", "HOME", "USERPROFILE", "XDG_CONFIG_HOME"} {
		t.Setenv(k, home)
	}
	t.Setenv("PATH", home)
	in := &deploy.Installer{Home: home}
	for _, apply := range []bool{false, true} {
		if err := os.MkdirAll(filepath.Dir(in.Cur()), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(in.Cur(), []byte("x"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := joinRemove(home, in, apply); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(in.Cur()); (err == nil) == apply {
			t.Errorf("apply %v: %v", apply, err)
		}
	}
}

// The service runs its own copy of jm, so an update has to reach that copy as well.
func TestDaemonUpdate(t *testing.T) {
	home := filepath.Join(t.TempDir(), "h")
	t.Setenv("JM_HOME", home)
	bin, err := serviceBinary(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmdDaemon([]string{"update"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bin); err == nil {
		t.Fatal("a service appeared where none was installed")
	}
	if err := os.MkdirAll(filepath.Dir(bin), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("the old one"), 0o700); err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	for range [2]int{} { // the second time there is nothing left to do
		if err := cmdDaemon([]string{"update"}); err != nil {
			t.Fatal(err)
		}
		if deploy.FileSHA256(bin) != deploy.FileSHA256(exe) {
			t.Fatal("the service still is the old one")
		}
	}
	if _, err := os.Stat(bin + ".new"); err == nil {
		t.Error("left a temporary file")
	}
}

// A service in the middle of a long measurement answers no request. The update gives up, and must
// not leave the request behind: it would end the service later, with nobody to start it again.
func TestAnUpdateGivesUpOnABusyService(t *testing.T) {
	home := filepath.Join(t.TempDir(), "h")
	t.Setenv("JM_HOME", home)
	busy, stop := busyWait, stopWait
	busyWait, stopWait = 300*time.Millisecond, 300*time.Millisecond
	defer func() { busyWait, stopWait = busy, stop }()
	bin, err := serviceBinary(home)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := json.Marshal(daemon.Status{PID: 1, Token: "busy", State: "watching", Heartbeat: time.Now().UTC()})
	for name, b := range map[string][]byte{bin: []byte("the old one"), filepath.Join(daemon.Dir(home), "status.json"): s} {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, b, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := updateService(home); err == nil || !strings.Contains(err.Error(), "still busy") {
		t.Errorf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(daemon.Dir(home), "stop")); err == nil {
		t.Error("the request to stop was left behind")
	}
	if b, _ := os.ReadFile(bin); string(b) != "the old one" {
		t.Error("the binary of a running service was replaced")
	}
	if _, alive := daemon.Running(home, time.Now()); !alive {
		t.Error("the service counts as stopped")
	}
}
