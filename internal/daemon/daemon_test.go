package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/agent"
	"junkmaxxer/internal/control"
	"junkmaxxer/internal/evolve"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/share"
	"junkmaxxer/internal/watch"
)

// world is a fake machine: a clock that only moves when the service sleeps, a scripted sample,
// and an agent that counts its calls.
type world struct {
	t        *testing.T
	home     string
	now      time.Time
	ticks    int
	onTick   map[int]func()
	stopAt   int
	cancel   context.CancelFunc
	cpu      float64
	agent    *fakeAgent
	agentErr error
	log      bytes.Buffer
}

type fakeAgent struct {
	answer string
	calls  int
	prompt string
}

func (f *fakeAgent) Ask(_ context.Context, _, prompt string) (string, error) {
	f.calls++
	f.prompt = prompt
	return f.answer, nil
}
func (f *fakeAgent) Describe() string { return "fake" }

func newWorld(t *testing.T) *world {
	return &world{t: t, home: t.TempDir(), now: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC), onTick: map[int]func(){}, cpu: 300, agent: &fakeAgent{answer: `{"proposals":[]}`}}
}

func (w *world) deps() Deps {
	return Deps{
		Now: func() time.Time { return w.now },
		Sleep: func(_ context.Context, d time.Duration) {
			w.now = w.now.Add(d)
			w.ticks++
			if f := w.onTick[w.ticks]; f != nil {
				f()
			}
			if w.ticks >= w.stopAt {
				w.cancel()
			}
		},
		Measure: func(string) (watch.Sample, error) {
			return watch.Sample{Time: w.now, CPUMBs: w.cpu, FsyncMs: 0.5, CostMs: 150}, nil
		},
		NewAgent: func(control.Agent) (agent.Client, error) { return w.agent, w.agentErr },
		Canary:   func(string, control.Canary) func() ([]float64, bool) { return nil },
		Log:      &w.log,
	}
}

func (w *world) run(ticks int) {
	w.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel, w.stopAt, w.ticks = cancel, ticks, 0
	if err := Run(ctx, w.home, w.deps()); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) set(f func(*control.Control)) {
	w.t.Helper()
	c, err := control.Load(w.home)
	if err != nil {
		w.t.Fatal(err)
	}
	f(&c)
	if err := control.Save(w.home, c); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) policy() {
	if _, err := policy.Save(w.home, policy.Policy{RAMBudgetMB: 8192, ScratchBudgetGB: 10, CacheReserveMB: 1}); err != nil {
		w.t.Fatal(err)
	}
}

func TestSwitchedOffItIdlesAndMeasuresNothing(t *testing.T) {
	w := newWorld(t)
	w.run(50)
	s, _ := ReadStatus(w.home)
	if s.Cycles != 0 || s.State != "stopped" || s.Enabled {
		t.Fatalf("%+v", s)
	}
	if h, _ := watch.History(w.home); len(h) != 0 {
		t.Fatal("a switched-off service must not sample the machine")
	}
	if w.agent.calls != 0 {
		t.Fatal("a switched-off service must not call the agent")
	}
}

func TestSwitchTakesEffectWithoutRestart(t *testing.T) {
	w := newWorld(t)
	w.policy()
	w.onTick[3] = func() { w.set(func(c *control.Control) { c.Enabled = true; c.IntervalSec = 60 }) }
	w.onTick[40] = func() { w.set(func(c *control.Control) { c.Enabled = false }) }
	w.run(80) // 400 s: on from tick 3 to tick 40 (185 s) at a 60 s interval
	s, _ := ReadStatus(w.home)
	if s.Cycles < 3 || s.Cycles > 5 {
		t.Fatalf("cycles = %d, want about 4 (one at switch-on, then every 60 s until switch-off)", s.Cycles)
	}
	if !strings.Contains(w.log.String(), "state watching") || !strings.Contains(w.log.String(), "state idle") {
		t.Fatalf("log:\n%s", w.log.String())
	}
}

