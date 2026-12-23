// Package lab is JunkMaxxer's test platform for optimizing software on this hardware: any program
// with a command that exercises it (a build, a test suite, a consumer app's startup or batch job).
//
// It does three things:
//
//   - Profile: run the workload a few times and list its inefficiencies on this machine, each
//     with the mechanism behind it and what to try (waiting instead of computing, cores left
//     idle, oversubscription, a cold start that dwarfs the warm one, output volume, noise).
//   - Try: judge one proposed change (a modified copy of the program, or different settings)
//     against the baseline, and say faster, slower or no difference, with a signed record.
//   - Plan: turn a profile into work items on the shared queue, so other agents can pick up a
//     hypothesis, make the change in a copy, and hand it back to Try.
//
// "Hyper-efficient" here means spending as few runs as an honest answer needs, because on weak
// hardware every run is expensive:
//
//   - Sequential decision with a stated error rate (internal/stats): the runs are examined at
//     planned points (5, 7, 10 ... a side) and stop at the first one where the change is shown to
//     be faster, slower, or the same within a margin. The chance of calling a difference that is
//     not there is at most 5% over the whole experiment, however many times the data is looked at.
//   - Interleaving (baseline, variant, variant, baseline, ...) so drift in the machine (heat,
//     other programs) lands on both sides instead of being mistaken for an effect.
//   - Baseline reuse: an agent trying several ideas in a row does not re-time an unchanged
//     baseline each time. A fingerprint of the tree (paths, sizes, modification times; no
//     content hashing) says whether it changed.
//   - A warm-up run that is thrown away, so the first variant does not pay for cold caches.
//   - One run at a time. Timing two things at once measures their interference.
//
// What keeps a "win" honest: the lab does the timing, never the proposer; the operator's check
// command must pass on the variant; and with same_output the variant must print exactly what the
// baseline prints. A faster program that gives different answers is reported as broken.
package lab

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"junkmaxxer/internal/meter"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/stats"
	"junkmaxxer/internal/store"
)

// Target is one program under optimization, defined by the operator.
type Target struct {
	Name  string   `json:"name"`
	Dir   string   `json:"dir"`             // where the baseline lives and runs
	Run   []string `json:"run"`             // the workload that is timed
	Build []string `json:"build,omitempty"` // run once before timing a tree, if set
	Check []string `json:"check,omitempty"` // must exit 0 on a variant for it to count
	// SameOutput requires a variant's output to be byte-identical to the baseline's. Use it for
	// deterministic programs: it is the cheapest strong correctness check there is.
	SameOutput bool `json:"same_output,omitempty"`
	TimeoutSec int  `json:"timeout_sec,omitempty"`
	// The statistics of an experiment on this target (see internal/stats). MaxRuns is the most
	// timed runs a side (default 10); Alpha the overall false-positive rate (default 0.05);
	// MarginPct the difference below which a variant counts as "the same" (default 2).
	MaxRuns   int     `json:"max_runs,omitempty"`
	Alpha     float64 `json:"alpha,omitempty"`
	MarginPct float64 `json:"margin_pct,omitempty"`
}

// Plan is the sequential test this target's experiments follow.
func (t Target) Plan() stats.Plan {
	maxRuns := t.MaxRuns
	if maxRuns <= 0 {
		maxRuns = 10
	}
	return stats.NewPlan(maxRuns, t.Alpha, t.MarginPct)
}

var ignoreDirs = []string{".git", ".lake", "node_modules", "target", "bin", "dist", ".venv", "__pycache__"}

// IgnoredDir reports whether a folder of this name is left out when a program's tree is walked:
// version-control data, dependency trees and build output, which are not the program's source.
func IgnoredDir(name string) bool { return slices.Contains(ignoreDirs, name) }

// TargetDir is where a target's records are kept under the home (its definition, profile,
// experiments and advice).
func TargetDir(home, name string) (string, error) { return dir(home, name) }

