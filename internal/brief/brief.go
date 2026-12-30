package brief

import (
	"fmt"
	"runtime"
	"strings"
	"time"

	"junkmaxxer/internal/directive"
	"junkmaxxer/internal/planner"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/report"
)

// Report is the full context JunkMaxxer gives an agent: what JM is, what this machine is allowed
// to use (declared policy), and how to optimize work for this device and for low-spec devices.
// Device facts are declared in policy.json; speeds and findings are JunkMaxxer's own measurements.
type Report struct {
	Directive            directive.Info   `json:"directive"` // first, always: what every action must serve
	About                About            `json:"about"`
	Principles           []string         `json:"principles"`
	RootCauseMethod      []string         `json:"root_cause_method"`
	Runtime              Runtime          `json:"runtime"`
	Now                  report.Situation `json:"situation"` // the machine at this moment
	Policy               PolicyInfo       `json:"policy"`
	Device               policy.Device    `json:"device,omitempty"`
	GuidanceThisDevice   []string         `json:"guidance_for_this_device"`
	GuidanceCrappyDevice []string         `json:"guidance_for_crappy_devices"`
	HowToUse             []string         `json:"how_to_use"`
}

type About struct {
	Name    string `json:"name"`
	Purpose string `json:"purpose"`
	Note    string `json:"note"`
}

type Runtime struct {
	Go       string `json:"go"`
	CPUs     int    `json:"cpus"`
	MaxProcs int    `json:"gomaxprocs"`
}

type PolicyInfo struct {
	Found           bool     `json:"found"`
	Path            string   `json:"path"`
	Purpose         string   `json:"purpose,omitempty"`
	RAMBudgetMB     int64    `json:"ram_budget_mb,omitempty"`
	CacheReserveMB  int64    `json:"cache_reserve_mb,omitempty"`
	ScratchBudgetGB int64    `json:"scratch_budget_gb,omitempty"`
	OutputBudgetGB  int64    `json:"output_budget_gb,omitempty"`
	Protect         []string `json:"protect,omitempty"`
	ParallelJobs    int      `json:"parallel_jobs,omitempty"`
	PerJobMB        int64    `json:"per_job_mb_assumed,omitempty"`
	Error           string   `json:"error,omitempty"`
}

