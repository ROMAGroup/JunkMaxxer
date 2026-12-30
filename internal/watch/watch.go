// Package watch is the detection half of the background service: it takes a small measurement of
// the machine and reads JunkMaxxer's own records, and reports malfunctions and inefficiencies as
// findings. It changes nothing; internal/evolve decides what, if anything, to do about a finding.
//
// It follows the repo's measuring rule: no OS counters. The machine is judged by timing a tiny
// piece of work (one core hashing for a tenth of a second, a small synced write timed three times)
// against this machine's own history. A cycle takes about 0.17 s on a machine that is not busy,
// so at the default five minute interval the watcher uses roughly 0.06% of one core.
package watch

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"junkmaxxer/internal/bench"
	"junkmaxxer/internal/cache"
	"junkmaxxer/internal/control"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/probe"
	"junkmaxxer/internal/rules"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/tune"
)

// Sample is one cycle's measurement.
type Sample struct {
	Time    time.Time `json:"time"`
	CPUMBs  float64   `json:"cpu_mb_s"`           // one thread hashing
	FsyncMs float64   `json:"fsync_median_ms"`    // small synced write in JM_HOME
	CostMs  int64     `json:"cost_ms"`            // what taking this sample cost
	FsyncBy int       `json:"fsync_by,omitempty"` // how FsyncMs was timed, see fsyncBy
}

// Finding is one detected problem. Kind is stable and is what evolve keys on.
type Finding struct {
	Kind     string         `json:"kind"`
	Subject  string         `json:"subject,omitempty"` // what it is about (a benchmark or profile name)
	Severity string         `json:"severity"`          // warn: costing time now; info: worth knowing
	Summary  string         `json:"summary"`
	Cause    string         `json:"cause"` // the mechanism, in the repo's root-cause terms
	Data     map[string]any `json:"data,omitempty"`
}

// Key identifies a finding across cycles.
func (f Finding) Key() string {
	if f.Subject == "" {
		return f.Kind
	}
	return f.Kind + "/" + f.Subject
}

// Thresholds. They are deliberately loose: a watcher that cries wolf gets switched off.
const (
	minHistory   = 8   // samples needed before a baseline means anything
	streak       = 3   // consecutive bad samples before reporting
	slowPct      = 70  // CPU rate below this percent of baseline is "slow"
	fsyncFactor  = 3.0 // fsync this many times the baseline is "slow"
	fsyncFloorMs = 2.0 // ...and at least this slow in absolute terms
	costLimitMs  = 2000
	logLimit     = int64(1) << 30
	keepSamples  = 600
	regressPct   = 10.0
)

func dir(home string) string         { return filepath.Join(home, "daemon") }
func samplesPath(home string) string { return filepath.Join(dir(home), "samples.jsonl") }

// LogDir is where jm exec and jm bench put their logs.
func LogDir() string { return filepath.Join(os.TempDir(), "junkmaxxer-logs") }

// fsyncBy goes up when probe.Disk times small writes differently, because readings taken in two ways
// can differ on an unchanged disk. 0: each write alone. 1: groups of writes on a clock with steps.
const fsyncBy = 1

// Measure takes one sample. The disk part writes 1 MB into JM_HOME/daemon and removes it.
func Measure(home string) (Sample, error) {
	start := time.Now()
	s := Sample{Time: start.UTC(), FsyncBy: fsyncBy}
	if err := os.MkdirAll(dir(home), 0o700); err != nil {
		return s, err
	}
	// Best of three short bursts: a burst that was preempted or caught the core at a low clock
	// reads low, and the maximum discards it. One 100 ms sample swung 1070-1830 MB/s on an idle
	// 24-thread laptop (2026-12-21), which is too noisy to hang a 70% threshold on.
	for range 3 {
		s.CPUMBs = max(s.CPUMBs, probe.Single(40*time.Millisecond))
	}
	d, err := probe.Disk(dir(home), 1, 3)
	if err != nil {
		return s, err
	}
	s.FsyncMs = d.FsyncMedianMs
	s.CostMs = time.Since(start).Milliseconds()
	return s, nil
}

// History returns the stored samples, oldest first.
func History(home string) ([]Sample, error) {
	f, err := os.Open(samplesPath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Sample
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var s Sample
		if json.Unmarshal(sc.Bytes(), &s) == nil && !s.Time.IsZero() {
			out = append(out, s)
		}
	}
	return out, sc.Err()
}

// Record appends a sample and keeps the file bounded.
func Record(home string, hist []Sample, s Sample) ([]Sample, error) {
	hist = append(hist, s)
	if len(hist) > keepSamples {
		hist = hist[len(hist)-keepSamples/2:]
	}
	var sb strings.Builder
	for _, h := range hist {
		b, err := json.Marshal(h)
		if err != nil {
			return hist, err
		}
		sb.Write(b)
		sb.WriteByte('\n')
	}
	if err := os.MkdirAll(dir(home), 0o700); err != nil {
		return hist, err
	}
	return hist, store.WriteFileAtomic(samplesPath(home), []byte(sb.String()), 0o600)
}

