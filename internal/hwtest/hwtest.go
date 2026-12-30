// Package hwtest is JunkMaxxer's full hardware test: one run that measures a machine against every
// root-cause mechanism the directive names, exercises the toolkit's own machinery at real sizes, and
// turns the results into a recommended policy.json and a filled-in baseline.
//
// It is what replaces guessing. After it, the budgets in policy.json are numbers this machine
// produced, and "is governing worth it here?" has a measured answer.
//
// Phases, and the mechanism each one measures:
//
//	cpu       compute: single-thread speed and how it scales across cores
//	thermal   thermal throttling: all-core throughput over time
//	memory    memory latency: sequential bandwidth against random (cache-missing) access
//	disk      disk I/O wait: sequential write throughput and fsync latency in the work folder
//	ramknee   RAM pressure: how much memory one workload can hold before the OS starts swapping
//	oversub   RAM pressure -> thrash: the same synthetic build governed and ungoverned
//	logflood  data movement: a very verbose command through jm exec's capped log and tail
//	chunk     the task runner at size: plan, chunked run with budgets, then resume
//
// Safety. A run changes nothing on the machine outside its own folders, which it creates and
// removes. The two pressure phases (ramknee, oversub) push memory on purpose and are off unless
// AllowPressure is set. They are bounded by PressureMaxMB, stop at the first sign of swapping, and
// run as separate processes under a time limit. Nothing here purges caches, kills processes or
// changes system settings.
//
// Portability: no OS-specific code. Everything is measured by timing work.
package hwtest

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"junkmaxxer/internal/chunk"
	"junkmaxxer/internal/directive"
	"junkmaxxer/internal/meter"
	"junkmaxxer/internal/planner"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/probe"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/task"
)

// PhaseNames lists every phase in run order.
var PhaseNames = []string{"cpu", "thermal", "memory", "disk", "ramknee", "oversub", "logflood", "chunk"}

// Config selects what a run does.
type Config struct {
	Home          string
	Policy        policy.Policy
	Scale         string   // smoke, standard or full
	Dir           string   // parent of the run's work folder: put it on the disk agents work on
	AllowPressure bool     // run the phases that push memory until the OS starts swapping
	PressureMaxMB int64    // most memory the pressure phases may hold (0 = derive from policy)
	UnitMB        int      // RAM one synthetic build job holds (0 = scale default)
	Only          []string // run only these phases (empty = all)
	WorkerArgv    []string // command prefix that runs a worker, e.g. [jm, hwtest-worker]
	WorkerEnv     []string // extra environment for workers
	Log           io.Writer
}

// sizes are the load parameters of one scale.
type sizes struct {
	cpu, sustain, sustainEvery time.Duration
	memMB, diskMB, fsyncs      int
	rampStepMB, unitMB, passes int
	floodMB, chunkMB           int
}

func sizesFor(scale string) (sizes, error) {
	switch scale {
	case "smoke": // seconds, a few MB: proves the test itself works
		return sizes{200 * time.Millisecond, time.Second, 250 * time.Millisecond, 16, 8, 4, 4, 4, 2, 1, 4}, nil
	case "standard": // about ten minutes
		return sizes{3 * time.Second, 2 * time.Minute, 5 * time.Second, 256, 512, 32, 256, 512, 16, 64, 256}, nil
	case "full": // about half an hour: long enough for heat to build up
		return sizes{5 * time.Second, 10 * time.Minute, 10 * time.Second, 1024, 2048, 64, 256, 512, 32, 256, 1024}, nil
	}
	return sizes{}, fmt.Errorf("unknown scale %q (want smoke, standard or full)", scale)
}

// Phase is one planned step, with the load it puts on the machine.
type Phase struct {
	Name     string  `json:"name"`
	Measures string  `json:"measures"`
	Does     string  `json:"does"`
	Pressure bool    `json:"pressure"`
	Skip     string  `json:"skip,omitempty"` // why it won't run
	EstSec   float64 `json:"est_seconds"`
	RAMMB    int64   `json:"ram_mb"`
	DiskMB   int64   `json:"disk_mb"`

	run func(*runCtx) (any, []string, error)
}

