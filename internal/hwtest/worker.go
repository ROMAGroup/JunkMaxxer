package hwtest

// Workers are the synthetic workloads of the hardware test. Each runs in its own process (jm
// re-executes itself), for two reasons. The memory workers can be killed by the OS when they push
// RAM too far, and that must not take the test's records with it. And a separate process is what a
// real build job is, so the governed-vs-raw comparison exercises the same thing jm exec governs.
//
// Every worker writes its results to a file as it goes, one JSON object per line, so the parent
// still has everything recorded up to the moment a worker died.

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"junkmaxxer/internal/probe"
)

const (
	mb       = 1 << 20
	pageSize = 4096
)

// Worker runs one worker subcommand and returns its exit status.
func Worker(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "hwtest worker: missing subcommand (ramp, build, flood, gzip)")
		return 2
	}
	var err error
	switch args[0] {
	case "ramp":
		err = workerRamp(args[1:])
	case "build":
		err = workerBuild(args[1:])
	case "flood":
		err = workerFlood(args[1:], stdout)
	case "gzip":
		err = workerGzip(args[1:])
	default:
		err = fmt.Errorf("unknown worker %q", args[0])
	}
	if err != nil {
		fmt.Fprintln(stderr, "hwtest worker:", err)
		return 1
	}
	return 0
}