func Build(home string, perJobMB int64) Report {
	if perJobMB <= 0 {
		perJobMB = 1536
	}
	r := Report{
		Directive: directive.Get(),
		About: About{
			Name:    "JunkMaxxer (jm)",
			Purpose: directive.Text,
			Note:    "Budgets, protected paths and device facts are declared by the operator in policy.json, not detected. Speeds, findings and job counts are measured by jm (see situation). Measure before/after; do not guess.",
		},
		Principles: []string{
			"Measure first: capture baseline before/after (CPU, RAM/swap, disk, network, thermals, wall-clock). No speed claims without evidence.",
			"Understand root cause, then hit it: identify the mechanism (compute, memory latency/cache miss, RAM pressure->swap thrash, disk I/O wait/seek, network latency/bandwidth/loss, thermal throttling) and fix that cause, not surface symptoms.",
			"Data movement dominates on weak machines: minimize how much data moves, how far (cache/RAM/SSD/HDD/network), and how often (copies, rescans, swap, chatty I/O).",
			"Avoid thrash: RAM exhaustion makes disk become slow RAM. Cap parallelism and working sets.",
			"Protect user/machine work: protected paths and work areas are safe by default; cleanup is dry-run + explicit token; never delete unknown files.",
			"Make changes reversible and document exact commands/impact/rollback.",
		},
		RootCauseMethod: []string{
			"1. Measure symptom (same workload before/after).",
			"2. Name the mechanism: compute-bound, memory-latency/cache-miss, RAM pressure/thrash, disk I/O wait, network latency/bandwidth/loss, or thermal throttling.",
			"3. Explain why this hardware shows it (small RAM, slow HDD seek, low bandwidth, few cores, heat limit, etc.).",
			"4. Apply the fix that targets that mechanism (not a random tweak).",
			"5. Re-measure; keep only measured wins; record rollback.",
		},
		Runtime: Runtime{Go: runtime.Version(), CPUs: runtime.NumCPU(), MaxProcs: runtime.GOMAXPROCS(0)},
		Now:     report.Now(home, time.Now()),
		HowToUse: []string{
			"jm policy init -ram-mb N -scratch-gb N -> create policy.json with this machine's budgets (jm policy show / set / example).",
			"jm probe           -> quick measured numbers: CPU scaling, memory latency, disk write/fsync. Measure, don't guess.",
			"jm tune -name N -- <cmd> -> find the job count this workload really runs fastest at; then jm exec -profile N -- <cmd>.",
			"jm hwtest          -> the full hardware test (operator): prints its plan; -run executes; recommends policy values from measurements.",
			"jm directive       -> the directive (set in stone); every action must serve it.",
			"jm lab profile N / jm lab try N -label L -dir <copy> -> optimize a program for this hardware: measured inefficiencies, then the lab (not you) times each change. Always change a copy.",
			"jm advise N -context / jm advise N -show -> before optimizing a program: everything measured about it plus a survey of its code, and the advice written from that, split into changes for the program in general and settings for this machine only (MCP: jm_advise). Advice is hypotheses; the lab's verdict is the result.",
			"jm report -agent [-since CURSOR] -> the machine's whole state in a compact form for you; pass the cursor back and unchanged sections are omitted (MCP: jm_report).",
			"jm check           -> THE gate for your work: vet + tests + proofs together, signed receipt. Never edit tests or proofs to pass it (they are sealed); INCOMPLETE is not a pass.",
			"jm daemon status   -> what the background service measured and found on this machine; jm evolve list -> what it proposed or changed. Operator-only: jm on/off, jm agent, jm evolve auto.",
			"jm context         -> this full context for the agent (device/policy/guidance).",
			"jm env             -> parallelism/thread-pool caps derived from policy (GOFLAGS -p, MAKEFLAGS, CARGO_BUILD_JOBS, OMP_NUM_THREADS, ...).",
			"jm exec -- <cmd>   -> run a build/test under those caps; full output to a log file, only the tail printed; CPU-vs-waiting diagnosis.",
			"jm once -- <check>  -> the same for a check you may repeat: if it passed on the same files, tools and environment, nothing runs and it says NOT RUN; if another agent runs it right now, you get that result. Report NOT RUN as what it is. Not for builds whose output you need, nor for checks of a network or database (-fresh runs in any case).",
			"jm bench -name N -label before|after -- <cmd> -> record runs; jm bench show N compares median wall time and flags noise.",
			"jm cache           -> caches that take up RAM: leave the OS file cache alone, budget kept daemons (cache_reserve_mb), evict idle ones via jm cache stop; -lean on env/exec/bench leaves no daemons behind.",
			"jm status          -> policy budgets and safe parallel job count.",
			"jm plan <task.json> -> feasibility + blockers/advice + data-movement cost before running.",
			"jm run <task.json> -> run chunked with resume/budget/ownership checks (operator).",
			"jm size [dir]      -> measure directory size; use -max-mb/-max-file-mb budgets.",
			"jm clean           -> dry-run cleanup plan; only disposable JunkMaxxer-owned areas; apply needs -confirm TOKEN.",
			"jm work new/list/keep/disposable -> manage experiment areas (protected by default).",
			"Over MCP: jm_context (this), jm_report (state, then only what changed), jm_advise (before optimizing a program), jm_env (before a build), jm_status, jm_plan, jm_size.",
		},
	}
	r.GuidanceCrappyDevice = crappyDeviceGuidance()

	pol, err := policy.Load(home)
	r.Policy = PolicyInfo{Found: err == nil, Path: policy.Path(home), PerJobMB: perJobMB}
	if err != nil {
		r.Policy.Error = err.Error()
		r.GuidanceThisDevice = []string{
			"No policy.json loaded. Create it first (jm policy example) with real RAM/scratch/output budgets and protected paths.",
			"Until policy exists, do not guess capacity: measure RAM/disk free space and set conservative budgets.",
			"Default to low parallelism (1-2), small working sets, and no destructive cleanup.",
		}
		return r
	}
	r.Policy.Purpose = pol.Purpose
	r.Policy.RAMBudgetMB = pol.RAMBudgetMB
	r.Policy.CacheReserveMB = pol.CacheReserveMB
	r.Policy.ScratchBudgetGB = pol.ScratchBudgetGB
	r.Policy.OutputBudgetGB = pol.OutputBudgetGB
	r.Policy.Protect = pol.Protect
	r.Policy.ParallelJobs = planner.Jobs(pol, perJobMB)
	r.Device = pol.Device
	r.GuidanceThisDevice = guidanceFor(pol, r.Policy.ParallelJobs, perJobMB)
	return r
}

