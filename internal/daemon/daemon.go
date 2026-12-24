// Package daemon is the always-running background service.
//
// The process stays up from sign-in to sign-out. What it does is decided by the two switches in
// control.json (internal/control), read on every tick:
//
//   - JunkMaxxer off: it idles. One small file read every few seconds, nothing else.
//   - JunkMaxxer on:  every interval it takes a watch sample, detects problems (internal/watch)
//     and acts on them within the rules of internal/evolve.
//   - agent on too:   a model proposes the actions instead of the built-in rules. With JunkMaxxer
//     off the agent is never called, whatever its own switch says (rules.AgentMayRun).
//
// One instance per JM_HOME: status.json carries a random token and a heartbeat. A second process
// refuses to start while the heartbeat is fresh, and a running one exits if it finds another
// token there. It stops only itself: `jm daemon stop` leaves a request file that the service sees
// on its next tick.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"syscall"
	"time"

	"junkmaxxer/internal/agent"
	"junkmaxxer/internal/control"
	"junkmaxxer/internal/evolve"
	"junkmaxxer/internal/govern"
	"junkmaxxer/internal/meter"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/rules"
	"junkmaxxer/internal/share"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/watch"
)

const (
	Tick      = 5 * time.Second  // how often the switches and the stop request are read
	Heartbeat = 30 * time.Second // how often status.json is rewritten while nothing changes
	Stale     = 90               // seconds without a heartbeat before an instance counts as gone
	deepEvery = 12               // every Nth cycle also sizes the log folder
	logCap    = 1 << 20
)

// Status is what `jm daemon status` shows. It is rewritten atomically.
type Status struct {
	PID        int             `json:"pid"`
	Token      string          `json:"token"`
	Started    time.Time       `json:"started"`
	Heartbeat  time.Time       `json:"heartbeat"`
	State      string          `json:"state"` // idle (switched off) | watching | stopped
	Enabled    bool            `json:"enabled"`
	AgentOn    bool            `json:"agent_may_run"`
	Interval   int64           `json:"interval_sec"`
	Cycles     int64           `json:"cycles"`
	LastCycle  *time.Time      `json:"last_cycle,omitempty"`
	NextCycle  *time.Time      `json:"next_cycle,omitempty"`
	Findings   []watch.Finding `json:"findings,omitempty"`
	LastSample *watch.Sample   `json:"last_sample,omitempty"`
	LastError  string          `json:"last_error,omitempty"`
	Proposer   string          `json:"proposer,omitempty"` // who planned the last cycle's actions
}

func Dir(home string) string        { return filepath.Join(home, "daemon") }
func statusPath(home string) string { return filepath.Join(Dir(home), "status.json") }
func stopPath(home string) string   { return filepath.Join(Dir(home), "stop") }
func LogPath(home string) string    { return filepath.Join(Dir(home), "service.log") }

// ReadStatus returns the last written status. ok is false when there is none.
func ReadStatus(home string) (Status, bool) {
	b, err := os.ReadFile(statusPath(home))
	if err != nil {
		return Status{}, false
	}
	var s Status
	if json.Unmarshal(b, &s) != nil || s.Token == "" {
		return Status{}, false
	}
	return s, true
}

// Running reports whether an instance is alive: a status that is not "stopped" with a heartbeat
// inside the lease.
func Running(home string, now time.Time) (Status, bool) {
	s, ok := ReadStatus(home)
	if !ok || s.State == "stopped" {
		return s, false
	}
	return s, rules.LeaseLive(s.Heartbeat.Unix(), Stale, now.Unix())
}

func writeStatus(home string, s Status) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(Dir(home), 0o700); err != nil {
		return err
	}
	return store.WriteFileAtomic(statusPath(home), append(b, '\n'), 0o600)
}

// RequestStop asks the running instance to exit. It returns false when none is running.
func RequestStop(home string, now time.Time) (bool, error) {
	s, ok := Running(home, now)
	if !ok {
		return false, nil
	}
	return true, store.WriteFileAtomic(stopPath(home), []byte(s.Token+"\n"), 0o600)
}

// WithdrawStop takes back a request that the service has not acted on yet.
func WithdrawStop(home string) {
	_ = store.Patiently(func() error { return os.Remove(stopPath(home)) })
}

// untilStopped is a context that ends when the service is asked to stop, by a signal or by
// RequestStop, so that a long wait does not hold that up.
func untilStopped(home string) (context.Context, context.CancelFunc) {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	look := func() {
		if _, err := os.Stat(stopPath(home)); err == nil {
			cancel()
		}
	}
	look() // a request that is there already counts even when there is room at once
	go func() {
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
			case <-time.After(200 * time.Millisecond):
				look()
			}
		}
	}()
	return ctx, cancel
}