func TestOldFindingsDoNotOutliveTheSwitch(t *testing.T) {
	w := newWorld(t) // without a policy there is a finding
	w.set(func(c *control.Control) { c.Enabled = true })
	found := func() int { s, _ := ReadStatus(w.home); return len(s.Findings) }
	w.onTick[2] = func() {
		if found() == 0 {
			t.Error("control: nothing was found")
		}
		w.set(func(c *control.Control) { c.Enabled = false })
	}
	w.onTick[4] = func() {
		if n := found(); n != 0 {
			t.Errorf("%d findings stay open while nothing looks", n)
		}
	}
	w.run(5)
}

func TestAgentIsNeverCalledWhileJunkMaxxerIsOff(t *testing.T) {
	w := newWorld(t)
	w.set(func(c *control.Control) { c.Agent.Enabled = true }) // agent on, master off
	w.run(40)
	if w.agent.calls != 0 {
		t.Fatalf("agent called %d times with the master switch off", w.agent.calls)
	}
	// Master on, agent off: findings are handled by the rules, still no model call.
	w.set(func(c *control.Control) { c.Enabled = true; c.Agent.Enabled = false })
	w.run(5)
	if w.agent.calls != 0 {
		t.Fatalf("agent called %d times with its own switch off", w.agent.calls)
	}
	j, _ := evolve.Journal(w.home)
	if len(j) == 0 || j[0].Proposal.Source != "rule" {
		t.Fatalf("the missing policy should have been raised by the rules: %+v", j)
	}
}

func TestAgentProposesButCannotExceedTheRules(t *testing.T) {
	w := newWorld(t)
	w.set(func(c *control.Control) { c.Enabled, c.Agent.Enabled, c.AutoApply = true, true, true })
	// No policy exists, so "policy-missing" is the finding. The agent answers with one allowed
	// note and one attempt to do something it may not.
	w.agent.answer = `{"proposals":[
	  {"finding":"policy-missing","action":"advise","params":{},"reason":"run jm policy init"},
	  {"finding":"policy-missing","action":"set-ram-budget","params":{"mb":64000},"reason":"just set it high"}]}`
	w.run(3)
	if w.agent.calls != 1 {
		t.Fatalf("agent calls = %d, want exactly 1 (one new finding, then the cooldown)", w.agent.calls)
	}
	j, _ := evolve.Journal(w.home)
	if len(j) != 1 || j[0].Proposal.Source != "agent" || j[0].Status != evolve.Proposed {
		t.Fatalf("%+v", j)
	}
	if _, err := policy.Load(w.home); !errors.Is(err, policy.ErrMissing) {
		t.Fatal("the agent must not have been able to create or change the policy")
	}
	if !strings.Contains(w.log.String(), "discarded agent proposal") {
		t.Fatalf("the refused proposal should be in the log:\n%s", w.log.String())
	}
	// More cycles inside the cooldown: no further model calls.
	w.set(func(c *control.Control) { c.IntervalSec = 60 })
	w.run(60)
	if w.agent.calls != 1 {
		t.Fatalf("agent calls = %d after more cycles; a known finding must not be paid for again", w.agent.calls)
	}
}

func TestAgentFailureFallsBackToRules(t *testing.T) {
	w := newWorld(t)
	w.set(func(c *control.Control) { c.Enabled, c.Agent.Enabled = true, true })
	w.agentErr = errors.New("not signed in")
	w.run(3)
	j, _ := evolve.Journal(w.home)
	if len(j) != 1 || j[0].Proposal.Source != "rule" {
		t.Fatalf("%+v", j)
	}
	if !strings.Contains(w.log.String(), "agent not used this cycle") {
		t.Fatalf("log:\n%s", w.log.String())
	}
}

func TestSlowdownIsThrottledAutomaticallyAndExpires(t *testing.T) {
	w := newWorld(t)
	w.policy()
	w.set(func(c *control.Control) { c.Enabled, c.AutoApply, c.IntervalSec = true, true, 60 })
	w.onTick[12*14] = func() { w.cpu = 100 } // after ~14 healthy samples the machine slows to a third
	w.run(12 * 20)
	th, on := control.ActiveThrottle(w.home, w.now)
	if !on || th.JobsPct != 50 {
		t.Fatalf("after three slow samples in a row jobs should be capped: %+v %v\n%s", th, on, w.log.String())
	}
	if _, still := control.ActiveThrottle(w.home, w.now.Add(31*time.Minute)); still {
		t.Fatal("the cap must lapse by itself")
	}
	if n, err := evolve.Verify(w.home); err != nil || n == 0 {
		t.Fatalf("journal: %d %v", n, err)
	}
}