func guidanceFor(p policy.Policy, jobs int, perJobMB int64) []string {
	var g []string
	if p.CacheReserveMB > 0 {
		g = append(g, fmt.Sprintf("Resident caches kept by the operator hold %d MB of the RAM budget; jobs are planned from the remaining %d MB. Don't start more daemons/language servers than that reserve covers (jm cache).", p.CacheReserveMB, p.JobRAMMB()))
	} else {
		g = append(g, "No cache_reserve_mb declared: resident caches (build daemons, language servers, VMs) are assumed to hold none of the RAM budget. If you keep any running, declare their RAM, or run builds with -lean (jm cache).")
	}
	g = append(g, fmt.Sprintf("Declared budgets: RAM %d MB, scratch %d GB, output %d GB. Safe parallel jobs (assuming %d MB/job, %d CPU(s) seen): %d.", p.RAMBudgetMB, p.ScratchBudgetGB, p.OutputBudgetGB, perJobMB, runtime.NumCPU(), jobs))
	if p.Purpose != "" {
		g = append(g, "Machine purpose: "+p.Purpose+". Do not place temp/output/work data in protected locations or where it conflicts with this purpose.")
	}
	if len(p.Protect) > 0 {
		g = append(g, "Protected paths (never write/delete into): "+strings.Join(p.Protect, "; "))
	}
	// RAM / thrash
	switch {
	case p.RAMBudgetMB <= 4096:
		g = append(g, "Low RAM budget (<=4 GB): root cause risk is swap thrash (RAM overflow -> disk becomes slow RAM). Fix by capping concurrency to 1, using smallest chunk/job memory, streaming, and closing other apps. Never run parallel heavy jobs.")
	case p.RAMBudgetMB <= 8192:
		g = append(g, "Tight RAM budget (<=8 GB): keep parallelism low (1-2), avoid loading whole datasets, prefer chunked/streaming work. Watch for swap/page faults.")
	default:
		g = append(g, "RAM budget is moderate/high: still cap parallelism to budget (not CPU count) and avoid unnecessary in-memory copies.")
	}
	// storage
	sk := strings.ToLower(strings.TrimSpace(p.Device.StorageKind))
	switch {
	case strings.Contains(sk, "hdd"):
		g = append(g, "Storage declared as HDD: root cause is seek/IO latency and low random IOPS. Hit it by minimizing random small I/O: sequential scans, larger chunks, avoid extra copies, avoid clean rebuilds, keep hot files local, do not run many parallel disk-heavy jobs.")
	case strings.Contains(sk, "ssd") || strings.Contains(sk, "nvme"):
		g = append(g, "Storage declared as SSD/NVMe: random I/O is better than HDD but still far slower than RAM. Avoid unnecessary copies/writes; keep working set in RAM when possible; keep free space.")
	case sk != "" && sk != "unknown":
		g = append(g, "Storage kind '"+p.Device.StorageKind+"': prefer local fast storage for scratch/output; minimize copies and random I/O.")
	default:
		g = append(g, "Storage kind unknown: assume slow/random I/O is possible. Be conservative: minimize copies, keep data local, prefer sequential/chunked access, measure disk busy/latency.")
	}
	// network
	net := strings.ToLower(strings.TrimSpace(p.Device.Network))
	if net != "" {
		if strings.Contains(net, "slow") || strings.Contains(net, "wifi") || strings.Contains(net, "metered") {
			g = append(g, "Network declared as '"+p.Device.Network+"': root cause is latency/bandwidth/loss. Hit it by caching deps/artifacts, batching requests, resumable downloads, avoiding repeated large transfers, and keeping work local.")
		} else {
			g = append(g, "Network declared as '"+p.Device.Network+"': still avoid unnecessary transfers; cache and batch.")
		}
	}
	// scratch/output
	if p.ScratchBudgetGB <= 20 {
		g = append(g, "Small scratch budget: use chunked tasks with small chunk_mb, prefer split=none when command can read source in place (avoids jm-side copy), and route outputs to a suitable output_dir.")
	}
	if p.OutputBudgetGB > 0 && p.OutputBudgetGB < p.ScratchBudgetGB {
		g = append(g, "Output budget is smaller than scratch: plan output placement carefully; use output_dir on a volume with enough space.")
	}
	g = append(g, "For tasks: run `jm plan` first. If plan shows large jm_copy_bytes, consider split=none or making the command read source directly. Use the smallest safe chunk and concurrency that fits budgets.")
	g = append(g, "For code/builds/tests: run them through `jm exec -- <cmd>` so job counts and thread pools fit the RAM budget and output goes to a log, not your context. Run targeted tests first, reuse caches, avoid clean rebuilds and parallel watchers/indexers.")
	g = append(g, "Before claiming a speedup: `jm bench -name X -label before -- <cmd>`, change one thing, `jm bench -name X -label after -- <cmd>`, then `jm bench show X`.")
	return g
}

