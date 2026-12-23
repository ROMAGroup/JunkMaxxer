// Package report gathers everything JunkMaxxer has recorded about one machine into a single
// snapshot and renders it three ways: a plain-ASCII terminal dashboard for the operator, a
// self-contained HTML page, and a columnar text format for a language model.
//
// Design:
//
//   - One snapshot, three renderings. Collect reads the files under JM_HOME once; the renderers are
//     pure functions of the Snapshot, so they cannot disagree with each other and are tested from a
//     hand-built value without touching a disk.
//   - Reading is all it does. Collect runs no command, takes no measurement and changes no setting.
//     The only file this package writes is the small cursor state the agent format needs for its
//     deltas (JM_HOME/report/cursors.json).
//   - Anything may be missing. A fresh machine has almost none of the state, so every source is
//     optional: what is absent is listed under NotSetUp with the command that creates it, and what
//     is present but unreadable is listed under Problems instead of failing the report.
//   - The snapshot carries only what the report shows, not the raw records: a slow machine should
//     not parse, hold and print megabytes of history to answer "how is it going?".
//   - The agent format exists because a model pays for every byte on every call. It is columnar,
//     omits defaults, keeps its legend out of the payload, and with a cursor returns only the
//     sections that changed (see agent.go).
package report

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"junkmaxxer/internal/agent"
	"junkmaxxer/internal/bench"
	"junkmaxxer/internal/control"
	"junkmaxxer/internal/daemon"
	"junkmaxxer/internal/directive"
	"junkmaxxer/internal/evolve"
	"junkmaxxer/internal/gate"
	"junkmaxxer/internal/hwtest"
	"junkmaxxer/internal/lab"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/tune"
	"junkmaxxer/internal/watch"
)

// Bounds on what a snapshot keeps. History files grow for months; a report shows the recent end.
const (
	MaxPoints      = 60 // watch samples kept for the sparklines
	MaxCorrections = 8  // newest journal entries
	MaxExperiments = 5  // newest lab experiments per target
	MaxLogLines    = 5  // tail of the service log
)

// Snapshot is the state of one JM_HOME at one moment.
type Snapshot struct {
	Time        time.Time   `json:"time"`
	Home        string      `json:"home"`
	Directive   string      `json:"directive_sha256"`
	Switches    Switches    `json:"switches"`
	Service     Service     `json:"service"`
	Policy      *Policy     `json:"policy,omitempty"`
	Watch       Watch       `json:"watch"`
	Corrections Corrections `json:"corrections"`
	Hwtest      *Hwtest     `json:"hwtest,omitempty"`
	Tune        []Tune      `json:"tune,omitempty"`
	Bench       []Bench     `json:"bench,omitempty"`
	Lab         []LabTarget `json:"lab,omitempty"`
	Gate        *Gate       `json:"gate,omitempty"`
	// Attention is the short list of things that are wrong now, derived from the rest.
	Attention []string `json:"attention,omitempty"`
	// NotSetUp is what this machine has never recorded, each with the command that starts it.
	NotSetUp []Gap `json:"not_set_up,omitempty"`
	// Problems are records that exist but could not be read.
	Problems []string `json:"problems,omitempty"`
}

// Gap is one thing that is not set up yet.
type Gap struct {
	What string `json:"what"`
	How  string `json:"how"`
}

// Switches is control.json as the report shows it.
type Switches struct {
	Enabled        bool      `json:"enabled"`
	Agent          bool      `json:"agent"`
	AgentMayRun    bool      `json:"agent_may_run"`
	Provider       string    `json:"provider,omitempty"`
	AutoApply      bool      `json:"auto_apply"`
	IntervalSec    int64     `json:"interval_sec"`
	Canary         bool      `json:"canary_configured"`
	MaxCallsPerDay int64     `json:"max_calls_per_day"`
	Calls24h       int64     `json:"agent_calls_24h"`
	Throttle       *Throttle `json:"throttle,omitempty"`
	Error          string    `json:"error,omitempty"` // a damaged control file: treated as off
}

// Throttle is the temporary job cap in force.
type Throttle struct {
	JobsPct int       `json:"jobs_pct"`
	Until   time.Time `json:"until"`
	Why     string    `json:"why,omitempty"`
}