// Inputs is everything Detect looks at. Tests fill it by hand.
type Inputs struct {
	Home     string
	History  []Sample // oldest first, the newest sample last
	Policy   *policy.Policy
	Control  control.Control
	CPUs     int
	LogBytes int64 // size of LogDir; -1 = not scanned this cycle
}

// Gather builds Inputs from the machine. deep also sizes the log folder (a directory walk), which
// the service does only every so often.
func Gather(home string, hist []Sample, ctl control.Control, deep bool) Inputs {
	in := Inputs{Home: home, History: hist, Control: ctl, CPUs: runtime.NumCPU(), LogBytes: -1}
	if p, err := policy.Load(home); err == nil {
		in.Policy = &p
	}
	if deep {
		in.LogBytes = dirBytes(LogDir())
	}
	return in
}

func dirBytes(root string) int64 {
	var n int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil && info.Mode().IsRegular() {
			n += info.Size()
		}
		return nil
	})
	return n
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	return s[len(s)/2]
}

// Detect returns the findings for these inputs, in a stable order.
func Detect(in Inputs) []Finding {
	var out []Finding
	out = append(out, detectMachine(in.History)...)
	out = append(out, detectPolicy(in)...)
	out = append(out, detectBench(in.Home)...)
	out = append(out, detectProfiles(in.Home, in.CPUs)...)
	if in.LogBytes > logLimit {
		out = append(out, Finding{Kind: "logs-large", Severity: "info",
			Summary: fmt.Sprintf("run logs in %s hold %d MB", LogDir(), in.LogBytes>>20),
			Cause:   "every jm exec and jm bench run keeps its full log; on a small or slow disk that is space and scan time nothing is using",
			Data:    map[string]any{"bytes": in.LogBytes, "dir": LogDir()}})
	}
	return out
}

func detectMachine(hist []Sample) []Finding {
	var out []Finding
	if len(hist) < minHistory+streak {
		return nil
	}
	base, recent := hist[:len(hist)-streak], hist[len(hist)-streak:]
	last := recent[len(recent)-1]
	var cpu, fs []float64
	for _, s := range base {
		cpu = append(cpu, s.CPUMBs)
		if s.FsyncBy == last.FsyncBy {
			fs = append(fs, s.FsyncMs)
		}
	}
	cpuBase, fsBase := median(cpu), median(fs)
	// The fixed threshold (rules.Slow, the proved one) is necessary but not enough on a machine
	// whose normal readings already swing widely: there, "below 70%" happens by chance. So a
	// reading must also be lower than anything in this machine's own history. Three in a row
	// below every earlier reading is not something ordinary scatter produces.
	cpuFloor := slices.Min(cpu)
	allSlow, allLate := true, len(fs) >= minHistory // too few comparable readings say nothing
	for _, s := range recent {
		allSlow = allSlow && s.CPUMBs < cpuFloor && rules.Slow(int64(s.CPUMBs*1000), int64(cpuBase*1000), slowPct)
		allLate = allLate && s.FsyncBy == last.FsyncBy && s.FsyncMs > fsBase*fsyncFactor && s.FsyncMs >= fsyncFloorMs
	}
	if allSlow {
		out = append(out, Finding{Kind: "cpu-slowdown", Severity: "warn",
			Summary: fmt.Sprintf("one core now does %.0f MB/s of hashing; this machine's usual is %.0f MB/s (%d samples in a row below %d%%)", last.CPUMBs, cpuBase, streak, slowPct),
			Cause:   "the same work is getting less CPU: thermal throttling, a power-saving mode, or other processes competing for the cores. More parallel jobs make all three worse.",
			Data:    map[string]any{"now_mb_s": last.CPUMBs, "baseline_mb_s": cpuBase}})
	}
	if allLate {
		out = append(out, Finding{Kind: "disk-latency", Severity: "warn",
			Summary: fmt.Sprintf("a small synced write now takes %.1f ms; this machine's usual is %.1f ms", last.FsyncMs, fsBase),
			Cause:   "the disk holding JM_HOME is busy or degraded: heavy I/O from another process, swap/pagefile activity on the same disk, or a nearly full flash drive",
			Data:    map[string]any{"now_ms": last.FsyncMs, "baseline_ms": fsBase}})
	}
	if last.CostMs > costLimitMs {
		out = append(out, Finding{Kind: "watch-cost", Severity: "info",
			Summary: fmt.Sprintf("the last watch cycle took %d ms", last.CostMs),
			Cause:   "the watcher's own measurement is slow on this machine, so each cycle is a visible cost; a longer interval lowers it",
			Data:    map[string]any{"cost_ms": last.CostMs}})
	}
	return out
}