func crappyDeviceGuidance() []string {
	return []string{
		"Treat the machine as memory-latency/storage-bound until measured otherwise. CPU speed is rarely the only problem.",
		"Root cause: RAM overflow => swap/pagefile => disk I/O thrash. Fix: cap parallel jobs, bound working sets, stream data, process in chunks, one heavy task at a time.",
		"Root cause: slow HDD/random I/O. Fix: sequential access, fewer files touched, no redundant copies/scans, keep hot working set on fastest local disk, avoid clean rebuilds.",
		"Root cause: extra data movement. Fix: avoid duplicate buffers/files, reuse build/test caches, prefer incremental work, pass paths instead of copying blobs, keep outputs small.",
		"Root cause: caches holding RAM. The OS file cache is reclaimable: leave it, never purge it (purging forces disk re-reads), and judge pressure by AVAILABLE memory, not free. Resident caches (build daemons, language servers, WSL/Docker VMs) are not reclaimable: budget the ones you keep (cache_reserve_mb), use -lean for one-shot runs, evict idle ones with the tool's own stop (jm cache).",
		"Root cause: thermal throttling. Fix: reduce sustained parallel load, improve cooling/power mode (operator action), measure clock/temps before/after.",
		"Root cause: slow/unreliable network. Fix: cache aggressively, batch/resume downloads, avoid chatty protocols, keep large artifacts local.",
		"JunkMaxxer-specific: set policy.json budgets to real safe values; use jm plan before jm run; prefer split=none to avoid jm copy when safe; use chunking to bound peak disk/RAM; use jm clean dry-run+token so cleanup never deletes important work.",
		"Always measure before/after. If a change doesn't hit the measured root cause, roll it back.",
	}
}