func dir(home, name string) (string, error) {
	if !store.ValidName(name) {
		return "", fmt.Errorf("invalid target name %q (letters, digits, _ and -)", name)
	}
	return filepath.Join(home, "lab", name), nil
}

// Save validates and stores a target.
func Save(home string, protect []string, t Target) error {
	d, err := dir(home, t.Name)
	if err != nil {
		return err
	}
	if len(t.Run) == 0 {
		return errors.New("a target needs a run command: the workload to time")
	}
	if t.Dir, err = filepath.Abs(t.Dir); err != nil {
		return err
	}
	if st, err := os.Stat(t.Dir); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a folder", t.Dir)
	}
	if store.Overlaps(home, t.Dir) {
		return errors.New("the target folder overlaps JunkMaxxer's home")
	}
	if t.TimeoutSec <= 0 {
		t.TimeoutSec = 600
	}
	if t.MaxRuns != 0 && (t.MaxRuns < stats.MinRuns || t.MaxRuns > 80) {
		return fmt.Errorf("max runs must be %d..80: fewer cannot reach a verdict", stats.MinRuns)
	}
	if t.Alpha < 0 || t.Alpha >= 0.5 || t.MarginPct < 0 || t.MarginPct > 50 {
		return errors.New("alpha must be between 0 and 0.5, and the margin between 0 and 50 percent")
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	return store.WriteFileAtomic(filepath.Join(d, "target.json"), append(b, '\n'), 0o600)
}

