package report

import (
	"math"
	"time"
)

// fixtureNow is fixed so renderings are reproducible.
var fixtureNow = time.Date(2026, 12, 21, 14, 32, 0, 0, time.UTC)

// fixture is a machine that has used everything: a declared low-spec laptop with the service
// watching, a slowdown in progress, a journal, a hardware test, benchmarks, a tune profile, a lab
// target and a check receipt. It is built by hand, not read from disk, so the rendering tests do not
// depend on any other package's file format.
func fixture() Snapshot {
	now := fixtureNow
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	at := func(d time.Duration) *time.Time { t := ago(d); return &t }

	// 48 samples, five minutes apart: steady, then the CPU sags while fsync climbs.
	cpu, fs := make([]float64, 48), make([]float64, 48)
	for i := range cpu {
		cpu[i] = 806 + 14*math.Sin(float64(i)/3)
		fs[i] = 1.8 + 0.3*math.Cos(float64(i)/4)
		if i >= 40 {
			cpu[i] -= float64(i-39) * 21
			fs[i] += float64(i-39) * 0.9
		}
	}

	s := Snapshot{
		Time:      now,
		Home:      `C:\Users\op\AppData\Roaming\junkmaxxer`,
		Directive: "9f2c1a7b5d3e4f60718293a4b5c6d7e8f9011223344556677889900aabbccdde",
		Switches: Switches{Enabled: true, Agent: true, AgentMayRun: true, Provider: "subscription", IntervalSec: 300,
			Canary: true, MaxCallsPerDay: 4, Calls24h: 2,
			Throttle: &Throttle{JobsPct: 50, Until: now.Add(12 * time.Minute), Why: "one-core speed is 21% below this machine's median"}},
		Service: Service{Known: true, Alive: true, PID: 4242, State: "watching", Started: at(26 * time.Hour), Heartbeat: at(12 * time.Second),
			Cycles: 312, Proposer: "agent",
			Findings: []Finding{
				{Kind: "cpu-slow", Severity: "warn", Summary: "one-core speed is 21% below this machine's median for 3 samples in a row",
					Cause: "thermal throttling or another program taking the core"},
				{Kind: "bench-regressed", Subject: "gotest", Severity: "warn", Summary: "label after-cache is 12% slower than before",
					Cause: "the change made the workload slower on this machine"},
				{Kind: "cache-unreserved", Severity: "info", Summary: "tools that keep resident caches are installed (gradle, sccache) but cache_reserve_mb is 0",
					Cause: "a running build daemon holds RAM that jobs are also being planned into"},
			},
			Log: []string{
				"2026-12-21 14:20:01 cycle 310: 812 MB/s, fsync 1.9 ms, 1 finding",
				"2026-12-21 14:25:01 cycle 311: 701 MB/s, fsync 6.2 ms, 2 findings",
				"2026-12-21 14:30:01 cycle 312: 638 MB/s, fsync 9.0 ms, 3 findings; throttle-jobs applied",
			}},
		Policy: &Policy{Purpose: "agent build box", RAMBudgetMB: 6144, CacheReserveMB: 1024, JobRAMMB: 5120, ScratchBudgetGB: 40, OutputBudgetGB: 80, Protected: 2,
			Device: Device{Name: "thinkpad-t440", OS: "windows", Arch: "amd64", CPUCores: 4, RAMTotalMB: 8192, StorageKind: "hdd", StorageGB: 500, Network: "slow wifi"}},
		Watch: Watch{Samples: 288, First: at(4 * time.Hour), Last: at(2 * time.Minute), CPU: NewSeries(cpu), Fsync: NewSeries(fs)},
		Corrections: Corrections{Entries: 14, Verified: 14,
			Counts: map[string]int{"proposed": 3, "applied": 5, "kept": 1, "rolled-back": 1, "refused": 2},
			Recent: []Correction{
				{Time: ago(2 * time.Minute), ID: "a1b2c3d4", Action: "throttle-jobs", Params: map[string]int64{"minutes": 15, "pct": 50}, Source: "agent", Class: "self", Status: "applied", Finding: "cpu-slow"},
				{Time: ago(3 * time.Hour), ID: "0f9e8d7c", Action: "set-ram-budget", Params: map[string]int64{"mb": 5600}, Source: "rule", Class: "measured", Status: "proposed", Finding: "ram-budget-high", Detail: "automatic changes are off"},
				{Time: ago(26 * time.Hour), ID: "55aa66bb", Action: "set-cache-reserve", Params: map[string]int64{"mb": 1024}, Source: "agent", Class: "canary", Status: "kept", Finding: "cache-unreserved", BeforeMs: 41200, AfterMs: 37800},
				{Time: ago(50 * time.Hour), ID: "77cc88dd", Action: "set-interval", Params: map[string]int64{"sec": 30}, Source: "agent", Class: "self", Status: "refused", Finding: "cpu-slow", Detail: "sec must be between 60 and 3600"},
			}},
		Hwtest: &Hwtest{ID: "20261221-101500-ab12cd34", Scale: "standard", Started: ago(4*time.Hour + 17*time.Minute), Finished: ago(4 * time.Hour), CPUs: 4,
			Platform: "windows/amd64", Pressure: true,
			Phases: []Phase{
				{Name: "cpu", Status: "ok", Seconds: 6.4, Key: []Metric{{"1-thread", 812.4, "MB/s"}, {"all", 2710, "MB/s"}, {"efficiency", 0.834, ""}}},
				{Name: "thermal", Status: "ok", Seconds: 121.2, Key: []Metric{{"start", 2705, "MB/s"}, {"end", 2190, "MB/s"}, {"decay", 19.04, "%"}}},
				{Name: "memory", Status: "ok", Seconds: 9.8, Key: []Metric{{"copy", 4.21, "GB/s"}, {"miss", 96.3, "ns"}, {"miss/seq", 61.5, "x"}}},
				{Name: "disk", Status: "ok", Seconds: 31.7, Key: []Metric{{"write", 71.9, "MB/s"}, {"fsync", 11.82, "ms"}, {"fsync-p95", 48.6, "ms"}}},
				{Name: "ramknee", Status: "ok", Seconds: 412.5, Key: []Metric{{"held", 7000, "MB"}, {"knee", 7250, "MB"}}},
				{Name: "oversub", Status: "ok", Seconds: 388.1, Key: []Metric{{"governed", 61.3, "s"}, {"ungoverned", 318.7, "s"}, {"ungoverned-vs", 419.9, "%"}}},
				{Name: "logflood", Status: "ok", Seconds: 14.9, Key: []Metric{{"rate", 17.2, "MB/s"}}},
				{Name: "chunk", Status: "failed", Seconds: 35.4, Key: []Metric{{"rate", 7.2, "MB/s"}, {"run", 35.4, "s"}}, Error: "scratch budget reached at chunk 9 of 16"},
			},
			Findings: []string{
				"Sustained all-core load decays 19%: this machine throttles. Long builds run at the end-of-run speed, not the first-minute speed.",
				"Memory stops being cheap at about 7250 MB held. Past that the OS pages, and each new MB costs 40x more.",
				"Ungoverned (4 jobs) took 5.2x as long as governed (2 jobs): governing pays for itself on this machine.",
			},
			Recommend: Recommend{RAMBudgetMB: 5600, MaxUseful: 3, Storage: "hdd",
				Basis: []string{"ram_budget_mb = 80% of 7000 MB held without pressure", "fsync median 11.8 ms: a spinning disk"}}},
		Tune: []Tune{
			{Name: "gotest", Jobs: 3, WallSec: 38.42, PerJobMB: 1536, CPUs: 4, Time: ago(27 * time.Hour), StoppedOn: "two job counts in a row were slower than the best"},
			{Name: "webpack", Jobs: 2, WallSec: 96.1, PerJobMB: 2048, CPUs: 4, Time: ago(72 * time.Hour), StoppedOn: "tried every job count the budget allows"},
		},
		Bench: []Bench{
			{Name: "gotest", Runs: 17, Groups: []BenchGroup{
				{Label: "before", Runs: 5, MedianWall: 42.13, Baseline: true},
				{Label: "after-cache", Runs: 5, MedianWall: 47.25, VsFirstPct: 12.15},
				{Label: "jobs=3", Runs: 5, MedianWall: 38.42, VsFirstPct: -8.81},
				{Label: "lean", Runs: 1, Failed: 1, MedianWall: 55.02, VsFirstPct: 30.6, Noisy: true},
			}},
			{Name: "webpack", Runs: 6, Groups: []BenchGroup{
				{Label: "before", Runs: 3, MedianWall: 118.4, Baseline: true},
				{Label: "jobs=2", Runs: 3, MedianWall: 96.1, VsFirstPct: -18.83},
			}},
		},
		Lab: []LabTarget{{Name: "parser", Dir: `C:\work\parser`, Run: []string{"go", "test", "-run", "TestCorpus", "./..."},
			Profiled: at(25 * time.Hour), WarmSec: 12.31, ColdSec: 20.14, SpreadPct: 8.2,
			Inefficiencies: []Inefficiency{
				{Kind: "idle-cores", Summary: "about 1.2 of 4 cores are busy: most of the run is one thread"},
				{Kind: "cold-start", Summary: "the first run takes 1.6x the warm time: caches are being rebuilt"},
			},
			Experiments: 9,
			Recent: []Experiment{
				{Time: ago(2 * time.Hour), Label: "pool-buffers", Verdict: "faster", DeltaPct: -18.24, Runs: 6, SpentSec: 74.3},
				{Time: ago(3 * time.Hour), Label: "parallel-walk", Verdict: "broken", Runs: 1, SpentSec: 13.9},
				{Time: ago(5 * time.Hour), Label: "bigger-readbuf", Verdict: "no-difference", DeltaPct: 0.61, Runs: 8, SpentSec: 101.2},
				{Time: ago(26 * time.Hour), Label: "mmap-input", Verdict: "slower", DeltaPct: 9.42, Runs: 6, SpentSec: 81.7},
			}}},
		Gate: &Gate{ID: "20261221-122900-ee01ff02", Time: ago(2*time.Hour + 3*time.Minute), Repo: "JunkMaxxer", Verdict: "INCOMPLETE", Sealed: true, WallSec: 41.2, SerialSec: 88.04,
			Checks: []Check{
				{Name: "seal", Status: "pass", Seconds: 0.21, Summary: "61 files match the seal"},
				{Name: "vet", Status: "pass", Seconds: 9.87, Summary: "go vet ./... is clean"},
				{Name: "tests", Status: "pass", Seconds: 41.02, Summary: "412 passed, 0 failed, 2 skipped in 31 packages"},
				{Name: "proofs", Status: "unchecked", Seconds: 0.01, Summary: "lake is not installed"},
			}},
	}
	s.Derive()
	return s
}