// Service is the background service's last written status.
type Service struct {
	Known     bool       `json:"known"` // a status file exists
	Alive     bool       `json:"alive"`
	PID       int        `json:"pid,omitempty"`
	State     string     `json:"state,omitempty"`
	Started   *time.Time `json:"started,omitempty"`
	Heartbeat *time.Time `json:"heartbeat,omitempty"`
	Cycles    int64      `json:"cycles,omitempty"`
	Proposer  string     `json:"proposer,omitempty"`
	LastError string     `json:"last_error,omitempty"`
	Findings  []Finding  `json:"findings,omitempty"`
	Log       []string   `json:"log,omitempty"`
}

// Finding is one problem the service detected.
type Finding struct {
	Kind     string `json:"kind"`
	Subject  string `json:"subject,omitempty"`
	Severity string `json:"severity"`
	Summary  string `json:"summary"`
	Cause    string `json:"cause,omitempty"`
}

// Policy is the operator's declared budgets and device.
type Policy struct {
	Purpose         string `json:"purpose,omitempty"`
	RAMBudgetMB     int64  `json:"ram_budget_mb"`
	CacheReserveMB  int64  `json:"cache_reserve_mb,omitempty"`
	JobRAMMB        int64  `json:"job_ram_mb"`
	ScratchBudgetGB int64  `json:"scratch_budget_gb"`
	OutputBudgetGB  int64  `json:"output_budget_gb,omitempty"`
	Protected       int    `json:"protected_paths,omitempty"`
	Device          Device `json:"device"`
}

// Device is the declared hardware. Nothing here is probed.
type Device struct {
	Name        string `json:"name,omitempty"`
	OS          string `json:"os,omitempty"`
	Arch        string `json:"arch,omitempty"`
	CPUCores    int    `json:"cpu_cores,omitempty"`
	RAMTotalMB  int64  `json:"ram_total_mb,omitempty"`
	StorageKind string `json:"storage_kind,omitempty"`
	StorageGB   int64  `json:"storage_gb,omitempty"`
	Network     string `json:"network,omitempty"`
}

// Watch is the sample history, reduced to what a sparkline and four numbers need.
type Watch struct {
	Samples int        `json:"samples"`
	First   *time.Time `json:"first,omitempty"`
	Last    *time.Time `json:"last,omitempty"`
	CPU     Series     `json:"cpu_mb_s"`
	Fsync   Series     `json:"fsync_ms"`
}

// Series is one measured quantity over the kept samples. Points are oldest first.
type Series struct {
	Last   float64   `json:"last"`
	Median float64   `json:"median"`
	Min    float64   `json:"min"`
	Max    float64   `json:"max"`
	Points []float64 `json:"points,omitempty"`
}

// Corrections is the evolve journal: what was proposed or changed, and whether the record is intact.
type Corrections struct {
	Entries int `json:"entries"`
	// Verified is how many entries passed the chain and signature check; ChainError says where and
	// why it stopped. An intact journal has Verified == Entries and no error.
	Verified   int    `json:"verified"`
	ChainError string `json:"chain_error,omitempty"`
	// Counts is by the status each correction ended in (its newest entry), not by journal line:
	// a change that was proposed and later applied counts once, as applied.
	Counts map[string]int `json:"counts,omitempty"`
	Recent []Correction   `json:"recent,omitempty"` // newest first
}

// Correction is one journal entry.
type Correction struct {
	Time     time.Time        `json:"time"`
	ID       string           `json:"id"`
	Action   string           `json:"action"`
	Params   map[string]int64 `json:"params,omitempty"`
	Source   string           `json:"source,omitempty"`
	Class    string           `json:"class,omitempty"`
	Status   string           `json:"status"`
	Finding  string           `json:"finding,omitempty"`
	Detail   string           `json:"detail,omitempty"`
	BeforeMs int64            `json:"before_ms,omitempty"`
	AfterMs  int64            `json:"after_ms,omitempty"`
}

// Hwtest is the newest hardware test report.
type Hwtest struct {
	ID        string    `json:"id"`
	Scale     string    `json:"scale,omitempty"`
	Started   time.Time `json:"started"`
	Finished  time.Time `json:"finished"`
	CPUs      int       `json:"cpus,omitempty"`
	Platform  string    `json:"platform,omitempty"`
	Pressure  bool      `json:"pressure_allowed"`
	Phases    []Phase   `json:"phases,omitempty"`
	Findings  []string  `json:"findings,omitempty"`
	Recommend Recommend `json:"recommend"`
}