// Load reads a target.
func Load(home, name string) (Target, error) {
	var t Target
	d, err := dir(home, name)
	if err != nil {
		return t, err
	}
	b, err := os.ReadFile(filepath.Join(d, "target.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return t, fmt.Errorf("no lab target %q (define it: jm lab add -name %s -dir D -- <command>)", name, name)
	}
	if err != nil {
		return t, err
	}
	return t, json.Unmarshal(b, &t)
}

// Names lists the defined targets.
func Names(home string) []string {
	ents, _ := os.ReadDir(filepath.Join(home, "lab"))
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

// Fingerprint identifies the state of a tree cheaply: every file's path, size and modification
// time, without reading contents. It answers "did anything change since I last timed this?".
func Fingerprint(root string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && slices.Contains(ignoreDirs, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		fmt.Fprintf(h, "%s\x00%d\x00%d\n", filepath.ToSlash(rel), info.Size(), info.ModTime().UnixNano())
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:24], err
}

// --- measuring ---

// Sample is one timed run.
type Sample struct {
	WallSec    float64 `json:"wall_sec"`
	CPUPerWall float64 `json:"cpu_per_wall"`
	ExitCode   int     `json:"exit_code"`
	TimedOut   bool    `json:"timed_out,omitempty"`
	LogBytes   int64   `json:"log_bytes"`
	OutputSHA  string  `json:"output_sha256,omitempty"`
}

// Runner runs one command and measures it. Tests replace it.
type Runner func(argv []string, dir string, env []string, timeout time.Duration) (Sample, error)

// RealRunner times a command with internal/meter and fingerprints its output.
func RealRunner(argv []string, dir string, env []string, timeout time.Duration) (Sample, error) {
	id, err := store.RandHex(6)
	if err != nil {
		return Sample{}, err
	}
	logPath := filepath.Join(os.TempDir(), "junkmaxxer-logs", "lab-"+id+".log")
	defer os.Remove(logPath) // the lab keeps numbers, not logs
	r, err := meter.Run(argv, meter.Options{Dir: dir, Env: env, LogPath: logPath, Timeout: timeout})
	if err != nil {
		return Sample{}, err
	}
	s := Sample{WallSec: r.WallSec, CPUPerWall: r.CPUPerWall, ExitCode: r.ExitCode, TimedOut: r.TimedOut, LogBytes: r.LogBytes}
	if f, err := os.Open(logPath); err == nil {
		h := sha256.New()
		_, _ = io.Copy(h, f)
		f.Close()
		s.OutputSHA = hex.EncodeToString(h.Sum(nil))
	}
	return s, nil
}

// --- the decision ---

// Verdicts.
const (
	Faster       = "faster"
	Slower       = "slower"
	NoDifference = "no-difference" // shown to be within the target's margin either way
	Inconclusive = "inconclusive"  // the runs allowed could show neither a difference nor its absence
	Broken       = "broken"        // the variant failed its check, its run, or changed the output
)

// Decision is what the timed runs support. The statistics are internal/stats's; see its package
// comment for what the numbers mean and why they can be trusted on a noisy machine.
type Decision struct {
	Verdict  string  `json:"verdict"`
	Done     bool    `json:"done"`
	DeltaPct float64 `json:"delta_pct"` // variant vs baseline; negative = faster
	LowPct   float64 `json:"low_pct"`   // approximate 95% interval for DeltaPct
	HighPct  float64 `json:"high_pct"`
	P        float64 `json:"p"`             // chance of a difference this large if the change did nothing
	N        int     `json:"runs_per_side"` // runs the verdict is based on
	Alpha    float64 `json:"alpha"`         // the experiment's overall false-positive rate
	BestRun  bool    `json:"best_run"`      // sides compared by fastest run (noisy timings) rather than faster-half mean
}

func decide(plan stats.Plan, base, variant []float64) Decision {
	o := plan.Decide(base, variant)
	d := Decision{Done: o.Done, DeltaPct: o.EffectPct, LowPct: o.LowPct, HighPct: o.HighPct, P: o.P, N: o.N, Alpha: o.Alpha, BestRun: o.BestRun}
	switch o.Verdict {
	case stats.Faster:
		d.Verdict = Faster
	case stats.Slower:
		d.Verdict = Slower
	case stats.Equivalent:
		d.Verdict = NoDifference
	default:
		if o.Done {
			d.Verdict = Inconclusive
		}
	}
	return d
}

// --- try ---

// Variant is a proposed change: another tree, other settings, or both.
type Variant struct {
	Label string   `json:"label"`
	Dir   string   `json:"dir,omitempty"` // a modified copy; empty = the target's own folder
	Env   []string `json:"env,omitempty"` // KEY=VALUE settings added for the variant's runs
	By    string   `json:"by,omitempty"`  // who proposed it
}

// Result is the signed record of one experiment.
type Result struct {
	Time          time.Time `json:"time"`
	Target        string    `json:"target"`
	Variant       Variant   `json:"variant"`
	Decision      Decision  `json:"decision"`
	Reason        string    `json:"reason,omitempty"` // why a variant is broken
	BaseSec       []float64 `json:"baseline_sec"`
	VariantSec    []float64 `json:"variant_sec"`
	BaselineReuse int       `json:"baseline_runs_reused"`
	Runs          int       `json:"runs_spent"` // every command the lab started for this answer
	SpentSec      float64   `json:"spent_sec"`
	MAC           string    `json:"mac,omitempty"`
}

type baselineCache struct {
	Fingerprint string `json:"fingerprint"`
	// Timings are only comparable with runs of the same command made the same way, so both are
	// part of what a cached baseline is.
	Cmd       string    `json:"cmd"`
	Where     string    `json:"where"`
	Time      time.Time `json:"time"`
	Sec       []float64 `json:"sec"`
	OutputSHA string    `json:"output_sha256"`
}

// reuseFor is how long timed baseline runs stay usable. The machine drifts (heat, other
// programs), so an old baseline is not a fair opponent.
const reuseFor = 20 * time.Minute

// Lab runs experiments.
type Lab struct {
	Home    string
	Protect []string
	Run     Runner
	Now     func() time.Time
	// Where names how commands are run when it is not directly on this machine (for example
	// "container golang:1.24"). A baseline timed one way is never reused for runs made another.
	Where string
	// Done, when set, is called at the end of each experiment or profile, to release whatever
	// the runner kept open for it (a container session, in container mode).
	Done func()

	protectErr error // the policy could not be read, so what is protected is not known
}

// New builds a lab on the real machine.
func New(home string) Lab {
	l := Lab{Home: home, Run: RealRunner, Now: time.Now}
	l.Protect, l.protectErr = policy.ProtectedPaths(home)
	return l
}

func parseEnv(env []string) error {
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" || strings.ContainsAny(k, " \t\"") {
			return fmt.Errorf("setting %q is not KEY=VALUE", kv)
		}
		if up := strings.ToUpper(k); strings.HasPrefix(up, "JM_") || up == "PATH" {
			return fmt.Errorf("%s cannot be set by a variant", k)
		}
	}
	return nil
}

