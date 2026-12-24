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
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/share"
)

func TestSituationOnAnEmptyHomeSaysWhatIsNotKnown(t *testing.T) {
	home := t.TempDir()
	s := Now(home, time.Now())
	if s.RAM != nil || s.Speed != nil || s.Throttle != "" || len(s.Findings) != 0 || !strings.Contains(s.Service, "not running") {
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