// Deps are the service's connections to the outside, replaceable in tests.
type Deps struct {
	Now      func() time.Time
	Sleep    func(context.Context, time.Duration)
	Measure  func(home string) (watch.Sample, error)
	NewAgent func(control.Agent) (agent.Client, error)
	Canary   func(home string, c control.Canary) func() ([]float64, bool)
	Log      io.Writer
}

// Real wires the service to the machine.
func Real(log io.Writer) Deps {
	return Deps{
		Now: time.Now,
		Sleep: func(ctx context.Context, d time.Duration) {
			select {
			case <-ctx.Done():
			case <-time.After(d):
			}
		},
		Measure:  watch.Measure,
		NewAgent: func(a control.Agent) (agent.Client, error) { return agent.New(a, os.Getenv) },
		Canary:   canary,
		Log:      log,
	}
}

// canaryWait is how long the canary waits for the machine to have room for it.
var canaryWait = 10 * time.Minute

// canary times the operator's benchmark command the way jm exec would run it (governed), and
// returns every run's time in milliseconds. Any failing run makes the measurement fail.
func canary(home string, c control.Canary) func() ([]float64, bool) {
	if len(c.Argv) == 0 {
		return nil
	}
	return func() ([]float64, bool) {
		var pol *policy.Policy
		p, perr := policy.Load(home)
		if perr == nil {
			pol = &p
		}
		plan := govern.Build(pol, perr, govern.Options{PerJobMB: govern.DefaultPerJobMB}, os.Environ())
		env := plan.Env()
		if pol != nil {
			ctx, cancel := untilStopped(home)
			l, err := share.Acquire(ctx, home, share.Ask{What: "canary", Want: plan.Jobs, Least: plan.Jobs,
				PerJobMB: plan.PerJobMB, BudgetMB: pol.JobRAMMB(), Wait: canaryWait})
			stopped := ctx.Err() != nil
			cancel()
			if stopped {
				l.Release()
				return nil, false
			}
			if err == nil {
				defer l.Release()
				if l.Late {
					return nil, false // agents are working: it would slow them down and measure them
				}
				env = append(env, l.Env()...)
			}
		}
		var ms []float64
		for range c.Runs {
			id, err := store.RandHex(4)
			if err != nil {
				return nil, false
			}
			r, err := meter.Run(c.Argv, meter.Options{Dir: c.Dir, Env: env, Timeout: 20 * time.Minute,
				LogPath: filepath.Join(watch.LogDir(), "canary-"+id+".log")})
			if err != nil || r.ExitCode != 0 || r.TimedOut {
				return nil, false
			}
			ms = append(ms, max(r.WallSec*1000, 1))
		}
		return ms, true
	}
}

// CycleReport is what one watch-and-correct cycle did.
type CycleReport struct {
	Sample   watch.Sample    `json:"sample"`
	Findings []watch.Finding `json:"findings"`
	Proposer string          `json:"proposer"`
	Entries  []evolve.Entry  `json:"entries"`
	Dropped  []string        `json:"dropped,omitempty"` // agent proposals that failed validation
	Note     string          `json:"note,omitempty"`
}