// Try measures a variant against the target's baseline and records the verdict.
func (l Lab) Try(t Target, v Variant) (Result, error) {
	if l.Done != nil {
		defer l.Done()
	}
	start := l.Now()
	res := Result{Time: start.UTC(), Target: t.Name, Variant: v}
	if !store.ValidName(v.Label) {
		return res, errors.New("a variant needs a label (letters, digits, _ and -)")
	}
	if err := parseEnv(v.Env); err != nil {
		return res, err
	}
	vdir := t.Dir
	if v.Dir != "" {
		var err error
		if vdir, err = filepath.Abs(v.Dir); err != nil {
			return res, err
		}
		if st, err := os.Stat(vdir); err != nil || !st.IsDir() {
			return res, fmt.Errorf("%s is not a folder", vdir)
		}
		if l.protectErr != nil {
			return res, l.protectErr
		}
		if err := policy.CheckPlacement(l.Home, l.Protect, vdir); err != nil {
			return res, err
		}
	}
	if vdir == t.Dir && len(v.Env) == 0 {
		return res, errors.New("the variant is identical to the baseline: give it another folder (-dir) or settings (-env)")
	}
	timeout := time.Duration(t.TimeoutSec) * time.Second
	run := func(argv []string, dir string, env []string) (Sample, error) {
		res.Runs++
		return l.Run(argv, dir, env, timeout)
	}
	broken := func(why string) (Result, error) {
		res.Decision = Decision{Verdict: Broken, Done: true}
		res.Reason = why
		return l.record(t, res, start)
	}

	// 1. The variant must be correct before a second is spent timing it.
	if len(t.Build) > 0 && vdir != t.Dir {
		if s, err := run(t.Build, vdir, v.Env); err != nil {
			return res, err
		} else if s.ExitCode != 0 || s.TimedOut {
			return broken("the build command failed on the variant")
		}
	}
	if len(t.Check) > 0 {
		if s, err := run(t.Check, vdir, v.Env); err != nil {
			return res, err
		} else if s.ExitCode != 0 || s.TimedOut {
			return broken("the check command failed on the variant")
		}
	}

	// 2. Baseline: reuse recent runs of an unchanged tree, else start empty.
	fp, err := Fingerprint(t.Dir)
	if err != nil {
		return res, err
	}
	cache := l.loadBaseline(t.Name)
	var base []float64
	baseOut, timedAt := "", cache.Time // reused runs keep their age, so they do expire
	plan := t.Plan()
	cmdKey := strings.Join(t.Build, "\x00") + "\x01" + strings.Join(t.Run, "\x00")
	if cache.Fingerprint == fp && cache.Cmd == cmdKey && cache.Where == l.Where && start.Sub(cache.Time) < reuseFor && len(cache.Sec) >= stats.MinRuns {
		base, baseOut = slices.Clone(cache.Sec), cache.OutputSHA
		res.BaselineReuse = len(base)
	}
	timeBase := func() (bool, error) {
		s, err := run(t.Run, t.Dir, nil)
		if err != nil {
			return false, err
		}
		if s.ExitCode != 0 || s.TimedOut {
			return false, errors.New("the baseline itself fails its run command: fix the target before optimizing it")
		}
		base, baseOut = append(base, s.WallSec), s.OutputSHA
		return true, nil
	}
	var vs []float64
	timeVariant := func() (string, error) {
		s, err := run(t.Run, vdir, v.Env)
		if err != nil {
			return "", err
		}
		if s.ExitCode != 0 || s.TimedOut {
			return "the run command failed on the variant", nil
		}
		if t.SameOutput && baseOut != "" && s.OutputSHA != baseOut {
			return "the variant's output differs from the baseline's", nil
		}
		vs = append(vs, s.WallSec)
		return "", nil
	}

	// 3. Warm up the variant once (discarded), and the baseline too if it is being timed fresh.
	if len(base) == 0 {
		if len(t.Build) > 0 { // a baseline timed fresh is built fresh, the same way a variant is
			if s, err := run(t.Build, t.Dir, nil); err != nil {
				return res, err
			} else if s.ExitCode != 0 || s.TimedOut {
				return res, errors.New("the build command fails on the baseline: fix the target before optimizing it")
			}
		}
		if _, err := timeBase(); err != nil {
			return res, err
		}
		base = base[:0]
		// Building may have written into the tree; fingerprint what will actually be reused.
		if fp, err = Fingerprint(t.Dir); err != nil {
			return res, err
		}
	}
	if why, err := timeVariant(); err != nil {
		return res, err
	} else if why != "" {
		return broken(why)
	}
	vs = vs[:0]

	// 4. Timed runs, interleaved and mirrored (B V, V B, B V, ...). The plan examines them only at
	// its planned looks and says when it has seen enough.
	for round := 0; !res.Decision.Done; round++ {
		order := []bool{true, false} // true = baseline
		if round%2 == 1 {
			order = []bool{false, true}
		}
		for _, isBase := range order {
			if isBase {
				if len(base) >= plan.MaxRuns() || (res.BaselineReuse > 0 && len(vs) < len(base)) {
					continue // a reused baseline is ahead: let the variant catch up first
				}
				if _, err := timeBase(); err != nil {
					return res, err
				}
			} else if len(vs) < plan.MaxRuns() {
				if why, err := timeVariant(); err != nil {
					return res, err
				} else if why != "" {
					return broken(why)
				}
			}
		}
		res.Decision = decide(plan, base, vs)
	}
	res.BaseSec, res.VariantSec = base, vs
	if res.BaselineReuse == 0 {
		timedAt = l.Now().UTC()
	}
	l.saveBaseline(t.Name, baselineCache{Fingerprint: fp, Cmd: cmdKey, Where: l.Where, Time: timedAt, Sec: base, OutputSHA: baseOut})
	return l.record(t, res, start)
}