// PhaseResult is what one phase produced.
type PhaseResult struct {
	Name    string   `json:"name"`
	Status  string   `json:"status"` // ok, skipped or failed
	Seconds float64  `json:"seconds"`
	Data    any      `json:"data,omitempty"`
	Notes   []string `json:"notes,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// Recommend is the policy this run's measurements support.
type Recommend struct {
	RAMBudgetMB int64    `json:"ram_budget_mb,omitempty"`
	MaxUseful   int      `json:"max_useful_jobs,omitempty"`
	Storage     string   `json:"storage,omitempty"`
	Basis       []string `json:"basis"`
}

// Report is a whole run.
type Report struct {
	ID        string        `json:"id"`
	Scale     string        `json:"scale"`
	Started   time.Time     `json:"started"`
	Finished  time.Time     `json:"finished"`
	Directive string        `json:"directive_sha256"`
	Go        string        `json:"go"`
	Platform  string        `json:"platform"`
	CPUs      int           `json:"cpus"`
	Policy    policy.Policy `json:"policy"`
	WorkDir   string        `json:"work_dir"`
	ReportDir string        `json:"report_dir"`
	Pressure  bool          `json:"pressure_allowed"`
	Phases    []PhaseResult `json:"phases"`
	Findings  []string      `json:"findings"`
	Recommend Recommend     `json:"recommend"`
}

type runCtx struct {
	cfg       Config
	sz        sizes
	id        string
	work      string // this run's own scratch folder
	reportDir string
	pressure  int64 // MB the pressure phases may hold
	// measuredRAM is 80% of what the ramp phase of this same run held before pressure began; 0 if
	// the ramp did not run or found no knee.
	measuredRAM int64
}

func (c *runCtx) logf(format string, a ...any) { fmt.Fprintf(c.cfg.Log, format+"\n", a...) }

// worker runs one worker subcommand under a time limit and returns its measurement.
func (c *runCtx) worker(name string, timeout time.Duration, args ...string) (meter.Result, error) {
	if len(c.cfg.WorkerArgv) == 0 {
		return meter.Result{}, errors.New("no worker command configured")
	}
	return meter.Run(append(slices.Clone(c.cfg.WorkerArgv), args...), meter.Options{
		Dir: c.work, Env: c.cfg.WorkerEnv, Timeout: timeout,
		LogPath: filepath.Join(c.reportDir, name+".log"), LogCap: 1 << 20, TailLines: 5,
	})
}

// pressureMax is the most memory the pressure phases may hold: the stated limit, else the declared
// physical RAM, else the RAM budget. Finding the knee means going past the budget, so the declared
// total is the natural ceiling; without one, the budget is as far as this test will go.
func pressureMax(cfg Config) int64 {
	switch {
	case cfg.PressureMaxMB > 0:
		return cfg.PressureMaxMB
	case cfg.Policy.Device.RAMTotalMB > 0:
		return cfg.Policy.Device.RAMTotalMB
	}
	return cfg.Policy.RAMBudgetMB
}

// Plan resolves the phases for cfg without running anything.
func Plan(cfg Config) ([]Phase, error) {
	sz, err := sizesFor(cfg.Scale)
	if err != nil {
		return nil, err
	}
	for _, o := range cfg.Only {
		if !slices.Contains(PhaseNames, o) {
			return nil, fmt.Errorf("unknown phase %q (phases: %s)", o, strings.Join(PhaseNames, ", "))
		}
	}
	if cfg.UnitMB > 0 {
		sz.unitMB = cfg.UnitMB
	}
	cpus := runtime.NumCPU()
	// Stay inside the declared budgets: the test must obey the policy it is testing.
	var shrunk []string
	asked := sz
	sz = fitted(cfg, sz)
	if sz.memMB != asked.memMB {
		shrunk = append(shrunk, fmt.Sprintf("memory probe reduced from %d to %d MB: half the RAM budget left for jobs", asked.memMB, sz.memMB))
	}
	limit := pressureMax(cfg)
	govJobs := planner.Jobs(cfg.Policy, int64(sz.unitMB))
	rawJobs := int(min(int64(cpus), limit/int64(sz.unitMB)))

	noPressure := ""
	if !cfg.AllowPressure {
		noPressure = "pressure phases are off (they push memory until the OS starts swapping); pass -allow-pressure to run them"
	}
	oversubSkip := noPressure
	if oversubSkip == "" && rawJobs <= govJobs {
		oversubSkip = fmt.Sprintf("nothing to compare: the RAM budget already allows %d job(s) of %d MB, as many as an ungoverned run would start within the %d MB pressure limit. Use a larger -unit-mb or -pressure-max-mb", govJobs, sz.unitMB, limit)
	}
	rampSkip := noPressure
	if rampSkip == "" && limit < int64(sz.rampStepMB)*4 {
		rampSkip = fmt.Sprintf("pressure limit %d MB is too small for a ramp in %d MB steps", limit, sz.rampStepMB)
	}
	units := 2 * max(rawJobs, 1)

	phases := []Phase{
		{Name: "cpu", Measures: "compute", Does: fmt.Sprintf("hash on 1 thread, then on all %d, %s each", cpus, sz.cpu),
			EstSec: 2 * sz.cpu.Seconds(), RAMMB: 1,
			run: func(c *runCtx) (any, []string, error) { return probe.CPUScale(c.sz.cpu), nil, nil }},
		{Name: "thermal", Measures: "thermal throttling", Does: fmt.Sprintf("load all %d threads for %s, sampling throughput every %s", cpus, sz.sustain, sz.sustainEvery),
			EstSec: sz.sustain.Seconds(), RAMMB: 1,
			run: func(c *runCtx) (any, []string, error) {
				return probe.Sustain(c.sz.sustain, c.sz.sustainEvery, cpus), nil, nil
			}},
		{Name: "memory", Measures: "memory latency", Does: fmt.Sprintf("copy and random-walk %d MB", sz.memMB),
			EstSec: 3 + float64(sz.memMB)/200, RAMMB: int64(sz.memMB),
			run: func(c *runCtx) (any, []string, error) {
				r, err := probe.Memory(c.sz.memMB)
				return r, shrunk, err
			}},
		{Name: "disk", Measures: "disk I/O wait", Does: fmt.Sprintf("write, sync and re-read %d MB in the work folder; take %d timings of a small synced write", sz.diskMB, sz.fsyncs),
			EstSec: 2 + float64(sz.diskMB)/50, RAMMB: 2, DiskMB: int64(sz.diskMB),
			run: func(c *runCtx) (any, []string, error) {
				r, err := probe.Disk(c.work, c.sz.diskMB, c.sz.fsyncs)
				return r, nil, err
			}},
		{Name: "ramknee", Measures: "RAM pressure", Pressure: true, Skip: rampSkip,
			Does:   fmt.Sprintf("hold memory in %d MB steps up to %d MB, revisiting it each step; stop when the OS starts swapping", sz.rampStepMB, limit),
			EstSec: 5 + float64(limit)/400, RAMMB: limit,
			run: phaseRamp},
		{Name: "oversub", Measures: "RAM pressure -> thrash", Pressure: true, Skip: oversubSkip,
			Does:   fmt.Sprintf("synthetic build of %d units x %d MB: governed (%d jobs, %d MB peak) then ungoverned (%d jobs, %d MB peak)", units, sz.unitMB, govJobs, int64(govJobs)*int64(sz.unitMB), rawJobs, int64(rawJobs)*int64(sz.unitMB)),
			EstSec: 20 + float64(units*sz.passes*sz.unitMB)/2000, RAMMB: int64(rawJobs) * int64(sz.unitMB),
			run: func(c *runCtx) (any, []string, error) { return phaseOversub(c, units, govJobs, rawJobs) }},
		{Name: "logflood", Measures: "data movement", Does: fmt.Sprintf("a worker prints %d MB of output through a 1 MB log cap", sz.floodMB),
			EstSec: 1 + float64(sz.floodMB)/50, RAMMB: 1, DiskMB: 1,
			run: phaseFlood},
		{Name: "chunk", Measures: "task runner", Does: fmt.Sprintf("generate %d MB, gzip it as a chunked task under the policy budgets, then resume", sz.chunkMB),
			EstSec: 3 + float64(sz.chunkMB)/15, RAMMB: 64, DiskMB: int64(sz.chunkMB) * 3,
			run: phaseChunk},
	}
	for i := range phases {
		if len(cfg.Only) > 0 && !slices.Contains(cfg.Only, phases[i].Name) && phases[i].Skip == "" {
			phases[i].Skip = "not selected (-only)"
		}
	}
	return phases, nil
}

// Run executes the plan and writes the report. Each phase's result is appended to phases.jsonl as
// it finishes, so a run that is interrupted (or a machine that falls over) keeps what was measured.
func Run(cfg Config) (Report, error) {
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	phases, err := Plan(cfg)
	if err != nil {
		return Report{}, err
	}
	sz, _ := sizesFor(cfg.Scale)
	if cfg.UnitMB > 0 {
		sz.unitMB = cfg.UnitMB
	}
	sz = fitted(cfg, sz) // the same limits Plan applied
	id, err := store.NewRunID()
	if err != nil {
		return Report{}, err
	}
	if cfg.Dir == "" {
		return Report{}, errors.New("a work folder is required")
	}
	parent, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return Report{}, err
	}
	if err := policy.CheckPlacement(cfg.Home, cfg.Policy.Protect, parent); err != nil {
		return Report{}, fmt.Errorf("work folder: %w", err)
	}
	c := &runCtx{cfg: cfg, sz: sz, id: id, pressure: pressureMax(cfg),
		work:      filepath.Join(parent, "jm-hwtest-"+id),
		reportDir: filepath.Join(cfg.Home, "hwtest", id)}
	if err := os.MkdirAll(c.reportDir, 0o700); err != nil {
		return Report{}, err
	}
	if err := os.Mkdir(c.work, 0o700); err != nil { // Mkdir, not MkdirAll: the folder must be new, so removing it later removes only this run's files
		return Report{}, err
	}
	defer os.RemoveAll(c.work)

	rep := Report{ID: id, Scale: cfg.Scale, Started: time.Now().UTC(), Directive: directive.Hash(),
		Go: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH, CPUs: runtime.NumCPU(),
		Policy: cfg.Policy, WorkDir: parent, ReportDir: c.reportDir, Pressure: cfg.AllowPressure}
	for _, ph := range phases {
		res := PhaseResult{Name: ph.Name}
		if ph.Skip != "" {
			res.Status, res.Notes = "skipped", []string{ph.Skip}
			c.logf("[%s] skipped: %s", ph.Name, ph.Skip)
		} else {
			c.logf("[%s] %s (about %s)", ph.Name, ph.Does, time.Duration(ph.EstSec*float64(time.Second)).Round(time.Second))
			start := time.Now()
			data, notes, err := ph.run(c)
			res.Seconds, res.Data, res.Notes = time.Since(start).Seconds(), data, notes
			res.Status = "ok"
			if err != nil {
				res.Status, res.Error = "failed", err.Error()
				c.logf("[%s] FAILED after %.1fs: %v", ph.Name, res.Seconds, err)
			} else {
				c.logf("[%s] done in %.1fs", ph.Name, res.Seconds)
			}
		}
		rep.Phases = append(rep.Phases, res)
		if err := appendJSON(filepath.Join(c.reportDir, "phases.jsonl"), res); err != nil {
			return rep, err
		}
	}
	rep.Finished = time.Now().UTC()
	analyze(&rep)
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return rep, err
	}
	if err := store.WriteFileAtomic(filepath.Join(c.reportDir, "report.json"), b, 0o600); err != nil {
		return rep, err
	}
	if err := store.WriteFileAtomic(filepath.Join(c.reportDir, "report.md"), []byte(Markdown(rep)), 0o600); err != nil {
		return rep, err
	}
	for _, p := range rep.Phases {
		if p.Status == "failed" {
			return rep, fmt.Errorf("phase %s failed: %s", p.Name, p.Error)
		}
	}
	return rep, nil
}

// fitted shrinks sizes to the declared budgets: the memory probe to half the RAM left for jobs,
// the disk probe to half the scratch budget, the task to a third of it (source + copies + outputs).
func fitted(cfg Config, sz sizes) sizes {
	jobRAM, scratchMB := cfg.Policy.JobRAMMB(), cfg.Policy.ScratchBudgetGB*1024
	sz.memMB = int(max(min(int64(sz.memMB), jobRAM/2), 1))
	sz.diskMB = int(max(min(int64(sz.diskMB), scratchMB/2), 1))
	sz.chunkMB = int(max(min(int64(sz.chunkMB), scratchMB/3), 1))
	return sz
}

// RampResult is the memory ramp as the parent saw it.
type RampResult struct {
	Steps      []RampStep `json:"steps"`
	KneeMB     int        `json:"knee_mb,omitempty"` // memory held when swapping began
	LastGoodMB int        `json:"last_good_mb"`      // most memory held with no sign of pressure
	ReachedMax bool       `json:"reached_max"`       // the ramp hit its limit without finding a knee
	Killed     bool       `json:"killed"`            // the worker died mid-ramp (the OS killed it, or it timed out)
	// Gradual: the knee was a sustained rise in the cost of new memory, not a stall. The OS was
	// making room by writing other programs' memory out (fast swap, or memory compression).
	Gradual bool `json:"gradual,omitempty"`
}

func phaseRamp(c *runCtx) (any, []string, error) {
	out := filepath.Join(c.reportDir, "ramp.jsonl")
	// Normal steps take well under a second per GB. The limit is generous, because being cut off
	// early is recorded as "killed", and a knee must not be mistaken for one.
	timeout := time.Duration(60+c.pressure/20) * time.Second
	m, err := c.worker("ramp", timeout, "ramp",
		"-step-mb", fmt.Sprint(c.sz.rampStepMB), "-max-mb", fmt.Sprint(c.pressure), "-out", out)
	if err != nil {
		return nil, nil, err
	}
	res := RampResult{}
	if err := readJSONL(out, func(line []byte) {
		var s RampStep
		if json.Unmarshal(line, &s) != nil {
			return
		}
		switch {
		case s.Done:
			res.ReachedMax = true
		case s.Knee:
			res.KneeMB = s.HeldMB
			if s.KneeAtMB > 0 { // found by the sustained-cost rule: it began a few steps back
				res.KneeMB, res.Gradual = s.KneeAtMB, true
				res.LastGoodMB = 0
				for _, p := range res.Steps {
					if p.HeldMB < s.KneeAtMB {
						res.LastGoodMB = p.HeldMB
					}
				}
			}
			res.Steps = append(res.Steps, s)
		default:
			res.LastGoodMB = s.HeldMB
			res.Steps = append(res.Steps, s)
		}
	}); err != nil {
		return nil, nil, err
	}
	if res.KneeMB > 0 && res.LastGoodMB > 0 {
		c.measuredRAM = floor256(float64(res.LastGoodMB) * 0.8)
	}
	var notes []string
	switch {
	case res.KneeMB > 0 && res.Gradual:
		notes = append(notes, fmt.Sprintf("from %d MB held, new memory cost clearly more than before, step after step: the OS was making room by pushing other programs' memory out. %d MB was the most held before that. Revisiting held memory stayed fast, which is how a fast pagefile or memory compression hides this", res.KneeMB, res.LastGoodMB))
	case res.KneeMB > 0:
		notes = append(notes, fmt.Sprintf("swapping began at %d MB held; %d MB was the most held with no sign of it", res.KneeMB, res.LastGoodMB))
	case res.ReachedMax:
		notes = append(notes, fmt.Sprintf("held %d MB (the pressure limit) with no sign of swapping; the real limit is higher than this test was allowed to go", res.LastGoodMB))
	default:
		res.Killed = true
		notes = append(notes, fmt.Sprintf("the worker stopped at %d MB without reporting (exit %d, timed out %v): the OS most likely killed it for memory, as happens on systems with no swap. %d MB is the last amount known to be safe", res.LastGoodMB, m.ExitCode, m.TimedOut, res.LastGoodMB))
	}
	return res, notes, nil
}

// OversubResult compares the same work with and without governing.
type OversubResult struct {
	Governed     BuildResult `json:"governed"`
	Raw          BuildResult `json:"raw"`
	RawFinished  bool        `json:"raw_finished"`
	RawTimeoutS  float64     `json:"raw_timeout_sec"`
	RawVsGovPct  float64     `json:"raw_vs_governed_pct"` // positive = ungoverned was slower
	GovernedWins bool        `json:"governed_wins"`
}

func phaseOversub(c *runCtx, units, govJobs, rawJobs int) (any, []string, error) {
	run := func(name string, jobs int, timeout time.Duration) (BuildResult, bool, error) {
		out := filepath.Join(c.reportDir, name+".json")
		_ = os.Remove(out)
		m, err := c.worker(name, timeout, "build", "-units", fmt.Sprint(units), "-unit-mb", fmt.Sprint(c.sz.unitMB),
			"-jobs", fmt.Sprint(jobs), "-passes", fmt.Sprint(c.sz.passes), "-out", out)
		if err != nil {
			return BuildResult{}, false, err
		}
		var r BuildResult
		found := false
		if err := readJSONL(out, func(line []byte) { found = json.Unmarshal(line, &r) == nil }); err != nil {
			return r, false, err
		}
		if !found {
			r = BuildResult{Units: units, UnitMB: c.sz.unitMB, Jobs: jobs, PeakMB: jobs * c.sz.unitMB, WallSec: m.WallSec}
		}
		return r, found, nil
	}
	// The declared budget can be wrong; that is one of the things this test exists to find. If the
	// ramp just measured less than the budget allows, the "governed" side runs at what was
	// measured, so the comparison is governed-as-it-should-be against ungoverned.
	var pre []string
	if c.measuredRAM > 0 {
		if m := int(max(c.measuredRAM/int64(c.sz.unitMB), 1)); m < govJobs {
			pre = append(pre, fmt.Sprintf("the policy budget allows %d jobs of %d MB, but the ramp in this run measured room for %d: the governed side ran with %d", govJobs, c.sz.unitMB, m, m))
			govJobs = m
		}
	}
	// Governed first: it is the safe one, and its time sets how long the ungoverned run may take.
	gov, ok, err := run("build-governed", govJobs, 30*time.Minute)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, fmt.Errorf("the governed build (%d jobs, %d MB peak) did not finish: the RAM budget itself is more than this machine can give", govJobs, gov.PeakMB)
	}
	res := OversubResult{Governed: gov}
	limit := max(time.Duration(10*gov.WallSec*float64(time.Second)), time.Minute)
	res.RawTimeoutS = limit.Seconds()
	res.Raw, res.RawFinished, err = run("build-raw", rawJobs, limit)
	if err != nil {
		return res, nil, err
	}
	notes := pre
	if !res.RawFinished {
		res.GovernedWins = true // RawVsGovPct stays 0: there is no time to compare; RawFinished=false carries the meaning
		notes = append(notes, fmt.Sprintf("ungoverned (%d jobs, %d MB peak) did not finish within %.0fs, 10x the governed time, and was stopped: governing is what makes this workload finish", rawJobs, res.Raw.PeakMB, limit.Seconds()))
		return res, notes, nil
	}
	if gov.WallSec > 0 { // a coarse clock can time a tiny run as zero
		res.RawVsGovPct = 100 * (res.Raw.WallSec - gov.WallSec) / gov.WallSec
	}
	// Each side is one run, so a small gap proves nothing: thrash shows up as a multiple, not as
	// a few percent. Within 15% either way is reported as no measurable difference.
	const oneRunNoise = 15
	res.GovernedWins = res.RawVsGovPct > oneRunNoise
	switch {
	case res.GovernedWins:
		notes = append(notes, fmt.Sprintf("governed (%d jobs) took %.1fs, ungoverned (%d jobs) %.1fs: ungoverned was %.0f%% slower", govJobs, gov.WallSec, rawJobs, res.Raw.WallSec, res.RawVsGovPct))
	case res.RawVsGovPct < -oneRunNoise:
		notes = append(notes, fmt.Sprintf("governed (%d jobs) took %.1fs, ungoverned (%d jobs) %.1fs: ungoverned was %.0f%% faster. %d MB fit in RAM, so nothing thrashed and the extra jobs were pure gain. On this machine the RAM budget (or -per-job-mb) can be raised for jobs of this size", govJobs, gov.WallSec, rawJobs, res.Raw.WallSec, -res.RawVsGovPct, res.Raw.PeakMB))
	default:
		notes = append(notes, fmt.Sprintf("governed (%d jobs) took %.1fs, ungoverned (%d jobs) %.1fs: no measurable difference (%+.0f%%, and each side is a single run). Nothing thrashed at these sizes on this machine", govJobs, gov.WallSec, rawJobs, res.Raw.WallSec, res.RawVsGovPct))
	}
	return res, notes, nil
}

// FloodResult is a verbose command run through the capped log.
type FloodResult struct {
	OutputMB     int     `json:"output_mb"`
	WallSec      float64 `json:"wall_sec"`
	MBs          float64 `json:"mb_s"`
	LogBytes     int64   `json:"log_bytes"`
	LogTruncated bool    `json:"log_truncated"`
	TailOK       bool    `json:"tail_ok"`
}

func phaseFlood(c *runCtx) (any, []string, error) {
	m, err := c.worker("flood", 10*time.Minute, "flood", "-mb", fmt.Sprint(c.sz.floodMB))
	if err != nil {
		return nil, nil, err
	}
	res := FloodResult{OutputMB: c.sz.floodMB, WallSec: m.WallSec, LogBytes: m.LogBytes, LogTruncated: m.LogTruncated,
		TailOK: len(m.Tail) > 0 && m.Tail[len(m.Tail)-1] == "flood: done"}
	if m.WallSec > 0 {
		res.MBs = float64(c.sz.floodMB) / m.WallSec
	}
	if m.ExitCode != 0 {
		return res, nil, fmt.Errorf("flood worker exited %d", m.ExitCode)
	}
	if !res.TailOK {
		return res, nil, errors.New("the tail did not end with the worker's last line: output was lost")
	}
	if c.sz.floodMB > 1 && (!res.LogTruncated || res.LogBytes > 1<<20) {
		return res, nil, fmt.Errorf("the log cap did not hold: %d bytes written for a 1 MB cap", res.LogBytes)
	}
	return res, nil, nil
}

// ChunkResult is the task runner exercised at size.
type ChunkResult struct {
	InputMB    int      `json:"input_mb"`
	Chunks     int      `json:"chunks"`
	Feasible   bool     `json:"feasible"`
	Blockers   []string `json:"blockers,omitempty"`
	RunSec     float64  `json:"run_sec"`
	MBs        float64  `json:"mb_s"`
	ResumeSec  float64  `json:"resume_sec"`
	OutputMB   float64  `json:"output_mb"`
	Concurrent int      `json:"concurrency"`
}

func phaseChunk(c *runCtx) (any, []string, error) {
	src := filepath.Join(c.work, "src")
	const files = 16
	per := max(c.sz.chunkMB*mb/files, 1024)
	buf := make([]byte, per)
	for i := range files {
		// Half random, half zeros: gzip has real work to do and the output is about half the input.
		clear(buf)
		probe.Fill(buf[:per/2], uint64(i)+501)
		p := filepath.Join(src, fmt.Sprintf("part-%02d.dat", i))
		if err := os.MkdirAll(src, 0o700); err != nil {
			return nil, nil, err
		}
		if err := os.WriteFile(p, buf, 0o600); err != nil {
			return nil, nil, err
		}
	}
	m := task.Manifest{ID: "hwtest-" + c.id, Source: src, Split: "files", ChunkMB: int64(max(c.sz.chunkMB/8, 1)),
		OutputRatio: 0.6, MemMB: 64, TimeoutSec: 1800,
		Command: append(slices.Clone(c.cfg.WorkerArgv), "gzip", "{in}", "{out}")}
	if err := m.Prepare(); err != nil {
		return nil, nil, err
	}
	// The task folder is this run's own (its id is unique to the run) and is removed afterwards.
	taskDir := filepath.Join(store.TasksDir(c.cfg.Home), m.ID)
	defer os.RemoveAll(taskDir)

	res := ChunkResult{InputMB: c.sz.chunkMB}
	opt := chunk.Options{Env: c.cfg.WorkerEnv}
	start := time.Now()
	v, err := planner.Run(c.cfg.Home, m, opt)
	res.RunSec = time.Since(start).Seconds()
	res.Chunks, res.Feasible, res.Blockers, res.Concurrent = v.Chunks, v.Feasible, v.Blockers, v.Concurrency
	if !v.Feasible {
		return res, []string{"the planner refused the task under this policy: " + strings.Join(v.Blockers, "; ")}, nil
	}
	if err != nil {
		return res, nil, err
	}
	if res.RunSec > 0 {
		res.MBs = float64(c.sz.chunkMB) / res.RunSec
	}
	var outBytes int64
	outFiles := 0
	_ = filepath.WalkDir(filepath.Join(taskDir, "out"), func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(p, ".gz") {
			if info, ierr := d.Info(); ierr == nil {
				outBytes += info.Size()
				outFiles++
			}
		}
		return nil
	})
	res.OutputMB = float64(outBytes) / mb
	if outFiles != files {
		return res, nil, fmt.Errorf("expected %d compressed files, found %d", files, outFiles)
	}
	start = time.Now()
	if _, err := planner.Run(c.cfg.Home, m, opt); err != nil {
		return res, nil, fmt.Errorf("resume: %w", err)
	}
	res.ResumeSec = time.Since(start).Seconds()
	notes := []string{fmt.Sprintf("%d MB in %d chunks, %d at a time: %.1f MB/s; a second run resumed in %.2fs without redoing a chunk", c.sz.chunkMB, res.Chunks, res.Concurrent, res.MBs, res.ResumeSec)}
	if res.ResumeSec > res.RunSec/2 && res.RunSec > 1 {
		return res, notes, fmt.Errorf("resume took %.1fs against %.1fs for the full run: finished chunks were redone", res.ResumeSec, res.RunSec)
	}
	return res, notes, nil
}

func readJSONL(path string, each func([]byte)) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if len(sc.Bytes()) > 0 {
			each(sc.Bytes())
		}
	}
	return sc.Err()
}