// Phase is one hardware-test phase with its headline numbers.
type Phase struct {
	Name    string   `json:"name"`
	Status  string   `json:"status"`
	Seconds float64  `json:"seconds"`
	Key     []Metric `json:"key,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// Metric is one headline number of a phase.
type Metric struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	Unit  string  `json:"unit,omitempty"`
}

// Recommend is the policy the hardware test's measurements support.
type Recommend struct {
	RAMBudgetMB int64    `json:"ram_budget_mb,omitempty"`
	MaxUseful   int      `json:"max_useful_jobs,omitempty"`
	Storage     string   `json:"storage,omitempty"`
	Basis       []string `json:"basis,omitempty"`
}

// Tune is one saved job-count profile.
type Tune struct {
	Name      string    `json:"name"`
	Jobs      int       `json:"jobs"`
	WallSec   float64   `json:"wall_sec"`
	PerJobMB  int64     `json:"per_job_mb,omitempty"`
	CPUs      int       `json:"cpus,omitempty"`
	Time      time.Time `json:"time"`
	StoppedOn string    `json:"stopped_on,omitempty"`
}

// Bench is one benchmark ledger, summarized by label.
type Bench struct {
	Name   string       `json:"name"`
	Runs   int          `json:"runs"`
	Bad    int          `json:"corrupt_lines,omitempty"`
	Groups []BenchGroup `json:"groups,omitempty"`
}

// BenchGroup is the runs sharing one label.
type BenchGroup struct {
	Label      string  `json:"label"`
	Runs       int     `json:"runs"`
	Failed     int     `json:"failed,omitempty"`
	MedianWall float64 `json:"median_wall_sec"`
	VsFirstPct float64 `json:"vs_first_pct"`
	Baseline   bool    `json:"baseline,omitempty"`
	Noisy      bool    `json:"noise_warning,omitempty"`
}

// LabTarget is one program under optimization.
type LabTarget struct {
	Name string   `json:"name"`
	Dir  string   `json:"dir,omitempty"`
	Run  []string `json:"run,omitempty"`
	// Profiled is nil when the target has never been profiled.
	Profiled       *time.Time     `json:"profiled,omitempty"`
	WarmSec        float64        `json:"warm_sec,omitempty"`
	ColdSec        float64        `json:"cold_sec,omitempty"`
	SpreadPct      float64        `json:"spread_pct,omitempty"`
	Inefficiencies []Inefficiency `json:"inefficiencies,omitempty"`
	Experiments    int            `json:"experiments"`
	// Forged counts experiment records that fail their signature. They are never shown as results.
	Forged int          `json:"forged,omitempty"`
	Recent []Experiment `json:"recent,omitempty"` // newest first
}

// Inefficiency is one thing a lab profile measured the program wasting.
type Inefficiency struct {
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
}

// Experiment is the lab's verdict on one variant.
type Experiment struct {
	Time     time.Time `json:"time"`
	Label    string    `json:"label"`
	Verdict  string    `json:"verdict"`
	DeltaPct float64   `json:"delta_pct"`
	Runs     int       `json:"runs"`
	SpentSec float64   `json:"spent_sec"`
}

// Gate is the newest jm check receipt, across every repository checked from this home.
type Gate struct {
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	Repo      string    `json:"repo"` // the repository folder's name, not its path
	Verdict   string    `json:"verdict"`
	Sealed    bool      `json:"sealed"`
	WallSec   float64   `json:"wall_sec"`
	SerialSec float64   `json:"sum_of_checks_sec,omitempty"`
	Checks    []Check   `json:"checks,omitempty"`
}

// Check is one line of a gate verdict.
type Check struct {
	Name    string  `json:"name"`
	Status  string  `json:"status"`
	Seconds float64 `json:"seconds"`
	Summary string  `json:"summary,omitempty"`
}

// Collect reads the state under home. It never fails: whatever cannot be read is named in the
// snapshot, because a report that refuses to render on a half-configured machine is useless on
// exactly the machines that need it.
func Collect(home string, now time.Time) Snapshot { return collect(home, now, nil) }

// Recollect is Collect for a caller that holds an earlier snapshot of the same home and knows that
// no benchmark ledger changed since. Summarising the ledgers is nearly all of a report's cost on a
// machine with many recorded runs, so that part is carried over.
func Recollect(home string, now time.Time, prev Snapshot) Snapshot {
	if prev.Home != home || len(prev.Problems) > 0 {
		return Collect(home, now) // a problem may have been the ledgers' own; read everything again
	}
	return collect(home, now, &prev)
}

func collect(home string, now time.Time, prev *Snapshot) Snapshot {
	s := Snapshot{Time: now, Home: home, Directive: directive.Hash()}
	s.collectControl(now)
	s.collectService(now)
	s.collectPolicy()
	s.collectWatch()
	s.collectCorrections()
	s.collectHwtest()
	s.collectTune()
	if prev != nil {
		s.Bench = prev.Bench
	} else {
		s.collectBench()
	}
	s.collectLab()
	s.collectGate()
	s.Derive()
	return s
}

func (s *Snapshot) problem(what string, err error) {
	s.Problems = append(s.Problems, what+": "+err.Error())
}

func (s *Snapshot) collectControl(now time.Time) {
	c, err := control.Load(s.Home)
	if err != nil {
		// The service treats a damaged file as "off"; the report must show the same state it acts on.
		s.Switches.Error = err.Error()
		c = control.Default()
	}
	s.Switches.Enabled = c.Enabled
	s.Switches.Agent = c.Agent.Enabled
	s.Switches.AgentMayRun = c.AgentMayRun()
	s.Switches.Provider = c.Agent.Provider
	s.Switches.AutoApply = c.AutoApply
	s.Switches.IntervalSec = c.IntervalSec
	s.Switches.Canary = len(c.Canary.Argv) > 0
	s.Switches.MaxCallsPerDay = c.Agent.MaxCallsPerDay
	if t, ok := control.ActiveThrottle(s.Home, now); ok {
		s.Switches.Throttle = &Throttle{JobsPct: t.JobsPct, Until: t.Until, Why: t.Why}
	}
	n, err := agent.Recent(s.Home, now)
	if err != nil {
		s.problem("agent call ledger", err)
	}
	s.Switches.Calls24h = n
}

func (s *Snapshot) collectService(now time.Time) {
	st, ok := daemon.ReadStatus(s.Home)
	if !ok {
		return
	}
	_, alive := daemon.Running(s.Home, now)
	sv := Service{Known: true, Alive: alive, PID: st.PID, State: st.State, Cycles: st.Cycles,
		Proposer: st.Proposer, LastError: st.LastError, Log: daemon.Tail(s.Home, MaxLogLines)}
	if !st.Started.IsZero() {
		sv.Started = &st.Started
	}
	if !st.Heartbeat.IsZero() {
		sv.Heartbeat = &st.Heartbeat
	}
	for _, f := range st.Findings {
		sv.Findings = append(sv.Findings, Finding{Kind: f.Kind, Subject: f.Subject, Severity: f.Severity, Summary: f.Summary, Cause: f.Cause})
	}
	s.Service = sv
}

func (s *Snapshot) collectPolicy() {
	p, err := policy.Load(s.Home)
	if errors.Is(err, policy.ErrMissing) {
		return
	}
	if err != nil {
		s.problem("policy", err)
		return
	}
	d := p.Device
	s.Policy = &Policy{Purpose: p.Purpose, RAMBudgetMB: p.RAMBudgetMB, CacheReserveMB: p.CacheReserveMB, JobRAMMB: p.JobRAMMB(),
		ScratchBudgetGB: p.ScratchBudgetGB, OutputBudgetGB: p.OutputBudgetGB, Protected: len(p.Protect),
		Device: Device{Name: d.Name, OS: d.OS, Arch: d.Arch, CPUCores: d.CPUCores, RAMTotalMB: d.RAMTotalMB,
			StorageKind: d.StorageKind, StorageGB: d.StorageGB, Network: d.Network}}
}

func (s *Snapshot) collectWatch() {
	hist, err := watch.History(s.Home)
	if err != nil {
		s.problem("watch samples", err)
	}
	if len(hist) == 0 {
		return
	}
	s.Watch.Samples = len(hist)
	if len(hist) > MaxPoints {
		hist = hist[len(hist)-MaxPoints:]
	}
	first, last := hist[0].Time, hist[len(hist)-1].Time
	s.Watch.First, s.Watch.Last = &first, &last
	cpu, fs := make([]float64, len(hist)), make([]float64, len(hist))
	for i, h := range hist {
		cpu[i], fs[i] = h.CPUMBs, h.FsyncMs
	}
	s.Watch.CPU, s.Watch.Fsync = NewSeries(cpu), NewSeries(fs)
}

// NewSeries summarizes points (oldest first).
func NewSeries(points []float64) Series {
	if len(points) == 0 {
		return Series{}
	}
	sorted := slices.Clone(points)
	slices.Sort(sorted)
	med := sorted[len(sorted)/2]
	if len(sorted)%2 == 0 {
		med = (sorted[len(sorted)/2-1] + med) / 2
	}
	return Series{Last: points[len(points)-1], Median: med, Min: sorted[0], Max: sorted[len(sorted)-1], Points: points}
}

func (s *Snapshot) collectCorrections() {
	js, err := evolve.Journal(s.Home)
	if err != nil {
		s.problem("corrections journal", err)
	}
	if len(js) == 0 {
		return
	}
	c := Corrections{Entries: len(js), Counts: map[string]int{}}
	// Verify is only reached with entries on disk, so it never creates the signing key on a machine
	// that has none: a report must not leave files behind.
	if c.Verified, err = evolve.Verify(s.Home); err != nil {
		c.ChainError = err.Error()
	}
	final := map[string]string{}
	for _, e := range js {
		final[e.ID] = e.Status
	}
	for _, st := range final {
		c.Counts[st]++
	}
	for i := len(js) - 1; i >= 0 && len(c.Recent) < MaxCorrections; i-- {
		e := js[i]
		c.Recent = append(c.Recent, Correction{Time: e.Time, ID: e.ID, Action: e.Proposal.Action.Kind, Params: e.Proposal.Action.Params,
			Source: e.Proposal.Source, Class: e.Class, Status: e.Status, Finding: e.Proposal.Finding, Detail: e.Detail,
			BeforeMs: e.BeforeMs, AfterMs: e.AfterMs})
	}
	s.Corrections = c
}

// metricDef names one headline number inside a phase's free-form data.
type metricDef struct{ path, name, unit string }

// phaseKeys picks the few numbers per phase that answer "what did this machine do?". The phase data
// is read as a generic map, so a phase that gains or renames a field loses a number here instead of
// breaking the report.
var phaseKeys = map[string][]metricDef{
	"cpu":      {{"single_mb_s", "1-thread", "MB/s"}, {"all_mb_s", "all", "MB/s"}, {"efficiency", "efficiency", ""}},
	"thermal":  {{"first_quarter_mb_s", "start", "MB/s"}, {"last_quarter_mb_s", "end", "MB/s"}, {"decay_pct", "decay", "%"}},
	"memory":   {{"seq_copy_gb_s", "copy", "GB/s"}, {"random_access_ns", "miss", "ns"}, {"random_vs_seq", "miss/seq", "x"}},
	"disk":     {{"seq_write_mb_s", "write", "MB/s"}, {"fsync_median_ms", "fsync", "ms"}, {"fsync_p95_ms", "fsync-p95", "ms"}},
	"ramknee":  {{"last_good_mb", "held", "MB"}, {"knee_mb", "knee", "MB"}},
	"oversub":  {{"governed.wall_sec", "governed", "s"}, {"raw.wall_sec", "ungoverned", "s"}, {"raw_vs_governed_pct", "ungoverned-vs", "%"}},
	"logflood": {{"mb_s", "rate", "MB/s"}},
	"chunk":    {{"mb_s", "rate", "MB/s"}, {"run_sec", "run", "s"}, {"resume_sec", "resume", "s"}},
}

func (s *Snapshot) collectHwtest() {
	root := filepath.Join(s.Home, "hwtest")
	ents, err := os.ReadDir(root)
	if err != nil {
		return
	}
	// Run ids start with a UTC timestamp, so the directory order is the time order.
	for i := len(ents) - 1; i >= 0; i-- {
		b, err := os.ReadFile(filepath.Join(root, ents[i].Name(), "report.json"))
		if err != nil {
			continue // an interrupted run has phases.jsonl but no report
		}
		var rep hwtest.Report
		if err := json.Unmarshal(b, &rep); err != nil {
			s.problem("hardware test "+ents[i].Name(), err)
			continue
		}
		h := Hwtest{ID: rep.ID, Scale: rep.Scale, Started: rep.Started, Finished: rep.Finished, CPUs: rep.CPUs,
			Platform: rep.Platform, Pressure: rep.Pressure, Findings: rep.Findings,
			Recommend: Recommend{RAMBudgetMB: rep.Recommend.RAMBudgetMB, MaxUseful: rep.Recommend.MaxUseful,
				Storage: rep.Recommend.Storage, Basis: rep.Recommend.Basis}}
		for _, p := range rep.Phases {
			ph := Phase{Name: p.Name, Status: p.Status, Seconds: p.Seconds, Error: p.Error}
			data, _ := p.Data.(map[string]any)
			for _, d := range phaseKeys[p.Name] {
				if v, ok := lookup(data, d.path); ok {
					ph.Key = append(ph.Key, Metric{Name: d.name, Value: v, Unit: d.unit})
				}
			}
			h.Phases = append(h.Phases, ph)
		}
		s.Hwtest = &h
		return
	}
}

// lookup follows a dotted path into decoded JSON and returns the number there.
func lookup(m map[string]any, path string) (float64, bool) {
	for {
		head, rest, nested := strings.Cut(path, ".")
		v, ok := m[head]
		if !ok {
			return 0, false
		}
		if !nested {
			f, ok := v.(float64)
			return f, ok
		}
		if m, ok = v.(map[string]any); !ok {
			return 0, false
		}
		path = rest
	}
}

func (s *Snapshot) collectTune() {
	files, _ := filepath.Glob(filepath.Join(s.Home, "tune", "*.json"))
	sort.Strings(files)
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		p, err := tune.Load(s.Home, name)
		if err != nil {
			s.problem("tune profile "+name, err)
			continue
		}
		s.Tune = append(s.Tune, Tune{Name: name, Jobs: p.Jobs, WallSec: p.WallSec, PerJobMB: p.PerJobMB, CPUs: p.CPUs, Time: p.Time, StoppedOn: p.StoppedOn})
	}
}

func (s *Snapshot) collectBench() {
	names, err := bench.Names(s.Home)
	if err != nil {
		s.problem("benchmarks", err)
	}
	sort.Strings(names)
	for _, name := range names {
		recs, bad, err := bench.Load(s.Home, name)
		if err != nil {
			s.problem("benchmark "+name, err)
			continue
		}
		b := Bench{Name: name, Runs: len(recs), Bad: bad}
		for _, g := range bench.Summarize(recs) {
			b.Groups = append(b.Groups, BenchGroup{Label: g.Label, Runs: g.Runs, Failed: g.Failed, MedianWall: g.MedianWall,
				VsFirstPct: g.VsFirstPct, Baseline: g.Baseline, Noisy: g.NoiseWarning})
		}
		s.Bench = append(s.Bench, b)
	}
}

func (s *Snapshot) collectLab() {
	names := lab.Names(s.Home)
	sort.Strings(names)
	for _, name := range names {
		t, err := lab.Load(s.Home, name)
		if err != nil {
			s.problem("lab target "+name, err)
			continue
		}
		lt := LabTarget{Name: t.Name, Dir: t.Dir, Run: t.Run}
		if lt.Name == "" {
			lt.Name = name
		}
		if p, err := lab.LoadProfile(s.Home, name); err == nil && !p.Time.IsZero() {
			when := p.Time
			lt.Profiled, lt.WarmSec, lt.ColdSec, lt.SpreadPct = &when, p.WarmSec, p.ColdSec, p.SpreadPct
			for _, in := range p.Inefficiencies {
				lt.Inefficiencies = append(lt.Inefficiencies, Inefficiency{Kind: in.Kind, Summary: in.Summary})
			}
		}
		hist, forged, err := lab.History(s.Home, name)
		if err != nil {
			s.problem("lab history "+name, err)
		}
		lt.Experiments, lt.Forged = len(hist), forged
		for i := len(hist) - 1; i >= 0 && len(lt.Recent) < MaxExperiments; i-- {
			r := hist[i]
			lt.Recent = append(lt.Recent, Experiment{Time: r.Time, Label: r.Variant.Label, Verdict: r.Decision.Verdict,
				DeltaPct: r.Decision.DeltaPct, Runs: r.Runs, SpentSec: r.SpentSec})
		}
		s.Lab = append(s.Lab, lt)
	}
}

func (s *Snapshot) collectGate() {
	files, _ := filepath.Glob(filepath.Join(s.Home, "gate", "*", "receipt-*.json"))
	// Receipt ids start with a UTC timestamp, so the newest across every repository is the
	// greatest file name.
	sort.Slice(files, func(i, j int) bool { return filepath.Base(files[i]) > filepath.Base(files[j]) })
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var r gate.Receipt
		if err := json.Unmarshal(b, &r); err != nil {
			s.problem("check receipt "+filepath.Base(f), err)
			continue
		}
		g := Gate{ID: r.ID, Time: r.Time, Repo: baseName(r.Root), Verdict: r.Verdict, Sealed: r.Sealed, WallSec: r.WallSec, SerialSec: r.SerialSec}
		for _, c := range r.Checks {
			g.Checks = append(g.Checks, Check{Name: c.Name, Status: c.Status, Seconds: c.Seconds, Summary: c.Summary})
		}
		s.Gate = &g
		return
	}
}

// baseName is the last element of a path written on any OS. filepath.Base would not split a
// Windows path when the report is rendered elsewhere.
func baseName(p string) string {
	p = strings.TrimRight(p, `/\`)
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// Derive fills NotSetUp and Attention from the rest of the snapshot. Collect calls it; a caller that
// builds a Snapshot by hand calls it too, so every rendering leads with the same list.
func (s *Snapshot) Derive() {
	s.NotSetUp, s.Attention = nil, nil
	gap := func(missing bool, what, how string) {
		if missing {
			s.NotSetUp = append(s.NotSetUp, Gap{What: what, How: how})
		}
	}
	gap(s.Policy == nil, "policy", "jm policy init -ram-mb N -scratch-gb N")
	gap(!s.Service.Known, "service", "jm on, then jm daemon start (SERVICE.md)")
	gap(s.Hwtest == nil, "hwtest", "jm hwtest prints its plan; the operator runs it (HARDWARE_TEST.md)")
	gap(len(s.Bench) == 0, "bench", "jm bench -name X -label before -- <command>")
	gap(len(s.Tune) == 0, "tune", "jm tune -name X -- <command>")
	gap(len(s.Lab) == 0, "lab", "jm lab add -name N -- <workload> (LAB.md)")
	gap(s.Gate == nil, "check", "jm check")

	warn := func(format string, args ...any) { s.Attention = append(s.Attention, fmt.Sprintf(format, args...)) }
	if s.Switches.Error != "" {
		warn("control.json is damaged, so everything is treated as off: %s", s.Switches.Error)
	}
	if s.Switches.Enabled && !s.Service.Alive {
		warn("JunkMaxxer is switched on but the service is not running (jm daemon start)")
	}
	if s.Service.LastError != "" {
		warn("service: %s", s.Service.LastError)
	}
	for _, f := range s.Service.Findings {
		if f.Severity == "warn" {
			warn("%s: %s", findingKey(f), f.Summary)
		}
	}
	if t := s.Switches.Throttle; t != nil {
		warn("governed jobs are capped to %d%% until %s: %s", t.JobsPct, t.Until.Local().Format("15:04"), t.Why)
	}
	if s.Corrections.ChainError != "" {
		warn("corrections journal fails verification: %s", s.Corrections.ChainError)
	}
	if s.Policy != nil && s.Hwtest != nil && s.Hwtest.Recommend.RAMBudgetMB > 0 && s.Policy.RAMBudgetMB > s.Hwtest.Recommend.RAMBudgetMB {
		warn("ram_budget_mb is %d but the last hardware test supports %d", s.Policy.RAMBudgetMB, s.Hwtest.Recommend.RAMBudgetMB)
	}
	if s.Hwtest != nil {
		for _, p := range s.Hwtest.Phases {
			if p.Status == "failed" {
				warn("hardware test phase %s failed: %s", p.Name, p.Error)
			}
		}
	}
	for _, t := range s.Lab {
		if t.Forged > 0 {
			warn("lab target %s has %d experiment record(s) that fail their signature", t.Name, t.Forged)
		}
	}
	if g := s.Gate; g != nil && g.Verdict != "PASS" {
		warn("the last check of %s was %s", g.Repo, g.Verdict)
	}
	for _, p := range s.Problems {
		warn("unreadable: %s", p)
	}
}

func findingKey(f Finding) string {
	if f.Subject == "" {
		return f.Kind
	}
	return f.Kind + "/" + f.Subject
}

// JSON is the whole snapshot for tools.
func JSON(s Snapshot) ([]byte, error) {
	return json.MarshalIndent(s, "", "  ")
}
