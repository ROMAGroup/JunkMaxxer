package control

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A control file that is there but cannot be read must not read as "never configured".
func TestUnreadableControlFileIsAnError(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(Path(home), 0o700); err != nil { // a folder: exists, and is no file to read
		t.Fatal(err)
	}
	if c, err := Load(home); err == nil {
		t.Fatalf("%+v", c)
	}
}

func TestLimitsHoldForAHandEditedFile(t *testing.T) {
	home := t.TempDir()
	for _, tc := range []struct{ timeout, runs, wantTimeout, wantRuns int64 }{
		{99999999, 99999999, 900, 12},
		{-5, -5, 10, 5},
	} {
		body := fmt.Sprintf(`{"agent":{"timeout_sec":%d},"canary":{"argv":["x"],"runs":%d}}`, tc.timeout, tc.runs)
		if err := os.WriteFile(Path(home), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(home)
		if err != nil || c.Agent.TimeoutSec != tc.wantTimeout || int64(c.Canary.Runs) != tc.wantRuns {
			t.Errorf("timeout %d runs %d, want %d and %d (%v)", c.Agent.TimeoutSec, c.Canary.Runs, tc.wantTimeout, tc.wantRuns, err)
		}
	}
}

func TestAThrottleOutOfRangeIsIgnored(t *testing.T) {
	home := t.TempDir()
	c := Default()
	c.Enabled = true
	if err := Save(home, c); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	if err := os.MkdirAll(filepath.Join(home, "daemon"), 0o700); err != nil {
		t.Fatal(err)
	}
	for pct, want := range map[int]bool{0: false, -50: false, 100: false, 5000: false, 50: true} {
		body := fmt.Sprintf(`{"jobs_pct":%d,"until":"2026-12-21T13:00:00Z","why":"x"}`, pct)
		if err := os.WriteFile(filepath.Join(home, "daemon", "throttle.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := ActiveThrottle(home, now); ok != want {
			t.Errorf("a throttle of %d%%: in force %v, want %v", pct, ok, want)
		}
	}
}
