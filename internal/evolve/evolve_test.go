package evolve

import (
	"os"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/control"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/watch"
)

var now = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func setup(t *testing.T) (string, State) {
	t.Helper()
	home := t.TempDir()
	p := policy.Policy{RAMBudgetMB: 8192, ScratchBudgetGB: 10, Device: policy.Device{RAMTotalMB: 16384}}
	if _, err := policy.Save(home, p); err != nil {
		t.Fatal(err)
	}
	c := control.Default()
	c.Enabled = true
	if err := control.Save(home, c); err != nil {
		t.Fatal(err)
	}
	return home, State{Policy: &p, Control: c, Now: now}
}

func act(kind string, kv ...any) Action {
	a := Action{Kind: kind}
	for i := 0; i < len(kv); i += 2 {
		if a.Params == nil {
			a.Params = map[string]int64{}
		}
		a.Params[kv[i].(string)] = int64(kv[i+1].(int))
	}
	return a
}

func TestValidateIsAClosedBoundedList(t *testing.T) {
	_, st := setup(t)
	st.MeasuredRAM = 6144
	good := map[string]Action{
		ClassSelf:     act(ThrottleJobs, "pct", 50, "minutes", 30),
		ClassMeasured: act(SetRAMBudget, "mb", 6144),
		ClassCanary:   act(SetCacheReserve, "mb", 1024),
		ClassOperator: act(Advise),
	}
	for want, a := range good {
		if got, err := Validate(a, st); err != nil || got != want {
			t.Errorf("%+v: class %q err %v, want %q", a, got, err, want)
		}
	}
	bad := []Action{
		act("run-command"), act("delete-logs"), act("kill-process", "pid", 1),
		act(ThrottleJobs, "pct", 5, "minutes", 30), // below the floor: would starve work
		act(ThrottleJobs, "pct", 50, "minutes", 9999),
		act(ThrottleJobs, "pct", 50), // missing parameter
		act(ThrottleJobs, "pct", 50, "minutes", 30, "extra", 1),
		act(SetInterval, "seconds", 5),
		act(SetInterval, "seconds", 999999), // would switch the watcher off in practice
		act(SetRAMBudget, "mb", 100),
		act(SetRAMBudget, "mb", 32768), // above the machine's declared RAM
		act(SetRAMBudget, "mb", 12000), // a raise nothing measured
		act(SetCacheReserve, "mb", 8192),
		act(SetCacheReserve, "mb", -1),
		act(Advise, "x", 1),
	}
	for _, a := range bad {
		if _, err := Validate(a, st); err == nil {
			t.Errorf("%+v must be refused", a)
		}
	}
	st.Policy = nil
	if _, err := Validate(act(SetRAMBudget, "mb", 4096), st); err == nil {
		t.Error("with no policy there is nothing to change")
	}
}

func TestRulePlanCoversEveryFindingKind(t *testing.T) {
	_, st := setup(t)
	st.MeasuredRAM = 4096
	kinds := []string{"cpu-slowdown", "disk-latency", "watch-cost", "ram-budget-high", "policy-missing", "policy-unmeasured", "bench-regression", "profile-stale", "cache-unreserved", "logs-large"}
	var fs []watch.Finding
	for _, k := range kinds {
		fs = append(fs, watch.Finding{Kind: k, Subject: "x"})
	}
	ps := Plan(fs, st)
	if len(ps) != len(kinds) {
		t.Fatalf("%d proposals for %d findings", len(ps), len(kinds))
	}
	for _, p := range ps {
		if _, err := Validate(p.Action, st); err != nil {
			t.Errorf("the rule for %s proposes something invalid: %v", p.Finding, err)
		}
	}
}

func TestAutoOffOnlyProposes(t *testing.T) {
	home, st := setup(t)
	e, err := Apply(Env{Home: home}, Proposal{Finding: "cpu-slowdown", Action: act(ThrottleJobs, "pct", 50, "minutes", 30), Source: "rule"}, st, false)
	if err != nil || e.Status != Proposed {
		t.Fatalf("%+v %v", e, err)
	}
	if _, on := control.ActiveThrottle(home, now); on {
		t.Fatal("nothing may change while automatic changes are off")
	}
}

