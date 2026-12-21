// Package bench keeps a before/after ledger of measured runs, so "is it faster?" is answered by
// numbers for the same workload, not by feel.
//
// Each benchmark name gets one append-only JSONL file under JM_HOME/bench. Appending one small line
// per run is the cheapest durable write there is: no database, no rewrite, nothing to rescan except
// when a summary is asked for.
package bench

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"junkmaxxer/internal/stats"
	"junkmaxxer/internal/store"
)

// Record is one measured run of a benchmark.
type Record struct {
	Time       time.Time `json:"time"`
	Label      string    `json:"label"`
	Argv       []string  `json:"argv"`
	Dir        string    `json:"dir"`
	Governed   bool      `json:"governed"`
	Jobs       int       `json:"jobs,omitempty"`
	Lean       bool      `json:"lean,omitempty"` // no resident daemons left behind (jm -lean)
	WallSec    float64   `json:"wall_sec"`
	UserSec    float64   `json:"user_sec"`
	SysSec     float64   `json:"sys_sec"`
	CPUPerWall float64   `json:"cpu_per_wall"`
	ExitCode   int       `json:"exit_code"`
	Directive  string    `json:"directive_sha256"`
}

// Dir is where ledgers live.
func Dir(home string) string { return filepath.Join(home, "bench") }

func ledger(home, name string) (string, error) {
	if !store.ValidName(name) {
		return "", fmt.Errorf("invalid benchmark name %q (letters, digits, _ and -; up to 64)", name)
	}
	return filepath.Join(Dir(home), name+".jsonl"), nil
}

// Append adds records to a benchmark's ledger.
func Append(home, name string, recs ...Record) error {
	p, err := ledger(home, name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	for _, r := range recs {
		if err := enc.Encode(r); err != nil {
			f.Close()
			return err
		}
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Load reads a benchmark's ledger, streaming line by line. A corrupt line is skipped and counted,
// so one bad write can't hide the rest of the history.
func Load(home, name string) (recs []Record, bad int, err error) {
	p, err := ledger(home, name)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, fmt.Errorf("no benchmark %q yet (record one with jm bench -name %s -- <command>)", name, name)
	}
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			bad++
			continue
		}
		recs = append(recs, r)
	}
	return recs, bad, sc.Err()
}

// Names lists recorded benchmarks.
func Names(home string) ([]string, error) {
	ents, err := os.ReadDir(Dir(home))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if n, ok := strings.CutSuffix(e.Name(), ".jsonl"); ok && n != "" && !e.IsDir() {
			out = append(out, n)
		}
	}
	return out, nil
}

// Group summarizes the successful runs sharing one label.
type Group struct {
	Label        string  `json:"label"`
	Runs         int     `json:"runs"`
	Failed       int     `json:"failed"`
	MedianWall   float64 `json:"median_wall_sec"`
	MinWall      float64 `json:"min_wall_sec"`
	MaxWall      float64 `json:"max_wall_sec"`
	MedianCPU    float64 `json:"median_cpu_per_wall"`
	Governed     bool    `json:"governed"`
	Jobs         int     `json:"jobs,omitempty"`
	Baseline     bool    `json:"baseline,omitempty"` // the first label with a passing run; others compare to it
	VsFirstPct   float64 `json:"vs_first_pct"`       // median wall change vs the baseline label; negative = faster
	SpreadPct    float64 `json:"spread_pct"`         // (max-min)/median: run-to-run noise
	NoiseWarning bool    `json:"noise_warning,omitempty"`
	// The statistical comparison with the baseline label (internal/stats), for labels that have
	// one. Verdict is faster, slower, equivalent or undecided; VsFirstPct alone is not evidence.
	Verdict   string  `json:"verdict,omitempty"`
	P         float64 `json:"p,omitempty"`
	EffectPct float64 `json:"effect_pct,omitempty"` // on the robust statistic; negative = faster
	LowPct    float64 `json:"low_pct,omitempty"`
	HighPct   float64 `json:"high_pct,omitempty"`
}

// Alpha and MarginPct are the error rate and the "same speed" margin used when labels are compared.
const (
	Alpha     = 0.05
	MarginPct = 2.0
)

// Summarize groups records by label in first-seen order. Failed runs (non-zero exit) are counted
// but excluded from timings: a fast failure is not a speedup.
func Summarize(recs []Record) []Group {
	var order []string
	walls := map[string][]float64{}
	cpus := map[string][]float64{}
	groups := map[string]*Group{}
	for _, r := range recs {
		g, ok := groups[r.Label]
		if !ok {
			g = &Group{Label: r.Label}
			groups[r.Label] = g
			order = append(order, r.Label)
		}
		if r.ExitCode != 0 {
			g.Failed++
			continue
		}
		g.Runs++
		g.Governed, g.Jobs = r.Governed, r.Jobs
		walls[r.Label] = append(walls[r.Label], r.WallSec)
		cpus[r.Label] = append(cpus[r.Label], r.CPUPerWall)
	}
	out := make([]Group, 0, len(order))
	var base float64
	var baseWalls []float64
	haveBase := false
	for _, l := range order {
		g := groups[l]
		if w := walls[l]; len(w) > 0 {
			g.MedianWall = Median(w)
			g.MinWall, g.MaxWall = slices.Min(w), slices.Max(w)
			g.MedianCPU = Median(cpus[l])
			if g.MedianWall > 0 {
				g.SpreadPct = 100 * (g.MaxWall - g.MinWall) / g.MedianWall
			}
			g.NoiseWarning = g.Runs < 3 || g.SpreadPct > 20
			// The baseline is the first label that has a passing run. A first label whose runs all
			// failed has no time to compare against.
			if !haveBase {
				base, haveBase, g.Baseline, baseWalls = g.MedianWall, true, true, w
			} else if base > 0 {
				g.VsFirstPct = 100 * (g.MedianWall - base) / base
				// The newest runs of each label, capped: the test's cost grows with the sample,
				// and a ledger appended to for months must not make every summary (the service
				// reads these each cycle) slow.
				o := stats.Compare(tail(baseWalls, compareRuns), tail(w, compareRuns), Alpha, MarginPct)
				g.Verdict, g.P, g.EffectPct, g.LowPct, g.HighPct = o.Verdict, o.P, o.EffectPct, o.LowPct, o.HighPct
			}
		}
		out = append(out, *g)
	}
	return out
}

const compareRuns = 30

func tail(v []float64, n int) []float64 { return v[max(0, len(v)-n):] }

// Median of a non-empty sample.
func Median(v []float64) float64 {
	s := slices.Clone(v)
	sort.Float64s(s)
	n := len(s)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}