// Cycle runs one sample, detection and correction pass. It is what the service does every
// interval, and what `jm daemon once` runs by hand. It requires the master switch to be on.
func Cycle(ctx context.Context, home string, ctl control.Control, d Deps, deep bool) (CycleReport, error) {
	var rep CycleReport
	if !ctl.Enabled {
		return rep, errors.New("JunkMaxxer is switched off (jm on)")
	}
	hist, err := watch.History(home)
	if err != nil {
		return rep, err
	}
	s, err := d.Measure(home)
	if err != nil {
		return rep, fmt.Errorf("sample: %w", err)
	}
	rep.Sample = s
	if hist, err = watch.Record(home, hist, s); err != nil {
		return rep, err
	}
	in := watch.Gather(home, hist, ctl, deep)
	rep.Findings = watch.Detect(in)

	now := d.Now()
	st := evolve.State{Policy: in.Policy, Control: ctl, Now: now}
	st.MeasuredRAM, _ = watch.LatestRecommendation(home)
	journal, err := evolve.Journal(home)
	if err != nil {
		return rep, err
	}
	// Only findings that are new (outside the cooldown) are worth planning for, or paying a
	// model call for.
	rulePlan := evolve.Fresh(evolve.Plan(rep.Findings, st), journal, now)
	if len(rulePlan) == 0 {
		rep.Proposer = "none"
		return rep, nil
	}
	fresh := rep.Findings[:0:0]
	for _, f := range rep.Findings {
		if slices.ContainsFunc(rulePlan, func(p evolve.Proposal) bool { return p.Finding == f.Key() }) {
			fresh = append(fresh, f)
		}
	}
	plan := rulePlan
	rep.Proposer = "rules"
	if ctl.AgentMayRun() {
		c, err := d.NewAgent(ctl.Agent)
		if err == nil {
			var got []evolve.Proposal
			got, rep.Dropped, err = evolve.AgentPlan(ctx, home, c, fresh, st, hist, journal)
			if err == nil {
				// The agent refines; the rules are the floor. A finding the agent left out (or
				// answered with something that failed validation) gets the built-in treatment,
				// so it is journaled and not paid for again every cycle.
				for _, rp := range rulePlan {
					if !slices.ContainsFunc(got, func(p evolve.Proposal) bool { return p.Finding == rp.Finding }) {
						got = append(got, rp)
					}
				}
				plan, rep.Proposer = got, "agent ("+c.Describe()+")"
			}
		}
		if err != nil {
			rep.Note = "agent not used this cycle, built-in rules applied instead: " + err.Error()
		}
	}
	env := evolve.Env{Home: home, Auto: ctl.AutoApply, Measure: d.Canary(home, ctl.Canary)}
	for _, p := range plan {
		e, err := evolve.Apply(env, p, st, false)
		if err != nil {
			return rep, err
		}
		rep.Entries = append(rep.Entries, e)
		// A change to the policy or the controls alters what later proposals are judged against.
		if e.Status == evolve.Applied || e.Status == evolve.Kept {
			if p2, perr := policy.Load(home); perr == nil {
				st.Policy = &p2
			}
			if c2, cerr := control.Load(home); cerr == nil {
				st.Control = c2
			}
		}
	}
	return rep, nil
}

func logf(w io.Writer, now time.Time, format string, args ...any) {
	if w != nil {
		fmt.Fprintf(w, now.UTC().Format("2006-01-02 15:04:05")+"Z "+format+"\n", args...)
	}
}