// appendJSON appends one JSON line to path and closes the file, so the line survives if the process
// is killed right after.
func appendJSON(path string, v any) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err == nil {
		_, err = f.Write(append(b, '\n'))
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// RampStep is one step of the memory ramp: memory held so far and what touching it cost.
type RampStep struct {
	HeldMB       int     `json:"held_mb"`
	FillMsPerMB  float64 `json:"fill_ms_per_mb"`  // cost of getting new memory from the OS
	TouchNsPerMB float64 `json:"touch_ns_per_mb"` // cost of revisiting everything held
	// RefMsPerMB is the same fill done into memory already held: pure compute, no new pages. The
	// ratio fill/ref is what getting NEW memory costs, with CPU contention divided out.
	RefMsPerMB float64 `json:"ref_ms_per_mb,omitempty"`
	Ratio      float64 `json:"fill_over_ref,omitempty"`
	// KneeAtMB is set with Knee when the knee was found by the sustained-cost rule: the memory
	// held when new memory first became dearer, a few steps before the ramp stopped.
	KneeAtMB int  `json:"knee_at_mb,omitempty"`
	Aborted  bool `json:"touch_aborted,omitempty"`
	Knee     bool `json:"knee,omitempty"`
	Done     bool `json:"done,omitempty"` // last line: the ramp ended on its own
}

// workerRamp finds where memory stops being cheap. It takes memory in steps and holds it. After each
// step it revisits every page it holds. While everything fits in RAM, both costs stay flat. When the
// OS starts pushing pages out to swap/pagefile, getting new memory and revisiting old memory both
// slow down by orders of magnitude: that point is the knee, and the RAM held just before it is what
// this machine could really give one workload at that moment.
//
// There are two signs, because machines differ in how they run out:
//
//   - Sudden (slow swap, or no swap): a revisit pass overruns, or a fill is `factor` times slower.
//   - Gradual (fast swap on an SSD, memory compression): the OS keeps this process's hot pages in
//     RAM and makes room by writing OTHER programs' memory out. Revisits stay fast and each fill is
//     only somewhat slower, so the sudden rule never fires. Run on a 32 GB laptop with an NVMe
//     pagefile (2026-12-21), the first version of this ramp held 31.7 GB "with no sign of
//     swapping" while Windows pushed 21 GB of other programs into the pagefile. The sign that was
//     there: from 7 GB on, new memory cost 1.4x to 4x what it had. So the second rule is: the cost
//     of new memory, relative to the same fill into memory already held, stays above
//     `sustain` times its early level for `sustainSteps` steps in a row.
//
// It is built to stop at the first sign of the knee, not to thrash: a revisit pass is abandoned as
// soon as it overruns, a slow step is confirmed once before it counts, and all memory is released by
// exiting. Memory is filled with incompressible data, because compressible pages get squeezed by
// memory compression (Windows, macOS, zram) and would hide the limit.
func workerRamp(args []string) error {
	fs := flag.NewFlagSet("ramp", flag.ContinueOnError)
	stepMB := fs.Int("step-mb", 256, "memory taken per step")
	maxMB := fs.Int("max-mb", 0, "stop at this much held memory (required)")
	factor := fs.Float64("factor", 4, "a step this many times slower than the baseline is the knee")
	sustain := fs.Float64("sustain", 1.3, "new memory costing this many times its early level, several steps in a row, is the knee")
	out := fs.String("out", "", "file to append steps to (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stepMB < 1 || *maxMB < *stepMB || *factor <= 1 || *out == "" {
		return errors.New("ramp needs -step-mb >= 1, -max-mb >= step, -factor > 1 and -out")
	}
	debug.SetGCPercent(-1) // nothing here is garbage; GC work would only add noise
	const baselineSteps = 3
	var held [][]byte
	var fills, touches, ratios []float64
	ref := make([]byte, min(*stepMB, 16)*mb)
	probe.Fill(ref, 5) // make it resident before it is used as the yardstick
	for len(held)**stepMB+*stepMB <= *maxMB {
		t := time.Now()
		buf := make([]byte, *stepMB*mb)
		probe.Fill(buf, uint64(len(held))+11)
		held = append(held, buf)
		step := RampStep{HeldMB: len(held) * *stepMB}
		step.FillMsPerMB = float64(time.Since(t).Microseconds()) / 1000 / float64(*stepMB)
		t = time.Now()
		probe.Fill(ref, uint64(len(held))+11)
		step.RefMsPerMB = float64(time.Since(t).Microseconds()) / 1000 / float64(len(ref)/mb)
		if step.RefMsPerMB > 0 {
			step.Ratio = step.FillMsPerMB / step.RefMsPerMB
		}

		budget := time.Duration(0) // no limit while the baseline is being measured
		if len(touches) >= baselineSteps {
			base := median(touches[:baselineSteps])
			budget = max(time.Duration(base**factor*float64(step.HeldMB)), 250*time.Millisecond)
		}
		ns, aborted := touch(held, budget)
		step.TouchNsPerMB, step.Aborted = ns/float64(step.HeldMB), aborted

		if len(fills) >= baselineSteps {
			slowFill := step.FillMsPerMB > median(fills[:baselineSteps])**factor
			if aborted {
				step.Knee = true
			} else if slowFill {
				// One slow step can be another program's burst. Revisit once more: under real
				// memory pressure the second pass is slow too.
				_, again := touch(held, budget)
				step.Knee = again
			}
		}
		fills, touches = append(fills, step.FillMsPerMB), append(touches, step.TouchNsPerMB)
		if step.Ratio > 0 {
			ratios = append(ratios, step.Ratio)
			if !step.Knee && gradualKnee(ratios, *sustain) {
				step.Knee = true
				step.KneeAtMB = step.HeldMB - (sustainSteps-1)**stepMB
			}
		}
		if err := appendJSON(*out, step); err != nil {
			return err
		}
		if step.Knee {
			return nil
		}
	}
	return appendJSON(*out, RampStep{HeldMB: len(held) * *stepMB, Done: true})
}

// The gradual-knee rule looks at the first sustainBase steps for what new memory normally costs,
// and needs sustainSteps steps in a row above that.
const sustainBase, sustainSteps = 6, 3

// gradualKnee reports whether the newest sustainSteps ratios are all more than factor times the
// early level. Called after every step, it first turns true on the last step of the first streak.
func gradualKnee(ratios []float64, factor float64) bool {
	if len(ratios) < sustainBase+sustainSteps {
		return false
	}
	limit := median(ratios[:sustainBase]) * factor
	for _, r := range ratios[len(ratios)-sustainSteps:] {
		if r <= limit {
			return false
		}
	}
	return true
}

// touch reads one byte in every page of every buffer, and reports the time taken. With a budget it
// gives up as soon as the budget is spent.
func touch(held [][]byte, budget time.Duration) (ns float64, aborted bool) {
	start := time.Now()
	var sum byte
	for _, buf := range held {
		for off := 0; off < len(buf); off += pageSize * 256 { // check the clock once per MiB
			end := min(off+pageSize*256, len(buf))
			for i := off; i < end; i += pageSize {
				sum += buf[i]
			}
			if budget > 0 && time.Since(start) > budget {
				return float64(time.Since(start).Nanoseconds()), true
			}
		}
	}
	_ = sum
	return float64(time.Since(start).Nanoseconds()), false
}

func median(v []float64) float64 {
	s := slices.Clone(v)
	slices.Sort(s)
	return s[len(s)/2]
}

// BuildResult is one synthetic build.
type BuildResult struct {
	Units   int     `json:"units"`
	UnitMB  int     `json:"unit_mb"`
	Jobs    int     `json:"jobs"`
	PeakMB  int     `json:"peak_mb"` // jobs x unit: what the run holds at once
	WallSec float64 `json:"wall_sec"`
}

// workerBuild is a stand-in for a parallel build. It does a fixed amount of work (units), jobs at a
// time. Each job holds unit-mb of memory and works over all of it, the way a compiler or test
// worker holds and walks its heap. The work is the same whatever the job count, so two runs differ
// only in how many jobs ran at once: the thing jm exec governs.
func workerBuild(args []string) error {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	units := fs.Int("units", 0, "units of work in total (required)")
	unitMB := fs.Int("unit-mb", 0, "memory one job holds (required)")
	jobs := fs.Int("jobs", 1, "jobs running at once")
	passes := fs.Int("passes", 4, "passes over its memory that one unit of work makes")
	out := fs.String("out", "", "file to write the result to (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *units < 1 || *unitMB < 1 || *jobs < 1 || *passes < 1 || *out == "" {
		return errors.New("build needs -units, -unit-mb, -jobs, -passes >= 1 and -out")
	}
	work := make(chan int)
	var wg sync.WaitGroup
	start := time.Now()
	for j := range *jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, *unitMB*mb) // one heap per job, reused: peak is exactly jobs x unit
			probe.Fill(buf, uint64(j)+101)
			for range work {
				for range *passes {
					var sum byte
					for i := 0; i < len(buf); i += 64 { // read every cache line
						sum += buf[i]
					}
					for i := 0; i < len(buf); i += pageSize { // dirty every page: it must be written out to be evicted
						buf[i] = sum
					}
				}
			}
		}()
	}
	for u := range *units {
		work <- u
	}
	close(work)
	wg.Wait()
	return appendJSON(*out, BuildResult{Units: *units, UnitMB: *unitMB, Jobs: *jobs, PeakMB: *jobs * *unitMB, WallSec: time.Since(start).Seconds()})
}

// workerFlood prints the given volume of text lines, like a very verbose build.
func workerFlood(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("flood", flag.ContinueOnError)
	sizeMB := fs.Int("mb", 0, "megabytes of output (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *sizeMB < 1 {
		return errors.New("flood needs -mb >= 1")
	}
	w := bufio.NewWriterSize(stdout, 64<<10)
	line := []byte("[compile] pkg/module/file.go:123: note: this line stands in for verbose build output ........\n")
	for written := 0; written < *sizeMB*mb; written += len(line) {
		if _, err := w.Write(line); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintln(w, "flood: done")
	if err != nil {
		return err
	}
	return w.Flush()
}

// workerGzip compresses every file under in into out. It is the chunk command of the task phase.
func workerGzip(args []string) error {
	if len(args) != 2 {
		return errors.New("gzip needs <in-dir> <out-dir>")
	}
	in, out := args[0], args[1]
	return filepath.WalkDir(in, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(in, p)
		if err != nil {
			return err
		}
		return gzipFile(p, filepath.Join(out, rel+".gz"))
	})
}

func gzipFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	r, err := os.Open(src)
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := os.Create(dst)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(w)
	_, err = io.Copy(zw, r)
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	return err
}