func detectPolicy(in Inputs) []Finding {
	if in.Policy == nil {
		return []Finding{{Kind: "policy-missing", Severity: "warn",
			Summary: "no usable policy.json: every governed run is limited to 1 job",
			Cause:   "JunkMaxxer does not guess hardware, so with no declared RAM budget it cannot allow parallel jobs"}}
	}
	var out []Finding
	rec, ok := LatestRecommendation(in.Home)
	switch {
	case !ok:
		out = append(out, Finding{Kind: "policy-unmeasured", Severity: "info",
			Summary: "the RAM budget is a declared number that no hardware test has checked",
			Cause:   "a budget set too high lets jobs push the machine into swap; too low wastes cores. jm hwtest -allow-pressure measures where swapping starts."})
	case rec > 0 && in.Policy.RAMBudgetMB > rec:
		out = append(out, Finding{Kind: "ram-budget-high", Severity: "warn",
			Summary: fmt.Sprintf("ram_budget_mb is %d but the last hardware test supports %d", in.Policy.RAMBudgetMB, rec),
			Cause:   "jobs planned from this budget can exceed what the machine held before swapping began",
			Data:    map[string]any{"budget_mb": in.Policy.RAMBudgetMB, "measured_mb": rec}})
	}
	if in.Policy.CacheReserveMB == 0 {
		var names []string
		for _, e := range cache.Installed() {
			if e.Installed && e.Tool != "" && (e.Kind == cache.Daemon || e.Kind == cache.VMFileCache) {
				names = append(names, e.Name)
			}
		}
		if len(names) > 0 {
			out = append(out, Finding{Kind: "cache-unreserved", Severity: "info",
				Summary: "commands of tools that keep resident caches are on PATH (" + strings.Join(names, ", ") + ") and cache_reserve_mb is 0",
				Cause:   "if one of them is running, its daemon or VM holds RAM that jobs are also being planned into. A command on PATH does not prove the tool is set up or running (Windows ships a wsl command with no WSL installed); jm cache shows how to check each",
				Data:    map[string]any{"tools": names}})
		}
	}
	return out
}

// LatestRecommendation reads the RAM budget recommended by the newest hardware test that ran its
// pressure phases. ok is false when there is no such report.
func LatestRecommendation(home string) (int64, bool) {
	ents, err := os.ReadDir(filepath.Join(home, "hwtest"))
	if err != nil {
		return 0, false
	}
	for i := len(ents) - 1; i >= 0; i-- { // run ids sort by time
		b, err := os.ReadFile(filepath.Join(home, "hwtest", ents[i].Name(), "report.json"))
		if err != nil {
			continue
		}
		var rep struct {
			Pressure  bool `json:"pressure_allowed"`
			Recommend struct {
				RAMBudgetMB int64 `json:"ram_budget_mb"`
			} `json:"recommend"`
		}
		if json.Unmarshal(b, &rep) == nil && rep.Pressure {
			return rep.Recommend.RAMBudgetMB, true
		}
	}
	return 0, false
}

func detectBench(home string) []Finding {
	names, err := bench.Names(home)
	if err != nil {
		return nil
	}
	slices.Sort(names)
	var out []Finding
	for _, name := range names {
		recs, _, err := bench.Load(home, name)
		if err != nil {
			continue
		}
		groups := bench.Summarize(recs)
		if len(groups) < 2 {
			continue
		}
		g := groups[len(groups)-1] // the latest label is the current way of running it
		if g.Baseline || g.Runs == 0 || g.NoiseWarning || g.VsFirstPct <= regressPct {
			continue
		}
		out = append(out, Finding{Kind: "bench-regression", Subject: name, Severity: "warn",
			Summary: fmt.Sprintf("benchmark %q: label %q is %.0f%% slower than the baseline (median %.2fs, %d jobs)", name, g.Label, g.VsFirstPct, g.MedianWall, g.Jobs),
			Cause:   "the current settings for this workload cost time. If it is governed, the job cap is probably below what the workload wants; jm tune measures the right count.",
			Data:    map[string]any{"label": g.Label, "vs_first_pct": g.VsFirstPct, "governed": g.Governed, "jobs": g.Jobs}})
	}
	return out
}

func detectProfiles(home string, cpus int) []Finding {
	ents, err := os.ReadDir(filepath.Join(home, "tune"))
	if err != nil {
		return nil
	}
	var out []Finding
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		p, err := tune.Load(home, name)
		if err != nil || p.CPUs == cpus {
			continue
		}
		out = append(out, Finding{Kind: "profile-stale", Subject: name, Severity: "info",
			Summary: fmt.Sprintf("tune profile %q was measured with %d CPUs; this machine now has %d", name, p.CPUs, cpus),
			Cause:   "the job count in the profile was the best for different hardware (or a different VM size), so it may now be too high or too low",
			Data:    map[string]any{"profile_cpus": p.CPUs, "cpus": cpus, "jobs": p.Jobs}})
	}
	return out
}