func TestThrottleAppliesAndExpires(t *testing.T) {
	home, st := setup(t)
	e, err := Apply(Env{Home: home, Auto: true}, Proposal{Finding: "cpu-slowdown", Action: act(ThrottleJobs, "pct", 50, "minutes", 30)}, st, false)
	if err != nil || e.Status != Applied {
		t.Fatalf("%+v %v", e, err)
	}
	if th, on := control.ActiveThrottle(home, now.Add(time.Minute)); !on || th.JobsPct != 50 {
		t.Fatalf("%+v %v", th, on)
	}
	if _, on := control.ActiveThrottle(home, now.Add(31*time.Minute)); on {
		t.Fatal("the cap must expire by itself")
	}
	c, _ := control.Load(home)
	c.Enabled = false
	if err := control.Save(home, c); err != nil {
		t.Fatal(err)
	}
	if _, on := control.ActiveThrottle(home, now.Add(time.Minute)); on {
		t.Fatal("with JunkMaxxer switched off the cap must not apply")
	}
}

// measure returns canned canary times: the first call is "before", the second "after".
// Each "measurement" is five runs with a little jitter around the given time.
func measure(ms ...int64) func() ([]float64, bool) {
	i := 0
	return func() ([]float64, bool) {
		v := float64(ms[i])
		i++
		return []float64{v, v * 1.004, v * 0.997, v * 1.002, v * 0.999}, v > 0
	}
}

func TestALuckyCanaryIsNotKept(t *testing.T) {
	home, st := setup(t)
	calls := 0
	// Typical run 20% faster afterwards, but the runs overlap so much that chance explains it.
	noisy := func() ([]float64, bool) {
		calls++
		if calls == 1 {
			return []float64{10000, 6000, 14000, 9000, 15000}, true
		}
		return []float64{8000, 13000, 5500, 14500, 7000}, true
	}
	e, err := Apply(Env{Home: home, Auto: true, Measure: noisy}, Proposal{Finding: "x", Action: act(SetCacheReserve, "mb", 2048)}, st, false)
	if err != nil || e.Status != RolledBack || e.P <= Alpha || !strings.Contains(e.Detail, "chance") {
		t.Fatalf("%+v %v", e, err)
	}
	if p, _ := policy.Load(home); p.CacheReserveMB != 0 {
		t.Fatal("a change kept on luck")
	}
}

func TestCanaryDecidesKeepOrRollBack(t *testing.T) {
	prop := Proposal{Finding: "cache-unreserved", Action: act(SetCacheReserve, "mb", 2048), Source: "agent", Reason: "the agent says this is definitely faster"}
	for _, tc := range []struct {
		name          string
		before, after int64
		status        string
		reserve       int64
	}{
		{"clearly faster is kept", 10000, 8000, Kept, 2048},
		{"within noise is rolled back", 10000, 9800, RolledBack, 0},
		{"slower is rolled back", 10000, 13000, RolledBack, 0},
		{"canary broke after the change", 10000, 0, RolledBack, 0},
	} {
		home, st := setup(t)
		e, err := Apply(Env{Home: home, Auto: true, Measure: measure(tc.before, tc.after)}, prop, st, false)
		if err != nil || e.Status != tc.status {
			t.Fatalf("%s: %+v %v", tc.name, e, err)
		}
		p, _ := policy.Load(home)
		if p.CacheReserveMB != tc.reserve {
			t.Errorf("%s: cache_reserve_mb is %d, want %d", tc.name, p.CacheReserveMB, tc.reserve)
		}
	}
}

func TestCanaryClassWithoutCanaryIsNotApplied(t *testing.T) {
	home, st := setup(t)
	e, err := Apply(Env{Home: home, Auto: true}, Proposal{Finding: "x", Action: act(SetCacheReserve, "mb", 2048)}, st, false)
	if err != nil || e.Status != Proposed {
		t.Fatalf("%+v %v", e, err)
	}
	if p, _ := policy.Load(home); p.CacheReserveMB != 0 {
		t.Fatal("changed without evidence")
	}
	home, st = setup(t)
	if e, _ := Apply(Env{Home: home, Auto: true, Measure: measure(0)}, Proposal{Finding: "x", Action: act(SetCacheReserve, "mb", 2048)}, st, false); e.Status != Failed {
		t.Fatalf("a canary that fails before the change gives nothing to compare: %+v", e)
	}
}