func (l Lab) loadBaseline(name string) baselineCache {
	var c baselineCache
	if d, err := dir(l.Home, name); err == nil {
		if b, err := os.ReadFile(filepath.Join(d, "baseline.json")); err == nil {
			_ = json.Unmarshal(b, &c)
		}
	}
	return c
}

func (l Lab) saveBaseline(name string, c baselineCache) {
	if d, err := dir(l.Home, name); err == nil {
		if b, err := json.Marshal(c); err == nil {
			_ = store.WriteFileAtomic(filepath.Join(d, "baseline.json"), b, 0o600)
		}
	}
}

func sign(key []byte, r Result) (string, error) {
	r.MAC = ""
	b, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	m := hmac.New(sha256.New, key)
	m.Write(b)
	return hex.EncodeToString(m.Sum(nil)), nil
}

func (l Lab) record(t Target, r Result, start time.Time) (Result, error) {
	r.SpentSec = l.Now().Sub(start).Seconds()
	key, err := store.Key(l.Home)
	if err != nil {
		return r, err
	}
	if r.MAC, err = sign(key, r); err != nil {
		return r, err
	}
	d, err := dir(l.Home, t.Name)
	if err != nil {
		return r, err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return r, err
	}
	f, err := os.OpenFile(filepath.Join(d, "experiments.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return r, err
	}
	_, werr := f.Write(append(b, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return r, werr
}

// History returns a target's experiments, oldest first, and how many records fail their signature.
func History(home, name string) (out []Result, forged int, err error) {
	d, err := dir(home, name)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(filepath.Join(d, "experiments.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	key, err := store.Key(home)
	if err != nil {
		return nil, 0, err
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var r Result
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			forged++
			continue
		}
		if want, _ := sign(key, r); !hmac.Equal([]byte(want), []byte(r.MAC)) {
			forged++
			continue
		}
		out = append(out, r)
	}
	return out, forged, sc.Err()
}

// --- profile ---

// Inefficiency is one thing the workload wastes on this machine.
type Inefficiency struct {
	Kind      string   `json:"kind"`
	Summary   string   `json:"summary"`
	Mechanism string   `json:"mechanism"`
	Try       []string `json:"try"` // hypotheses worth an experiment
}

// Profile is what a few runs of the workload show.
type Profile struct {
	Time          time.Time `json:"time"`
	Target        string    `json:"target"`
	CPUs          int       `json:"cpus"`
	ColdSec       float64   `json:"cold_sec"`
	WarmSec       float64   `json:"warm_median_sec"`
	WarmMaxSec    float64   `json:"warm_max_sec"`
	SpreadPct     float64   `json:"spread_pct"`
	CPUPerWall    float64   `json:"cpu_per_wall"`
	OneThreadSec  float64   `json:"one_thread_sec,omitempty"`
	OutputMB      float64   `json:"output_mb"`
	Deterministic bool      `json:"output_repeats_exactly"`
	// DetectablePct is a rough estimate, from this profile's few runs, of the smallest speed-up
	// an experiment on this target would catch four times out of five. 0 = not estimated.
	DetectablePct  float64        `json:"detectable_pct,omitempty"`
	Runs           int            `json:"runs_spent"`
	Inefficiencies []Inefficiency `json:"inefficiencies"`
	Notes          []string       `json:"notes,omitempty"`
}

// oneThread is the settings that hold the common runtimes and libraries to a single thread. A
// program that ignores all of them simply runs as before, which is itself informative.
var oneThread = []string{"GOMAXPROCS=1", "OMP_NUM_THREADS=1", "OPENBLAS_NUM_THREADS=1", "MKL_NUM_THREADS=1",
	"RAYON_NUM_THREADS=1", "TOKIO_WORKER_THREADS=1", "UV_THREADPOOL_SIZE=1", "NUMEXPR_NUM_THREADS=1",
	"GOFLAGS=-p=1", "MAKEFLAGS=-j1", "CARGO_BUILD_JOBS=1"}

// OneThreadEnv returns the settings a profile uses for its one-thread runs.
func OneThreadEnv() []string { return slices.Clone(oneThread) }

// Kinds is every kind of inefficiency Diagnose can report. Code that keeps a rule per kind (see
// internal/advise) is tested against this list, and Diagnose is tested to emit nothing outside it.
var Kinds = []string{"too-short", "cold-start", "noisy", "waiting", "oversubscribed", "single-threaded", "chatty-output"}

// ProfileTarget runs the workload about seven times and lists what it wastes.
func (l Lab) ProfileTarget(t Target) (Profile, error) {
	if l.Done != nil {
		defer l.Done()
	}
	p := Profile{Time: l.Now().UTC(), Target: t.Name, CPUs: runtime.NumCPU()}
	timeout := time.Duration(t.TimeoutSec) * time.Second
	one := func(env []string) (Sample, error) {
		p.Runs++
		s, err := l.Run(t.Run, t.Dir, env, timeout)
		if err == nil && (s.ExitCode != 0 || s.TimedOut) {
			err = errors.New("the run command fails on the target as it is: fix that before profiling")
		}
		return s, err
	}
	cold, err := one(nil)
	if err != nil {
		return p, err
	}
	p.ColdSec = cold.WallSec
	var warm, cpu []float64
	outs := map[string]bool{cold.OutputSHA: true}
	var last Sample
	for range 4 {
		if last, err = one(nil); err != nil {
			return p, err
		}
		warm, cpu = append(warm, last.WallSec), append(cpu, last.CPUPerWall)
		outs[last.OutputSHA] = true
	}
	p.WarmSec, p.SpreadPct, p.CPUPerWall = stats.Median(warm), stats.SpreadPct(warm), stats.Median(cpu)
	p.DetectablePct = stats.Detectable(warm, t.Plan().MaxRuns(), 0.05)
	p.WarmMaxSec = slices.Max(warm)
	p.OutputMB = float64(last.LogBytes) / (1 << 20)
	p.Deterministic = len(outs) == 1
	if p.WarmSec >= 0.2 && p.CPUs > 2 {
		var ot []float64
		for range 2 {
			s, err := one(oneThread)
			if err != nil {
				p.Notes = append(p.Notes, "the workload fails when held to one thread; the scaling check was skipped")
				ot = nil
				break
			}
			ot = append(ot, s.WallSec)
		}
		if len(ot) > 0 {
			p.OneThreadSec = slices.Min(ot)
		}
	}
	p.Inefficiencies = Diagnose(p)
	if !p.Deterministic {
		p.Notes = append(p.Notes, "the output differs from run to run, so same_output cannot be used to check variants; rely on the check command")
	} else if !t.SameOutput {
		p.Notes = append(p.Notes, "the output repeats exactly: turning on same_output for this target makes every experiment verify the variant's output for free")
	}
	if d, err := dir(l.Home, t.Name); err == nil {
		if b, err := json.MarshalIndent(p, "", "  "); err == nil {
			_ = store.WriteFileAtomic(filepath.Join(d, "profile.json"), b, 0o600)
		}
	}
	return p, nil
}

// LoadProfile returns the stored profile of a target.
func LoadProfile(home, name string) (Profile, error) {
	var p Profile
	d, err := dir(home, name)
	if err != nil {
		return p, err
	}
	b, err := os.ReadFile(filepath.Join(d, "profile.json"))
	if err != nil {
		return p, fmt.Errorf("target %q has not been profiled yet (jm lab profile %s)", name, name)
	}
	return p, json.Unmarshal(b, &p)
}

// Diagnose turns a profile's numbers into a list of inefficiencies. It is pure, so the thresholds
// are tested directly.
func Diagnose(p Profile) []Inefficiency {
	var out []Inefficiency
	add := func(kind, summary, mech string, try ...string) {
		out = append(out, Inefficiency{Kind: kind, Summary: summary, Mechanism: mech, Try: try})
	}
	if p.WarmSec < 0.2 {
		add("too-short", fmt.Sprintf("a run takes %.0f ms, too short to time reliably", p.WarmSec*1000),
			"at this length, process start-up and clock resolution are most of what is measured",
			"make the workload longer (more input, or loop it) before trusting any comparison")
		return out
	}
	// With noisy timings, only differences larger than the noise itself are reported. The first
	// real profile (a single-threaded, fully deterministic program on a laptop with fast and slow
	// cores) varied 30% run to run, and an earlier version of this function read that as a cold
	// start.
	noisy := p.SpreadPct > 15
	if p.ColdSec > max(p.WarmSec, p.WarmMaxSec)*1.3 {
		add("cold-start", fmt.Sprintf("the first run took %.2fs, later runs %.2fs (%.1fx)", p.ColdSec, p.WarmSec, p.ColdSec/p.WarmSec),
			"the first run reads its files from disk and fills caches (OS file cache, compiler or interpreter caches, JIT); later runs find them in memory. Users who start the program fresh pay the cold price every time",
			"load less at start-up: defer imports, plugins and data until first use",
			"ship precompiled artifacts or a persistent cache so the first run does not rebuild them",
			"fewer, larger files: many small file opens cost most on slow disks")
	}
	if p.SpreadPct > 15 {
		add("noisy", fmt.Sprintf("run times vary by %.0f%% of the median", p.SpreadPct),
			detectNote(p)+"something outside the workload (other programs, heat, the network, or on processors with fast and slow cores, which kind the work happened to land on) or inside it (timeouts, retries, random choices) makes its speed unpredictable. Comparisons on it need more runs, and small effects cannot be seen",
			"remove network or wall-clock dependence from the workload so experiments on it need fewer runs",
			"check for retry or sleep loops in the program",
			"if the program itself is deterministic, the variation is the machine's: close competing programs while measuring")
	}
	switch {
	case p.CPUPerWall > 0 && p.CPUPerWall < 0.5:
		add("waiting", fmt.Sprintf("the process used the CPU for %.0f%% of its run time", p.CPUPerWall*100),
			"most of the time goes to waiting, not computing: disk or network I/O, locks, sleeps, or child processes (whose CPU time is not counted on every system)",
			"batch small reads and writes; avoid synced writes that are not needed",
			"do independent I/O concurrently instead of one request after another",
			"cache results of repeated lookups; move repeated file scans out of loops")
	case !noisy && p.OneThreadSec > 0 && p.OneThreadSec < p.WarmSec*0.95:
		add("oversubscribed", fmt.Sprintf("held to one thread it runs in %.2fs; left alone, %.2fs", p.OneThreadSec, p.WarmSec),
			"the program starts more threads or processes than help on this machine: they contend for cores, caches and memory bandwidth and the coordination costs more than the parallelism returns",
			"cap its worker count for this machine (measure the best count with jm tune)",
			"size thread pools from the work available, not from the CPU count")
	case p.CPUs > 2 && p.CPUPerWall >= 0.7 && p.CPUPerWall <= 1.3:
		add("single-threaded", fmt.Sprintf("it keeps %.1f of %d cores busy", p.CPUPerWall, p.CPUs),
			"the work is done on one core while the others sit idle (CPU time is the process's own; work done in child processes is not counted on every system)",
			"if it is one hot loop, profile that loop: algorithm and memory layout before threads",
			"split independent work (per file, per item, per request) across cores")
	case !noisy && p.OneThreadSec > 0 && p.OneThreadSec < p.WarmSec*1.1 && p.CPUs > 2:
		add("single-threaded", fmt.Sprintf("it runs as fast on one thread (%.2fs) as with all %d (%.2fs)", p.OneThreadSec, p.CPUs, p.WarmSec),
			"the work is done on one core while the others sit idle; or it ignores the usual thread settings, in which case this reading is inconclusive",
			"split independent work (per file, per item, per request) across cores",
			"if it is one hot loop, profile that loop: algorithm and memory layout before threads")
	}
	if rate := p.OutputMB / p.WarmSec; p.OutputMB > 20 || rate > 5 {
		add("chatty-output", fmt.Sprintf("it writes %.1f MB of output per run (%.1f MB/s)", p.OutputMB, rate),
			"formatting and writing output is work, and on a slow terminal or disk the program waits for it",
			"lower the default log level; buffer output instead of flushing per line")
	}
	return out
}

// Hypotheses flattens a profile into one line per thing to try, for the work queue.
func Hypotheses(p Profile) []string {
	var out []string
	for _, in := range p.Inefficiencies {
		for _, t := range in.Try {
			out = append(out, fmt.Sprintf("[%s] %s (because: %s)", in.Kind, t, in.Summary))
		}
	}
	return out
}

func detectNote(p Profile) string {
	if p.DetectablePct <= 0 {
		return ""
	}
	return fmt.Sprintf("with this noise an experiment here can be expected to catch a speed-up of about %.0f%% or more; smaller ones need a quieter machine or more runs. Cause: ", p.DetectablePct)
}
