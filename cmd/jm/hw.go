package main

// Measurement commands: probe (quick, safe numbers), tune (find the job count a workload really
// wants), hwtest (the full hardware test), and policy init/set/show.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"junkmaxxer/internal/bench"
	"junkmaxxer/internal/directive"
	"junkmaxxer/internal/govern"
	"junkmaxxer/internal/hwtest"
	"junkmaxxer/internal/meter"
	"junkmaxxer/internal/planner"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/probe"
	"junkmaxxer/internal/share"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/tune"
)

func cmdVersion(_ []string) error {
	fmt.Printf("jm %s  %s/%s  %s  directive sha256 %s\n", version, runtime.GOOS, runtime.GOARCH, runtime.Version(), directive.Hash()[:12])
	return nil
}

const version = "0.3.0"

func cmdProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	dir := fs.String("dir", "", "folder whose disk to measure (default: the OS temp dir)")
	memMB := fs.Int("mem-mb", 64, "memory the memory probe uses")
	diskMB := fs.Int("disk-mb", 64, "data the disk probe writes, then removes")
	asJSON := fs.Bool("json", false, "print machine-readable JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		*dir = os.TempDir()
	}
	cpu := probe.CPUScale(time.Second)
	mem, err := probe.Memory(*memMB)
	if err != nil {
		return err
	}
	disk, err := probe.Disk(*dir, *diskMB, 16)
	if err != nil {
		return fmt.Errorf("disk probe in %s: %w", *dir, err)
	}
	if *asJSON {
		return printJSON(map[string]any{"cpu": cpu, "memory": mem, "disk": disk})
	}
	fmt.Printf("cpu:    %.0f MB/s on 1 thread, %.0f MB/s on %d: %.1fx scaling (%.0f%% of perfect)\n", cpu.SingleMBs, cpu.AllMBs, cpu.Threads, cpu.Scaling, 100*cpu.Efficiency)
	fmt.Printf("memory: %.1f GB/s copy; random access %.0f ns, %.0fx a streamed one (over %d MB)\n", mem.SeqGBs, mem.RandomNs, mem.RandomVsSeq, mem.MB)
	fmt.Printf("disk:   %.0f MB/s write, fsync %.1f ms median / %.1f ms p95  (%s)\n", disk.WriteMBs, disk.FsyncMedianMs, disk.FsyncP95Ms, disk.Dir)
	fmt.Println("        " + disk.Hint)
	fmt.Println("a quick look only: 1s of CPU, small sizes. For thermals, the RAM limit and governed-vs-raw, run jm hwtest.")
	return nil
}

