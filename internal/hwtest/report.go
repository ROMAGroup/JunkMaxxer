package hwtest

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"junkmaxxer/internal/probe"
)

// analyze turns phase data into findings and a recommended policy. Every statement names the
// number it rests on, and says what the measurement can't show.
func analyze(rep *Report) {
	add := func(format string, a ...any) { rep.Findings = append(rep.Findings, fmt.Sprintf(format, a...)) }
	rec := &rep.Recommend
	for _, p := range rep.Phases {
		if p.Status == "failed" {
			add("%s: FAILED: %s", p.Name, p.Error)
			continue
		}
		if p.Status != "ok" {
			continue
		}
		switch d := p.Data.(type) {
		case probe.CPUResult:
			add("compute: %.0f MB/s on one thread, %.0f MB/s on all %d: %.1fx scaling (%.0f%% of perfect)", d.SingleMBs, d.AllMBs, d.Threads, d.Scaling, 100*d.Efficiency)
			rec.MaxUseful = max(int(math.Round(d.Scaling)), 1)
			if d.Efficiency < 0.6 {
				add("compute: beyond about %d CPU-bound jobs, more jobs add little on this machine (shared cores, slower efficiency cores, or a power/heat limit). RAM permitting, %d is the useful ceiling", rec.MaxUseful, rec.MaxUseful)
				rec.Basis = append(rec.Basis, fmt.Sprintf("max useful jobs %d from all-core scaling of %.1fx", rec.MaxUseful, d.Scaling))
			}
		case probe.SustainResult:
			switch {
			case d.Seconds < 60:
				add("thermal: %.0fs is too short for heat to build up; no conclusion (use -scale standard or full)", d.Seconds)
			case d.DecayPct > 10:
				add("thermal: all-core throughput fell %.0f%% over %.0fs (%.0f -> %.0f MB/s): sustained load is being throttled. Long builds run at the lower rate; fewer parallel jobs, a performance power mode, or better cooling address the cause", d.DecayPct, d.Seconds, d.FirstMBs, d.LastMBs)
			default:
				add("thermal: all-core throughput held over %.0fs (%.0f -> %.0f MB/s, %.0f%% change): no throttling seen at this duration", d.Seconds, d.FirstMBs, d.LastMBs, -d.DecayPct)
			}
		case probe.MemResult:
			add("memory: %.1f GB/s sequential copy; a random access over %d MB costs %.0f ns, %.0fx a streamed one. Work that chases pointers through a large heap pays that on every miss", d.SeqGBs, d.MB, d.RandomNs, d.RandomVsSeq)
		case probe.DiskResult:
			add("disk (%s): %.0f MB/s sequential write, fsync median %.1f ms (p95 %.1f ms): %s", d.Dir, d.WriteMBs, d.FsyncMedianMs, d.FsyncP95Ms, d.Hint)
			rec.Storage = fmt.Sprintf("%.0f MB/s write, %.1f ms fsync", d.WriteMBs, d.FsyncMedianMs)
		case RampResult:
			for _, n := range p.Notes {
				add("ram: %s", n)
			}
			switch {
			case d.KneeMB > 0:
				rec.RAMBudgetMB = floor256(float64(d.LastGoodMB) * 0.8)
				rec.Basis = append(rec.Basis, fmt.Sprintf("ram_budget_mb %d = 80%% of the %d MB held before memory pressure began", rec.RAMBudgetMB, d.LastGoodMB))
			case d.Killed:
				rec.RAMBudgetMB = floor256(float64(d.LastGoodMB) * 0.7)
				rec.Basis = append(rec.Basis, fmt.Sprintf("ram_budget_mb %d = 70%% of the %d MB held before the worker was killed", rec.RAMBudgetMB, d.LastGoodMB))
			case d.ReachedMax && int64(d.LastGoodMB) > rep.Policy.RAMBudgetMB:
				rec.RAMBudgetMB = floor256(float64(d.LastGoodMB) * 0.8)
				rec.Basis = append(rec.Basis, fmt.Sprintf("ram_budget_mb could rise to %d (80%% of %d MB held without pressure); the true limit was not reached", rec.RAMBudgetMB, d.LastGoodMB))
			}
			if rec.RAMBudgetMB > 0 {
				rec.Basis = append(rec.Basis, "the RAM figure is what was free while this test ran, with whatever else was open; run it with the usual programs open")
			}
		case OversubResult, FloodResult, ChunkResult:
			for _, n := range p.Notes {
				add("%s: %s", p.Name, n)
			}
			if f, ok := d.(FloodResult); ok {
				add("logflood: %d MB of output took %.1fs (%.0f MB/s) and left a %d KB log plus the tail: verbose output costs time even when it is thrown away", f.OutputMB, f.WallSec, f.MBs, f.LogBytes>>10)
			}
		}
	}
	if len(rec.Basis) == 0 {
		rec.Basis = []string{"no change recommended from this run (pressure phases off, too short, or nothing out of line)"}
	}
}

func floor256(mb float64) int64 { return max(int64(mb)/256*256, 256) }