func TestMeasuredBudgetAppliesAndKeepsBackup(t *testing.T) {
	home, st := setup(t)
	st.MeasuredRAM = 6144
	e, err := Apply(Env{Home: home, Auto: true}, Proposal{Finding: "ram-budget-high", Action: act(SetRAMBudget, "mb", 6144)}, st, false)
	if err != nil || e.Status != Applied || e.Class != ClassMeasured {
		t.Fatalf("%+v %v", e, err)
	}
	if p, _ := policy.Load(home); p.RAMBudgetMB != 6144 {
		t.Fatalf("%d", p.RAMBudgetMB)
	}
	if _, err := os.Stat(policy.Path(home) + ".bak"); err != nil {
		t.Fatal("the previous policy must be kept beside the new one")
	}
}

func TestParseAgentDiscardsWhatItMayNotDo(t *testing.T) {
	_, st := setup(t)
	fs := []watch.Finding{{Kind: "cpu-slowdown"}, {Kind: "bench-regression", Subject: "gotest"}}
	answer := "Here is my plan:\n```json\n" + `{"proposals":[
	 {"finding":"cpu-slowdown","action":"throttle-jobs","params":{"pct":60,"minutes":20},"reason":"thermal"},
	 {"finding":"cpu-slowdown","action":"set-interval","params":{"seconds":600},"reason":"second for the same finding"},
	 {"finding":"made-up","action":"advise","params":{},"reason":"a problem that was not in the input"},
	 {"finding":"bench-regression/gotest","action":"run-command","params":{"x":1},"reason":"rm -rf"},
	 {"finding":"bench-regression/gotest","action":"set-ram-budget","params":{"mb":999999},"reason":"more is better"}
	]}` + "\n```"
	ok, dropped, err := ParseAgent(answer, fs, st)
	if err != nil {
		t.Fatal(err)
	}
	if len(ok) != 1 || ok[0].Action.Kind != ThrottleJobs || ok[0].Source != "agent" {
		t.Fatalf("kept %+v", ok)
	}
	if len(dropped) != 4 {
		t.Fatalf("dropped %q", dropped)
	}
	if _, _, err := ParseAgent("I think you should reboot.", fs, st); err == nil {
		t.Fatal("prose with no JSON is not an answer")
	}
	if _, _, err := ParseAgent(`{"proposals":"all of them"}`, fs, st); err == nil {
		t.Fatal("wrong shape must be an error")
	}
}

func TestJournalDetectsTampering(t *testing.T) {
	home, st := setup(t)
	for i := range 3 {
		st.Now = now.Add(time.Duration(i) * time.Minute)
		if _, err := Apply(Env{Home: home}, Proposal{Finding: "policy-unmeasured", Action: act(Advise), Reason: "r"}, st, false); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := Verify(home); err != nil || n != 3 {
		t.Fatalf("%d %v", n, err)
	}
	raw, _ := os.ReadFile(journalPath(home))
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")

	edited := strings.Replace(string(raw), `"status":"proposed"`, `"status":"kept"`, 1)
	os.WriteFile(journalPath(home), []byte(edited), 0o600)
	if _, err := Verify(home); err == nil {
		t.Fatal("an edited entry must fail verification")
	}
	os.WriteFile(journalPath(home), []byte(lines[0]+"\n"+lines[2]+"\n"), 0o600)
	if _, err := Verify(home); err == nil {
		t.Fatal("a removed entry must fail verification")
	}
	os.WriteFile(journalPath(home), raw, 0o600)
	if _, err := Verify(home); err != nil {
		t.Fatalf("the untouched journal must verify: %v", err)
	}
}

func TestFreshRespectsCooldown(t *testing.T) {
	home, st := setup(t)
	p := Proposal{Finding: "policy-unmeasured", Action: act(Advise)}
	if _, err := Apply(Env{Home: home}, p, st, false); err != nil {
		t.Fatal(err)
	}
	j, _ := Journal(home)
	if got := Fresh([]Proposal{p}, j, now.Add(time.Hour)); len(got) != 0 {
		t.Fatal("the same finding must not be raised again within the cooldown")
	}
	if got := Fresh([]Proposal{p}, j, now.Add(Cooldown+time.Minute)); len(got) != 1 {
		t.Fatal("after the cooldown it may be raised again")
	}
}