func cmdHwtest(args []string) error {
	fs := flag.NewFlagSet("hwtest", flag.ContinueOnError)
	scale := fs.String("scale", "standard", "smoke (seconds), standard (about 10 min) or full (about 30 min)")
	dir := fs.String("dir", "", "folder on the disk to test; a work folder is created in it and removed (default: the OS temp dir)")
	allow := fs.Bool("allow-pressure", false, "also run the phases that push memory until the OS starts swapping (the machine will slow down briefly)")
	maxMB := fs.Int64("pressure-max-mb", 0, "most memory the pressure phases may hold (default: device.ram_total_mb from policy, else ram_budget_mb)")
	unitMB := fs.Int("unit-mb", 0, "RAM one synthetic build job holds (default: by scale)")
	only := fs.String("only", "", "comma-separated phases to run: "+strings.Join(hwtest.PhaseNames, ","))
	run := fs.Bool("run", false, "run the test; without it, only the plan is printed")
	asJSON := fs.Bool("json", false, "print the plan or report as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	pol, err := policy.Load(home)
	if err != nil {
		return fmt.Errorf("%w\nthe hardware test runs inside the budgets you declare; create a policy first: jm policy init -ram-mb <MB> -scratch-gb <GB>", err)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if *dir == "" {
		*dir = os.TempDir()
	}
	cfg := hwtest.Config{Home: home, Policy: pol, Scale: *scale, Dir: *dir, AllowPressure: *allow,
		PressureMaxMB: *maxMB, UnitMB: *unitMB, WorkerArgv: []string{exe, "hwtest-worker"}, Log: os.Stderr}
	for _, o := range strings.Split(*only, ",") {
		if o = strings.TrimSpace(o); o != "" {
			cfg.Only = append(cfg.Only, o)
		}
	}
	phases, err := hwtest.Plan(cfg)
	if err != nil {
		return err
	}
	if !*run {
		if *asJSON {
			return printJSON(phases)
		}
		printHwPlan(cfg, phases)
		return nil
	}
	rep, runErr := hwtest.Run(cfg)
	if rep.ID == "" {
		return runErr
	}
	if *asJSON {
		if err := printJSON(rep); err != nil {
			return err
		}
		return runErr
	}
	fmt.Println()
	fmt.Print(hwtest.Markdown(rep))
	fmt.Printf("\nreport: %s\n", filepath.Join(rep.ReportDir, "report.md"))
	return runErr
}

func printHwPlan(cfg hwtest.Config, phases []hwtest.Phase) {
	fmt.Printf("hardware test plan: scale=%s, work folder under %s\n", cfg.Scale, cfg.Dir)
	fmt.Printf("policy: ram_budget_mb=%d cache_reserve_mb=%d scratch_budget_gb=%d\n\n", cfg.Policy.RAMBudgetMB, cfg.Policy.CacheReserveMB, cfg.Policy.ScratchBudgetGB)
	var total float64
	var peakRAM, peakDisk int64
	for _, p := range phases {
		state := "run "
		if p.Skip != "" {
			state = "skip"
		} else {
			total += p.EstSec
			peakRAM, peakDisk = max(peakRAM, p.RAMMB), max(peakDisk, p.DiskMB)
		}
		fmt.Printf("%s  %-9s %-22s ~%-6s RAM %6d MB  disk %5d MB\n", state, p.Name, "("+p.Measures+")",
			time.Duration(p.EstSec*float64(time.Second)).Round(time.Second), p.RAMMB, p.DiskMB)
		fmt.Printf("      %s\n", p.Does)
		if p.Skip != "" {
			fmt.Printf("      skipped: %s\n", p.Skip)
		}
	}
	fmt.Printf("\nestimated %s; peak RAM %d MB, peak disk %d MB (removed afterwards)\n", time.Duration(total*float64(time.Second)).Round(time.Second), peakRAM, peakDisk)
	fmt.Println("nothing was run. Add -run to run this plan. Close nothing special first: run it with your usual programs open,")
	fmt.Println("so the numbers describe the machine as agents will really find it. See HARDWARE_TEST.md.")
}

// cmdHwtestWorker is the hidden entry point the hardware test re-executes jm with.
func cmdHwtestWorker(args []string) error {
	if code := hwtest.Worker(args, os.Stdout, os.Stderr); code != 0 {
		return exitCode(code)
	}
	return nil
}

func cmdTune(args []string) error {
	if len(args) > 0 && args[0] == "show" {
		if len(args) != 2 {
			return errors.New("usage: jm tune show NAME")
		}
		home, err := store.Home()
		if err != nil {
			return err
		}
		p, err := tune.Load(home, args[1])
		if err != nil {
			return err
		}
		printProfile(p)
		return nil
	}
	fs := flag.NewFlagSet("tune", flag.ContinueOnError)
	wait := fs.Duration("wait", share.DefaultWait, "how long to wait for RAM that other governed commands hold, before giving up")
	name := fs.String("name", "", "profile name (required): use it later with -profile NAME")
	perJobMB := fs.Int64("per-job-mb", govern.DefaultPerJobMB, "RAM one job of this workload needs; with the RAM budget it sets the highest job count tried")
	maxJobs := fs.Int("max-jobs", 0, "highest job count to try (default: what the RAM budget allows at -per-job-mb)")
	n := fs.Int("n", 2, "runs per job count; the fastest counts")
	timeout := fs.Duration("timeout", 0, "limit for one run (default: 5x the best time so far, once there is one)")
	lean := fs.Bool("lean", false, "leave no build daemons resident between runs")
	if err := fs.Parse(args); err != nil {
		return err
	}
	argv := fs.Args()
	if *name == "" || len(argv) == 0 || *n < 1 {
		return errors.New("usage: jm tune -name NAME [-per-job-mb M] [-max-jobs J] [-n 2] -- <command> [args...]\n       jm tune show NAME")
	}
	if !store.ValidName(*name) {
		return fmt.Errorf("invalid profile name %q", *name)
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	pol, err := policy.Load(home)
	if err != nil {
		return fmt.Errorf("%w\ntune raises the job count step by step and needs a RAM budget to know where to stop", err)
	}
	limit := planner.Jobs(pol, *perJobMB)
	if *maxJobs > 0 {
		if *maxJobs > limit {
			fmt.Printf("note: -max-jobs %d is above the %d the RAM budget allows at %d MB/job; the sweep stops by itself if the workload falls over\n", *maxJobs, limit, *perJobMB)
		}
		limit = *maxJobs
	}
	cands := tune.Candidates(limit)
	fmt.Printf("tuning %q: trying jobs %v, %d run(s) each\n", *name, cands, *n)

	// The sweep holds the RAM of its largest step: other work would blur what it measures.
	lease, err := share.Acquire(context.Background(), home, share.Ask{What: share.Name(argv), Want: limit, Least: limit, PerJobMB: *perJobMB,
		BudgetMB: pol.JobRAMMB(), Wait: *wait, Note: func(s string) { fmt.Fprintln(os.Stderr, "jm:", s) }})
	if err != nil {
		fmt.Println("note: the RAM ledger could not be used:", err)
	}
	defer lease.Release()
	if lease != nil && lease.Late {
		return errNoRoom
	}

	measure := func(jobs int, best float64) (float64, bool, error) {
		plan := govern.Build(&pol, nil, govern.Options{Jobs: jobs, PerJobMB: *perJobMB, Lean: *lean}, os.Environ())
		limitRun := *timeout
		if limitRun == 0 && best > 0 {
			limitRun = max(time.Duration(5*best*float64(time.Second)), 30*time.Second)
		}
		fastest := 0.0
		for i := 1; i <= *n; i++ {
			logPath, err := defaultLog("tune-" + *name)
			if err != nil {
				return 0, false, err
			}
			r, err := meter.Run(argv, meter.Options{LogPath: logPath, Env: append(plan.Env(), lease.Env()...), Timeout: limitRun, TailLines: 10})
			if err != nil {
				return 0, false, err
			}
			rec := bench.Record{Time: r.Start, Label: fmt.Sprintf("jobs=%d", jobs), Argv: argv, Dir: r.Dir, Governed: true, Jobs: jobs,
				WallSec: r.WallSec, UserSec: r.UserSec, SysSec: r.SysSec, CPUPerWall: r.CPUPerWall, ExitCode: r.ExitCode, Directive: directive.Hash(), Lean: *lean}
			if r.TimedOut {
				rec.ExitCode = 124
			}
			if err := bench.Append(home, *name, rec); err != nil {
				return 0, false, err
			}
			if r.ExitCode != 0 || r.TimedOut {
				fmt.Printf("  jobs=%-3d run %d: FAILED (exit %d, timed out %v); output in %s\n", jobs, i, r.ExitCode, r.TimedOut, r.LogPath)
				return r.WallSec, false, nil
			}
			_ = os.Remove(logPath) // a passing run's log is noise; failures keep theirs
			fmt.Printf("  jobs=%-3d run %d: %.2fs\n", jobs, i, r.WallSec)
			if fastest == 0 || r.WallSec < fastest {
				fastest = r.WallSec
			}
		}
		return fastest, true, nil
	}
	trials, why, err := tune.Sweep(cands, measure)
	if err != nil {
		return err
	}
	for i := range trials {
		trials[i].Runs = *n
	}
	best, ok := tune.Best(trials)
	if !ok {
		return errors.New("no job count ran the command successfully; nothing was saved. Check that the command passes on its own")
	}
	p := tune.Profile{Name: *name, Argv: argv, Jobs: best.Jobs, WallSec: best.WallSec, PerJobMB: *perJobMB, CPUs: runtime.NumCPU(),
		Trials: trials, Time: time.Now().UTC(), Directive: directive.Hash(), StoppedOn: why}
	if err := tune.Save(home, p); err != nil {
		return err
	}
	fmt.Println()
	printProfile(p)
	if best.WallSec < 2 {
		fmt.Printf("warning: the best run took %.2fs. Differences between job counts at that length are mostly noise; tune a workload that runs for several seconds\n", best.WallSec)
	}
	fmt.Printf("saved. Use it: jm exec -profile %s -- <command>   (every run is also in: jm bench show %s)\n", *name, *name)
	return nil
}

func printProfile(p tune.Profile) {
	fmt.Printf("profile %s: %d job(s), %.2fs  (%s)\n", p.Name, p.Jobs, p.WallSec, strings.Join(p.Argv, " "))
	for _, t := range p.Trials {
		mark := ""
		switch {
		case t.Failed:
			mark = "  failed"
		case t.Jobs == p.Jobs:
			mark = "  <- chosen"
		}
		fmt.Printf("  jobs=%-3d %8.2fs%s\n", t.Jobs, t.WallSec, mark)
	}
	fmt.Printf("  stopped: %s\n", p.StoppedOn)
	fmt.Printf("  measured %s on %d CPUs; re-tune after a hardware, toolchain or workload change\n", p.Time.Format("2006-01-02"), p.CPUs)
}

// policyFlags are the fields jm policy init/set can write.
type policyFlags struct {
	ram, reserve, scratch, output *int64
	purpose, protect              *string
	devName, storage, network     *string
	ramTotal                      *int64
}

func addPolicyFlags(fs *flag.FlagSet) policyFlags {
	return policyFlags{
		ram:      fs.Int64("ram-mb", 0, "ram_budget_mb: the most RAM jobs may plan to use"),
		reserve:  fs.Int64("cache-reserve-mb", -1, "cache_reserve_mb: RAM held by daemons/language servers you keep running"),
		scratch:  fs.Int64("scratch-gb", 0, "scratch_budget_gb: the most working disk space a task may hold"),
		output:   fs.Int64("output-gb", -1, "output_budget_gb: the most output space when a task uses output_dir"),
		purpose:  fs.String("purpose", "", "what this machine is for"),
		protect:  fs.String("protect", "", "comma-separated absolute paths that must never be written to or deleted (replaces the list)"),
		devName:  fs.String("device", "", "device.name"),
		ramTotal: fs.Int64("ram-total-mb", 0, "device.ram_total_mb: installed RAM (the hardware test's pressure ceiling)"),
		storage:  fs.String("storage", "", "device.storage_kind: hdd, ssd, nvme, mixed or unknown"),
		network:  fs.String("network", "", "device.network, e.g. 'slow wifi'"),
	}
}

// apply overlays the flags that were given onto p.
func (f policyFlags) apply(p *policy.Policy) {
	if *f.ram > 0 {
		p.RAMBudgetMB = *f.ram
	}
	if *f.reserve >= 0 {
		p.CacheReserveMB = *f.reserve
	}
	if *f.scratch > 0 {
		p.ScratchBudgetGB = *f.scratch
	}
	if *f.output >= 0 {
		p.OutputBudgetGB = *f.output
	}
	if *f.purpose != "" {
		p.Purpose = *f.purpose
	}
	if *f.protect != "" {
		p.Protect = nil
		for _, s := range strings.Split(*f.protect, ",") {
			if s = strings.TrimSpace(s); s != "" {
				p.Protect = append(p.Protect, s)
			}
		}
	}
	if *f.devName != "" {
		p.Device.Name = *f.devName
	}
	if *f.ramTotal > 0 {
		p.Device.RAMTotalMB = *f.ramTotal
	}
	if *f.storage != "" {
		p.Device.StorageKind = *f.storage
	}
	if *f.network != "" {
		p.Device.Network = *f.network
	}
}

func cmdPolicy(args []string) error {
	const usage = "usage: jm policy example | show | init -ram-mb N -scratch-gb N [flags] | set [flags]"
	if len(args) == 0 {
		return errors.New(usage)
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	switch args[0] {
	case "example":
		fmt.Print(policy.Example())
		return nil
	case "show":
		p, err := policy.Load(home)
		if err != nil {
			return err
		}
		fmt.Println("policy:", policy.Path(home))
		if err := printJSON(p); err != nil {
			return err
		}
		fmt.Printf("jobs at %d MB each: %d  (RAM left for jobs: %d MB)\n", govern.DefaultPerJobMB, planner.Jobs(p, govern.DefaultPerJobMB), p.JobRAMMB())
		return nil
	case "init", "set":
		fs := flag.NewFlagSet("policy "+args[0], flag.ContinueOnError)
		f := addPolicyFlags(fs)
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		var p policy.Policy
		existing, loadErr := policy.Load(home)
		if args[0] == "init" {
			if loadErr == nil {
				return fmt.Errorf("%s already exists; change it with jm policy set", policy.Path(home))
			}
			if !errors.Is(loadErr, policy.ErrMissing) {
				return fmt.Errorf("%w\nfix or remove that file first", loadErr)
			}
			if *f.ram <= 0 || *f.scratch <= 0 {
				return errors.New("jm policy init needs -ram-mb and -scratch-gb: JunkMaxxer does not guess them.\nmeasure first (see WORKSTATION_PLAYBOOK.md 0.1), start low, then let jm hwtest tell you how far the budget can go")
			}
			p.Device.CPUCores = runtime.NumCPU()
			p.Device.OS, p.Device.Arch = runtime.GOOS, runtime.GOARCH
		} else {
			if loadErr != nil {
				return loadErr
			}
			p = existing
		}
		f.apply(&p)
		backup, err := policy.Save(home, p)
		if err != nil {
			return err
		}
		fmt.Println("wrote", policy.Path(home))
		if backup != "" {
			fmt.Printf("previous policy kept at %s (rollback: copy it back over policy.json)\n", backup)
		}
		fmt.Printf("ram_budget_mb=%d cache_reserve_mb=%d scratch_budget_gb=%d output_budget_gb=%d -> %d job(s) at %d MB each\n",
			p.RAMBudgetMB, p.CacheReserveMB, p.ScratchBudgetGB, p.OutputBudgetGB, planner.Jobs(p, govern.DefaultPerJobMB), govern.DefaultPerJobMB)
		return nil
	}
	return errors.New(usage)
}