// Markdown renders the report for people, in the shape BASELINE.md asks for.
func Markdown(rep Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# JunkMaxxer hardware test %s\n\n", rep.ID)
	fmt.Fprintf(&b, "- **Scale:** %s (pressure phases %s)\n", rep.Scale, map[bool]string{true: "on", false: "off"}[rep.Pressure])
	fmt.Fprintf(&b, "- **When:** %s, took %s\n", rep.Started.Format("2006-01-02 15:04 UTC"), rep.Finished.Sub(rep.Started).Round(1e9))
	fmt.Fprintf(&b, "- **Machine:** %s, %d logical CPUs, %s\n", rep.Platform, rep.CPUs, rep.Go)
	d := rep.Policy.Device
	if d.Name != "" || d.RAMTotalMB > 0 || d.StorageKind != "" {
		fmt.Fprintf(&b, "- **Declared device:** %s, %d MB RAM, storage %s\n", d.Name, d.RAMTotalMB, d.StorageKind)
	}
	fmt.Fprintf(&b, "- **Policy tested:** ram_budget_mb=%d cache_reserve_mb=%d scratch_budget_gb=%d\n", rep.Policy.RAMBudgetMB, rep.Policy.CacheReserveMB, rep.Policy.ScratchBudgetGB)
	fmt.Fprintf(&b, "- **Work folder (disk under test):** %s\n", rep.WorkDir)
	fmt.Fprintf(&b, "- **Directive:** sha256 %s\n\n", rep.Directive)

	b.WriteString("## Phases\n\n| Phase | Status | Seconds | Result |\n|---|---|---:|---|\n")
	for _, p := range rep.Phases {
		fmt.Fprintf(&b, "| %s | %s | %.1f | %s |\n", p.Name, p.Status, p.Seconds, cell(p))
	}
	b.WriteString("\n## Findings\n\n")
	for _, f := range rep.Findings {
		fmt.Fprintf(&b, "- %s\n", f)
	}
	b.WriteString("\n## Recommended policy\n\n")
	for _, s := range rep.Recommend.Basis {
		fmt.Fprintf(&b, "- %s\n", s)
	}
	if rep.Recommend.RAMBudgetMB > 0 {
		fmt.Fprintf(&b, "\nApply with: `jm policy set -ram-mb %d` (rollback: `jm policy set -ram-mb %d`)\n", rep.Recommend.RAMBudgetMB, rep.Policy.RAMBudgetMB)
	}
	b.WriteString("\nRaw data: `report.json` and `phases.jsonl` beside this file. Copy the tables into `BASELINE.md`.\n")
	return b.String()
}

// cell is the one-line result of a phase for the table.
func cell(p PhaseResult) string {
	if p.Status == "failed" {
		return p.Error
	}
	if p.Status != "ok" {
		return strings.Join(p.Notes, "; ")
	}
	switch d := p.Data.(type) {
	case probe.CPUResult:
		return fmt.Sprintf("%.0f MB/s x1, %.0f MB/s x%d, scaling %.1fx", d.SingleMBs, d.AllMBs, d.Threads, d.Scaling)
	case probe.SustainResult:
		return fmt.Sprintf("%.0f -> %.0f MB/s, decay %.0f%%", d.FirstMBs, d.LastMBs, d.DecayPct)
	case probe.MemResult:
		return fmt.Sprintf("%.1f GB/s copy, random %.0f ns (%.0fx sequential)", d.SeqGBs, d.RandomNs, d.RandomVsSeq)
	case probe.DiskResult:
		return fmt.Sprintf("write %.0f MB/s, fsync %.1f ms median / %.1f ms p95", d.WriteMBs, d.FsyncMedianMs, d.FsyncP95Ms)
	case RampResult:
		return fmt.Sprintf("last good %d MB, knee %d MB, reached max %v, killed %v", d.LastGoodMB, d.KneeMB, d.ReachedMax, d.Killed)
	case OversubResult:
		if !d.RawFinished {
			return fmt.Sprintf("governed %.1fs (%d jobs); ungoverned (%d jobs) stopped after %.0fs", d.Governed.WallSec, d.Governed.Jobs, d.Raw.Jobs, d.RawTimeoutS)
		}
		return fmt.Sprintf("governed %.1fs (%d jobs), ungoverned %.1fs (%d jobs): %+.0f%%", d.Governed.WallSec, d.Governed.Jobs, d.Raw.WallSec, d.Raw.Jobs, d.RawVsGovPct)
	case FloodResult:
		return fmt.Sprintf("%d MB at %.0f MB/s, log %d KB, tail ok %v", d.OutputMB, d.MBs, d.LogBytes>>10, d.TailOK)
	case ChunkResult:
		if !d.Feasible {
			return "refused: " + strings.Join(d.Blockers, "; ")
		}
		return fmt.Sprintf("%d MB, %d chunks, %.1f MB/s, resume %.2fs", d.InputMB, d.Chunks, d.MBs, d.ResumeSec)
	}
	b, _ := json.Marshal(p.Data)
	return string(b)
}
