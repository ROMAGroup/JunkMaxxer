package daemon

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"junkmaxxer/internal/control"
)

// The service has no port or socket: it is steered by files in its own folder. A stop request
// counts only when it names the running instance.
func TestAStopRequestForAnotherInstanceIsIgnored(t *testing.T) {
	w := newWorld(t)
	if err := os.MkdirAll(Dir(w.home), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(stopPath(w.home), []byte("left-over-from-before\n"), 0o600)
	w.onTick[2] = func() { os.WriteFile(stopPath(w.home), []byte("not-this-instance\n"), 0o600) }
	w.onTick[4] = func() { os.WriteFile(stopPath(w.home), nil, 0o600) }
	w.run(8)
	if w.ticks != 8 || strings.Contains(w.log.String(), "stop requested") {
		t.Fatalf("stopped after %d ticks by a request that was not for it:\n%s", w.ticks, w.log.String())
	}
}

func TestAnInstanceThatLostItsPlaceExitsAndLeavesTheOtherAlone(t *testing.T) {
	w := newWorld(t)
	other := Status{PID: 1, Token: "other", Heartbeat: w.now, State: "idle"}
	w.onTick[3] = func() {
		if err := writeStatus(w.home, other); err != nil {
			t.Error(err)
		}
	}
	w.run(20)
	if s, _ := ReadStatus(w.home); w.ticks != 3 || s.Token != "other" || s.State != "idle" {
		t.Fatalf("ran %d ticks, status %+v", w.ticks, s)
	}
}

func TestACycleByHandNeedsTheMasterSwitch(t *testing.T) {
	w := newWorld(t)
	c := control.Default()
	c.Agent.Enabled, c.AutoApply = true, true // everything on but the master switch
	if _, err := Cycle(context.Background(), w.home, c, w.deps(), false); err == nil {
		t.Fatal("a cycle ran while JunkMaxxer is off")
	}
	if ents, _ := os.ReadDir(w.home); len(ents) != 0 {
		t.Fatalf("it wrote %v", ents)
	}
}

func TestServiceFilesArePrivateAndTheLogIsBounded(t *testing.T) {
	w := newWorld(t)
	w.run(2)
	l := Log{Home: w.home}
	if _, err := l.Write(bytes.Repeat([]byte("x"), logCap+1)); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write([]byte("next\n")); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(LogPath(w.home)); err != nil || st.Size() != 5 {
		t.Fatalf("a log past its cap must be set aside: %v, %v", st, err)
	}
	probe := filepath.Join(t.TempDir(), "probe")
	os.WriteFile(probe, nil, 0o600)
	if st, _ := os.Stat(probe); st.Mode().Perm() != 0o600 {
		t.Skip("this system does not keep permission bits")
	}
	for p, want := range map[string]os.FileMode{Dir(w.home): 0o700, statusPath(w.home): 0o600, LogPath(w.home): 0o600} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: %v, want mode %v: other accounts must not steer or read the service", filepath.Base(p), st.Mode().Perm(), want)
		}
	}
}
