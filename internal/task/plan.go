package task

import (
	"fmt"
	"math"
)

// Verdict is the feasibility decision. Blockers mean the task can't run on this device as described.
// Notes are facts about the plan. Advice says what would change the answer.
type Verdict struct {
	Feasible       bool     `json:"feasible"`
	Blockers       []string `json:"blockers"`
	Notes          []string `json:"notes"`
	Advice         []string `json:"advice,omitempty"`
	Chunks         int      `json:"chunks"`
	InputBytes     int64    `json:"input_bytes"`
	LargestChunk   int64    `json:"largest_chunk_bytes"`
	OutputBytes    int64    `json:"output_bytes"`
	PerChunkDisk   int64    `json:"per_chunk_disk_bytes"`
	Concurrency    int      `json:"concurrency"`
	EstimatedHours float64  `json:"estimated_hours,omitempty"`
	JMCopyBytes    int64    `json:"jm_copy_bytes,omitempty"` // input bytes jm copies into scratch (extra data movement)
}

// Plan decides whether m can run on h, given the measured inventory. It never runs anything.
func Plan(m Manifest, inv Inventory, h Host) Verdict {
	v := Verdict{Chunks: inv.Chunks, InputBytes: inv.Bytes, LargestChunk: inv.LargestChunk}
	if inv.Chunks == 0 {
		v.Blockers = append(v.Blockers, "source contains no data")
		return v
	}
	v.OutputBytes = int64(float64(inv.Bytes) * m.OutputRatio)
	if v.OutputBytes < 0 { // float-to-int overflow: treat as larger than any budget
		v.OutputBytes = math.MaxInt64
	}

	// Working space one running chunk holds is its input copy. Split none reads the input in place,
	// so it holds none. Outputs are not per-chunk working space: they stay, and the whole output
	// total is budgeted once below (inside the scratch budget, or in the output budget when
	// output_dir is set). Counting a chunk's output here as well would count it twice and refuse
	// tasks that fit.
	perChunkIn := inv.LargestChunk
	if m.Split == "none" {
		perChunkIn = 0
	}
	v.PerChunkDisk = perChunkIn
	if m.Split != "none" {
		v.JMCopyBytes = inv.Bytes
	}

	if m.MemMB > h.RAMBudgetMB {
		v.Blockers = append(v.Blockers, fmt.Sprintf("each job needs %s of RAM and the policy allows %s", human(m.MemMB*MB), human(h.RAMBudgetMB*MB)))
		v.Advice = append(v.Advice, "raise ram_budget_mb in policy.json only if that RAM really is free; splitting the work cannot lower per-job memory")
	}

	scratchBudget := h.ScratchBudget
	sharedOutputs := m.OutputDir == ""
	outBudget := scratchBudget
	if !sharedOutputs {
		outBudget = h.OutputBudget
	}
	if v.OutputBytes > outBudget {
		where := "in the scratch budget"
		if !sharedOutputs {
			where = "in the output budget"
		}
		v.Blockers = append(v.Blockers, fmt.Sprintf("outputs total %s but the policy allows %s %s", human(v.OutputBytes), human(max(outBudget, 0)), where))
		if sharedOutputs {
			v.Advice = append(v.Advice, "set output_dir to a location with its own budget, or lower output_ratio if outputs really are smaller")
		} else {
			v.Advice = append(v.Advice, "raise output_budget_gb in policy.json, or lower output_ratio")
		}
	} else {
		workBudget := scratchBudget
		if sharedOutputs {
			workBudget = scratchBudget - v.OutputBytes
		}
		if v.PerChunkDisk > 0 && v.PerChunkDisk > workBudget {
			v.Blockers = append(v.Blockers, fmt.Sprintf("one chunk's input copy needs %s of working space but only %s is left after outputs", human(v.PerChunkDisk), human(max(workBudget, 0))))
			if m.Split != "none" && workBudget >= MB {
				v.Advice = append(v.Advice, fmt.Sprintf("use chunk_mb of at most %d", workBudget/MB))
			}
		}
		v.Concurrency = h.Jobs
		if v.Concurrency > inv.Chunks {
			v.Concurrency = inv.Chunks
		}
		if v.PerChunkDisk > 0 && workBudget > 0 {
			v.Concurrency = min(v.Concurrency, int(workBudget/v.PerChunkDisk))
		}
		v.Concurrency = max(v.Concurrency, 1)
	}

	if v.Concurrency == 0 {
		v.Concurrency = 1
	}
	if m.ThroughputMBs > 0 && inv.Bytes > 0 {
		v.EstimatedHours = float64(inv.Bytes) / (m.ThroughputMBs * float64(MB) * float64(v.Concurrency)) / 3600
		if m.DeadlineHours > 0 && v.EstimatedHours > m.DeadlineHours {
			v.Blockers = append(v.Blockers, fmt.Sprintf("estimated %.1f h at %d parallel jobs, deadline is %.1f h", v.EstimatedHours, v.Concurrency, m.DeadlineHours))
			v.Advice = append(v.Advice, "extend the deadline, or run on a faster machine; more parallel jobs only help if RAM and CPU allow")
		}
	} else {
		v.Notes = append(v.Notes, "no throughput_mb_s declared, so run time is not estimated")
	}

	if m.Split == "none" {
		v.Notes = append(v.Notes, "split none: input is read in place (no jm copy); temporary files the command writes are not counted")
	} else {
		v.Notes = append(v.Notes, fmt.Sprintf("%d chunks of up to %s, %d in parallel, peak input copies %s, outputs about %s in total", inv.Chunks, human(inv.LargestChunk), v.Concurrency, human(v.PerChunkDisk*int64(v.Concurrency)), human(v.OutputBytes)))
		v.Notes = append(v.Notes, fmt.Sprintf("data movement: jm copies about %s of input into scratch (plus command reads/writes); use split=none or point the command at source to avoid the copy", human(v.JMCopyBytes)))
	}

	v.Feasible = len(v.Blockers) == 0
	return v
}

// Human formats a byte count for people.
func Human(n int64) string { return human(n) }

func human(n int64) string {
	switch {
	case n >= GB:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(GB))
	case n >= MB:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(MB))
	}
	return fmt.Sprintf("%d B", n)
}