// Run is the service loop. It returns when ctx ends, when a stop is requested, or when another
// instance takes over. An error return means it never started.
func Run(ctx context.Context, home string, d Deps) error {
	if err := os.MkdirAll(Dir(home), 0o700); err != nil {
		return err
	}
	now := d.Now()
	if s, alive := Running(home, now); alive {
		return fmt.Errorf("the service is already running (pid %d, started %s)", s.PID, s.Started.Local().Format("2006-01-02 15:04"))
	}
	token, err := store.RandHex(8)
	if err != nil {
		return err
	}
	_ = os.Remove(stopPath(home)) // a request left for a previous instance is not for this one
	st := Status{PID: os.Getpid(), Token: token, Started: now.UTC(), Heartbeat: now.UTC(), State: "idle"}
	if err := writeStatus(home, st); err != nil {
		return err
	}
	logf(d.Log, now, "service started, pid %d", st.PID)

	var next time.Time // zero: the first cycle runs as soon as the switch is on
	lastBeat := now
	for {
		now = d.Now()
		dirty := false

		if cur, ok := ReadStatus(home); ok && cur.Token != token {
			logf(d.Log, now, "another instance took over (pid %d); exiting", cur.PID)
			return nil
		}
		if b, err := os.ReadFile(stopPath(home)); err == nil {
			_ = os.Remove(stopPath(home))
			if want := string(b); want == token+"\n" || want == token {
				st.State, st.Heartbeat, st.NextCycle = "stopped", now.UTC(), nil
				logf(d.Log, now, "stop requested; exiting")
				return writeStatus(home, st)
			}
		}
		if ctx.Err() != nil {
			st.State, st.Heartbeat, st.NextCycle = "stopped", now.UTC(), nil
			logf(d.Log, now, "interrupted; exiting")
			return writeStatus(home, st)
		}

		ctl, err := control.Load(home)
		if err != nil {
			// A damaged control file means "off": never guess that the operator wanted work done.
			ctl = control.Default()
			if st.LastError != err.Error() {
				st.LastError, dirty = err.Error(), true
				logf(d.Log, now, "control file unreadable, treating as off: %v", err)
			}
		}
		state := "idle"
		if ctl.Enabled {
			state = "watching"
		}
		if st.State != state || st.Enabled != ctl.Enabled || st.AgentOn != ctl.AgentMayRun() || st.Interval != ctl.IntervalSec {
			logf(d.Log, now, "state %s (junkmaxxer=%v agent=%v interval=%ds)", state, ctl.Enabled, ctl.AgentMayRun(), ctl.IntervalSec)
			if !ctl.Enabled {
				next = time.Time{}
				// What was found is not looked at any more: switched on again, it would show as open
				// until the first cycle has ended.
				st.NextCycle, st.Findings = nil, nil
			}
			st.State, st.Enabled, st.AgentOn, st.Interval, dirty = state, ctl.Enabled, ctl.AgentMayRun(), ctl.IntervalSec, true
		}

		if ctl.Enabled && !now.Before(next) {
			// A cycle can take minutes (a model call, canary runs). Say so first, and keep the
			// heartbeat going meanwhile, so the service is not mistaken for dead.
			st.Heartbeat = now.UTC()
			_ = writeStatus(home, st)
			beat := st
			stopBeat := make(chan struct{})
			beatDone := make(chan struct{})
			go func() {
				defer close(beatDone)
				tk := time.NewTicker(Heartbeat)
				defer tk.Stop()
				for {
					select {
					case <-stopBeat:
						return
					case t := <-tk.C:
						beat.Heartbeat = t.UTC()
						_ = writeStatus(home, beat)
					}
				}
			}()
			rep, err := Cycle(ctx, home, ctl, d, st.Cycles%deepEvery == 0)
			close(stopBeat)
			<-beatDone
			// Hand the cycle's memory back: between cycles this process should cost next to nothing.
			debug.FreeOSMemory()
			st.Cycles++
			t := now.UTC()
			st.LastCycle, st.Findings, st.Proposer = &t, rep.Findings, rep.Proposer
			if rep.Sample.CPUMBs > 0 {
				st.LastSample = &rep.Sample
			}
			st.LastError = ""
			if err != nil {
				st.LastError = err.Error()
				logf(d.Log, now, "cycle failed: %v", err)
			} else {
				logf(d.Log, now, "cycle %d: %.0f MB/s, fsync %.2f ms, %d finding(s), proposer %s, %d action(s)", st.Cycles, rep.Sample.CPUMBs, rep.Sample.FsyncMs, len(rep.Findings), rep.Proposer, len(rep.Entries))
				for _, e := range rep.Entries {
					logf(d.Log, now, "  %s %s for %s: %s %s", e.ID, e.Proposal.Action.Kind, e.Proposal.Finding, e.Status, e.Detail)
				}
				if rep.Note != "" {
					logf(d.Log, now, "  %s", rep.Note)
				}
				for _, dr := range rep.Dropped {
					logf(d.Log, now, "  discarded agent proposal: %s", dr)
				}
			}
			// Re-read the interval: the cycle itself may have changed it.
			if c2, err := control.Load(home); err == nil {
				ctl = c2
			}
			next = d.Now().Add(time.Duration(ctl.IntervalSec) * time.Second)
			n := next.UTC()
			st.NextCycle, st.Interval, dirty = &n, ctl.IntervalSec, true
		}

		if dirty || now.Sub(lastBeat) >= Heartbeat {
			st.Heartbeat = d.Now().UTC()
			if err := writeStatus(home, st); err != nil {
				logf(d.Log, now, "cannot write status: %v", err)
			}
			lastBeat = now
		}
		d.Sleep(ctx, Tick)
	}
}

// Log is the service log. Each write opens the file, appends and closes it, so the file is never
// held open (a held file cannot be renamed everywhere), and past the cap the log is moved to
// service.log.1, replacing the previous one. A few lines per cycle makes the reopening free.
type Log struct{ Home string }

func (l Log) Write(p []byte) (int, error) {
	if err := os.MkdirAll(Dir(l.Home), 0o700); err != nil {
		return 0, err
	}
	if info, err := os.Stat(LogPath(l.Home)); err == nil && info.Size() > logCap {
		_ = os.Rename(LogPath(l.Home), LogPath(l.Home)+".1")
	}
	f, err := os.OpenFile(LogPath(l.Home), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	n, werr := f.Write(p)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return n, werr
}

// Tail returns the last n lines of the service log.
func Tail(home string, n int) []string {
	b, err := os.ReadFile(LogPath(home))
	if errors.Is(err, fs.ErrNotExist) || err != nil {
		return nil
	}
	lines := splitLines(string(b))
	return lines[max(0, len(lines)-n):]
}

func splitLines(s string) []string {
	var out []string
	for len(s) > 0 {
		i := 0
		for i < len(s) && s[i] != '\n' {
			i++
		}
		if line := s[:i]; line != "" {
			out = append(out, line)
		}
		if i < len(s) {
			i++
		}
		s = s[i:]
	}
	return out
}
