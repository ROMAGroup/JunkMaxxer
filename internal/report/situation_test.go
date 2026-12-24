package report

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/control"
	"junkmaxxer/internal/daemon"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/share"
	"junkmaxxer/internal/watch"
)

func TestSituationOnAnEmptyHomeSaysWhatIsNotKnown(t *testing.T) {
	home := t.TempDir()
	s := Now(home, time.Now())
	if s.RAM != nil || s.Speed != nil || s.Throttle != "" || len(s.Findings) != 0 || !strings.Contains(s.Service, "switched off") {
		t.Errorf("%+v", s)
	}
	if got := strings.Join(s.Unknown, " "); !strings.Contains(got, "available") || !strings.Contains(got, "policy.json") || !strings.Contains(got, "hwtest") {
		t.Errorf("%q", got)
	}
	if ents, _ := os.ReadDir(home); len(ents) != 0 {
		t.Errorf("looking left %d file(s) behind", len(ents))
	}
}

func TestSituationShowsWhoHoldsTheRAMAndAThrottle(t *testing.T) {
	home, now := t.TempDir(), time.Now()
	if _, err := policy.Save(home, policy.Policy{RAMBudgetMB: 4096, CacheReserveMB: 96, ScratchBudgetGB: 1}); err != nil {
		t.Fatal(err)
	}
	if err := control.Save(home, control.Control{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	user, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := control.SetThrottle(home, control.Throttle{JobsPct: 50, Until: now.Add(20 * time.Minute), Why: "slow, see " + filepath.Join(user, "x")}, now); err != nil {
		t.Fatal(err)
	}
	l, err := share.Acquire(context.Background(), home, share.Ask{What: "go test", Want: 3, Least: 3, PerJobMB: 1000, BudgetMB: 4000})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	s := Now(home, now)
	if s.RAM == nil || s.RAM.BudgetMB != 4000 || s.RAM.HeldMB != 3000 || s.RAM.FreeMB != 1000 || len(s.RAM.Commands) != 1 || s.RAM.Commands[0].What != "go test" {
		t.Errorf("%+v", s.RAM)
	}
	if !strings.Contains(s.Throttle, "50%") || !strings.Contains(s.Throttle, "HOME") {
		t.Errorf("%q", s.Throttle)
	}
	b, _ := json.Marshal(s)
	if strings.Contains(string(b), filepath.Base(user)+`\\`) || strings.Contains(string(b), user) {
		t.Errorf("a private path is shown: %s", b)
	}
}

func TestSituationFindingsSpeedAndMeasurements(t *testing.T) {
	home, now := t.TempDir(), time.Now().UTC()
	put := func(name string, v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(home, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	status := daemon.Status{PID: 1, Token: "t", State: "watching", Started: now, Heartbeat: now,
		Findings: []watch.Finding{{Kind: "logs-large", Severity: "info", Summary: "logs in " + watch.LogDir() + " and " + filepath.Join(home, "x")}}}
	put("daemon/status.json", status)
	put("hwtest/20261201-000000-a/report.json", map[string]any{"cpus": 4, "finished": now,
		"phases": []any{map[string]any{"name": "memory", "status": "ok", "data": map[string]any{"random_access_ns": 95.5}}}})
	var hist []watch.Sample
	for i, mbs := range []float64{300, 300, 300, 100} { // slow only at the end
		var err error
		if hist, err = watch.Record(home, hist, watch.Sample{Time: now.Add(time.Duration(i-5) * time.Minute), CPUMBs: mbs, FsyncMs: 1}); err != nil {
			t.Fatal(err)
		}
	}
	set := func(on bool) Situation {
		t.Helper()
		if err := control.Save(home, control.Control{Enabled: on}); err != nil {
			t.Fatal(err)
		}
		return Now(home, now)
	}
	s := set(true)
	if s.Service != "watching" || len(s.Findings) != 1 || s.Findings[0].Summary != "logs in LOGS and JM_HOME"+string(filepath.Separator)+"x" {
		t.Errorf("%q %+v", s.Service, s.Findings)
	}
	if s.Speed == nil || s.Speed.HashMBs != 100 || s.Speed.UsualMBs != 300 || s.Speed.AgeMin != 2 {
		t.Errorf("%+v", s.Speed)
	}
	if got := strings.Join(s.Measured, "; "); !strings.Contains(got, "95.5 ns") {
		t.Errorf("%q", got)
	}
	// Findings nobody has looked at since are not this moment's.
	if s = set(false); len(s.Findings) != 0 || !strings.Contains(s.Service, "switched off") {
		t.Errorf("switched off: %q %+v", s.Service, s.Findings)
	}
	status.Heartbeat = now.Add(-time.Hour)
	put("daemon/status.json", status)
	if s = set(true); len(s.Findings) != 0 || !strings.Contains(s.Service, "not running") {
		t.Errorf("stopped: %q %+v", s.Service, s.Findings)
	}
}