func TestOnlyOneInstanceAndStopRequest(t *testing.T) {
	w := newWorld(t)
	w.onTick[2] = func() {
		if err := Run(context.Background(), w.home, w.deps()); err == nil || !strings.Contains(err.Error(), "already running") {
			t.Errorf("a second instance must refuse to start, got %v", err)
		}
		if ok, err := RequestStop(w.home, w.now); !ok || err != nil {
			t.Errorf("RequestStop: %v %v", ok, err)
		}
	}
	w.run(1000)
	if w.ticks > 4 {
		t.Fatalf("the service should have stopped on the tick after the request, ran %d ticks", w.ticks)
	}
	if _, alive := Running(w.home, w.now); alive {
		t.Fatal("a stopped service must not count as running")
	}
	if ok, _ := RequestStop(w.home, w.now); ok {
		t.Fatal("nothing is running, so there is nothing to stop")
	}
}

func TestDeadInstanceIsReplacedAfterTheLease(t *testing.T) {
	w := newWorld(t)
	if err := writeStatus(w.home, Status{PID: 1, Token: "dead", State: "watching", Heartbeat: w.now.Add(-10 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if _, alive := Running(w.home, w.now); alive {
		t.Fatal("a ten-minute-old heartbeat is not a live service")
	}
	w.run(2) // starts despite the leftover status
	if s, _ := ReadStatus(w.home); s.Token == "dead" {
		t.Fatal("the new instance should own the status file")
	}
}

func TestDamagedControlFileMeansOff(t *testing.T) {
	w := newWorld(t)
	w.set(func(c *control.Control) { c.Enabled = true })
	w.onTick[2] = func() {
		b := []byte(`{"enabled": true, "interval_sec": `)
		if err := writeRaw(control.Path(w.home), b); err != nil {
			t.Error(err)
		}
	}
	w.run(100)
	s, _ := ReadStatus(w.home)
	if s.Cycles != 1 {
		t.Fatalf("cycles = %d: after the file was damaged no further cycle may run", s.Cycles)
	}
}

// The canary measures nothing beside other work, and waiting for room does not hold up a stop.
func TestTheCanaryWaitsForRoomButNotForEver(t *testing.T) {
	t.Setenv(share.EnvVar, "")
	w := newWorld(t)
	w.policy()
	holder, err := share.Acquire(context.Background(), w.home, share.Ask{What: "t", Want: 1, PerJobMB: 8191, BudgetMB: 8191})
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	was := canaryWait
	defer func() { canaryWait = was }()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := control.Canary{Argv: []string{exe, "-test.run=^$"}, Runs: 1}
	canaryWait = 50 * time.Millisecond
	if _, ok := canary(w.home, c)(); ok {
		t.Error("it measured beside other work")
	}
	canaryWait = time.Hour
	if err := os.MkdirAll(Dir(w.home), 0o700); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { defer close(ended); canary(w.home, c)() }()
	if err := os.WriteFile(stopPath(w.home), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Fatal("a stop request does not end the wait")
	}
	WithdrawStop(w.home)
	if _, err := os.Stat(stopPath(w.home)); err == nil {
		t.Error("the request is still there")
	}
	holder.Release()
	if ms, ok := canary(w.home, c)(); !ok || len(ms) != 1 {
		t.Errorf("with room it measures: %v %v", ms, ok)
	}
}

func TestTheServiceLeavesCallsForThePerson(t *testing.T) {
	w := newWorld(t)
	w.set(func(c *control.Control) {
		c.Enabled, c.Agent.Enabled, c.Agent.MaxCallsPerDay, c.IntervalSec = true, true, 4, 3600
	})
	c, _ := control.Load(w.home)
	for range 5 { // a finding that never goes away, each time its cooldown has passed
		if _, err := Cycle(context.Background(), w.home, c, w.deps(), false); err != nil {
			t.Fatal(err)
		}
		w.now = w.now.Add(evolve.Cooldown + time.Minute)
	}
	if w.agent.calls != 2 {
		t.Fatalf("the service made %d of 4 calls, want 2", w.agent.calls)
	}
	if _, err := agent.Ask(context.Background(), w.home, c.Agent, w.agent, "advise", "", ""); err != nil {
		t.Fatalf("no call is left for a command: %v", err)
	}
}

func TestTheAgentIsToldWhatWasTriedAndNotWhoseMachineItIs(t *testing.T) {
	w := newWorld(t)
	if _, err := policy.Save(w.home, policy.Policy{Purpose: "PRIVATE-PURPOSE", RAMBudgetMB: 8192, ScratchBudgetGB: 10,
		Protect: []string{t.TempDir()}, Device: policy.Device{Name: "PRIVATE-NAME", RAMTotalMB: 16000}}); err != nil {
		t.Fatal(err)
	}
	w.set(func(c *control.Control) { c.Enabled = true })
	if err := control.SetThrottle(w.home, control.Throttle{JobsPct: 50, Until: w.now.Add(time.Hour), Why: "THROTTLED"}, w.now); err != nil {
		t.Fatal(err)
	}
	st := evolve.State{Control: control.Default(), Now: w.now}
	p, err := policy.Load(w.home)
	if err != nil {
		t.Fatal(err)
	}
	st.Policy = &p
	journal := []evolve.Entry{
		{Time: w.now, Status: evolve.RolledBack, Detail: "SLOWER-CANARY", Proposal: evolve.Proposal{Finding: "logs-large", Action: evolve.Action{Kind: evolve.Advise}}},
		{Time: w.now, Status: evolve.Applied, Detail: "UNRELATED", Proposal: evolve.Proposal{Finding: "disk-latency"}},
	}
	logs := watch.Finding{Kind: "logs-large", Summary: "run logs in " + watch.LogDir(), Data: map[string]any{"bytes": 5, "dir": watch.LogDir()}}
	if _, _, err := evolve.AgentPlan(context.Background(), w.home, w.agent, []watch.Finding{logs}, st, nil, journal); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"SLOWER-CANARY", "THROTTLED", "rolled-back", `"logical_cpus"`, `"declared_ram_total_mb": 16000`, "run logs in LOGS"} {
		if !strings.Contains(w.agent.prompt, want) {
			t.Errorf("the prompt lacks %s", want)
		}
	}
	for _, leak := range []string{"PRIVATE", "UNRELATED", `"protect"`, `"dir"`} {
		if strings.Contains(w.agent.prompt, leak) {
			t.Errorf("the prompt holds %s", leak)
		}
	}
	if logs.Data["dir"] == nil {
		t.Error("the finding itself was changed")
	}
}

func TestAFailedChangeDoesNotSendThePath(t *testing.T) {
	w := newWorld(t)
	if _, err := policy.Save(w.home, policy.Policy{RAMBudgetMB: 8192, ScratchBudgetGB: 10}); err != nil {
		t.Fatal(err)
	}
	p, err := policy.Load(w.home)
	if err != nil {
		t.Fatal(err)
	}
	st := evolve.State{Control: control.Default(), Now: w.now, Policy: &p, MeasuredRAM: 4096}
	if err := os.MkdirAll(filepath.Join(w.home, "policy.json.bak", "x"), 0o700); err != nil { // the backup cannot be written
		t.Fatal(err)
	}
	if _, err := evolve.Apply(evolve.Env{Home: w.home, Auto: true}, evolve.Proposal{Finding: "ram-budget-high",
		Action: evolve.Action{Kind: evolve.SetRAMBudget, Params: map[string]int64{"mb": 4096}}}, st, false); err != nil {
		t.Fatal(err)
	}
	j, err := evolve.Journal(w.home)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := evolve.AgentPlan(context.Background(), w.home, w.agent, []watch.Finding{{Kind: "ram-budget-high"}}, st, nil, j); err != nil {
		t.Fatal(err)
	}
	if got := strings.ReplaceAll(w.agent.prompt, `\\`, `\`); strings.Contains(got, w.home) || !strings.Contains(got, "policy.json.bak") {
		t.Errorf("the prompt holds a private path, or not the failure: %s", got)
	}
}
