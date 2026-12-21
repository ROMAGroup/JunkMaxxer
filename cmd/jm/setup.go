package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"

	"junkmaxxer/internal/control"
	"junkmaxxer/internal/hwtest"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/store"
)

// cmdSetup is the one command for a new machine: measure it, write the policy from what was
// measured, start the background service and say what was chosen. It asks for the one fact it
// has no portable way to measure (how much RAM is installed) and guesses nothing else.
func cmdSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	ramGB := fs.Float64("ram-gb", 0, "RAM installed in this machine, in GB (required the first time; the one thing jm cannot measure)")
	scratchGB := fs.Int64("scratch-gb", 0, "disk space jm tasks may use for working files (default 20 on a new machine)")
	dir := fs.String("dir", "", "folder on the disk you work on, for the disk measurement (default: the OS temp dir)")
	thermal := fs.Bool("thermal", false, "also load every core for two minutes to check for heat throttling")
	noPressure := fs.Bool("no-pressure", false, "skip the memory measurement (the RAM budget is then half the installed RAM, unmeasured)")
	noService := fs.Bool("no-service", false, "do not install or start the background service")
	apply := fs.Bool("apply", false, "do it (without this, only the plan is printed)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	pol, perr := policy.Load(home)
	fresh := errors.Is(perr, policy.ErrMissing)
	if perr != nil && !fresh {
		return fmt.Errorf("%w\nfix or remove that file, then run setup again", perr)
	}
	if *ramGB > 0 {
		pol.Device.RAMTotalMB = int64(*ramGB * 1024)
	}
	if pol.Device.RAMTotalMB <= 0 {
		return errors.New("tell setup how much RAM this machine has: jm setup -ram-gb N\n(it is the one fact jm has no portable way to measure; everything else is measured)")
	}
	if pol.Device.RAMTotalMB < 512 || pol.Device.RAMTotalMB > 4<<20 {
		return errors.New("-ram-gb looks wrong: it is the installed RAM in gigabytes (for example 8)")
	}
	if *scratchGB > 0 {
		pol.ScratchBudgetGB = *scratchGB
	} else if pol.ScratchBudgetGB <= 0 {
		pol.ScratchBudgetGB = 20
	}
	if fresh || pol.RAMBudgetMB <= 0 {
		pol.RAMBudgetMB = max(pol.Device.RAMTotalMB/2, 256) // provisional; replaced by the measurement
	}
	if pol.CacheReserveMB >= pol.RAMBudgetMB {
		pol.CacheReserveMB = 0
	}
	pol.Device.OS, pol.Device.Arch, pol.Device.CPUCores = runtime.GOOS, runtime.GOARCH, runtime.NumCPU()
	if *dir == "" {
		*dir = os.TempDir()
	}
	only := []string{"cpu", "memory", "disk"}
	if *thermal {
		only = append(only, "thermal")
	}
	if !*noPressure {
		only = append(only, "ramknee")
	}

	fmt.Printf("JunkMaxxer setup for this machine (%d logical CPUs, %d MB RAM installed)\n\n", runtime.NumCPU(), pol.Device.RAMTotalMB)
	fmt.Printf("  1. measure: %s", strings.Join(only, ", "))
	if !*noPressure {
		fmt.Print("\n     the memory measurement takes RAM in steps until getting more starts to cost;\n     it stops there (seconds), but the machine may hesitate briefly")
	}
	fmt.Printf("\n  2. write %s with the measured RAM budget, scratch %d GB\n", policy.Path(home), pol.ScratchBudgetGB)
	if *noService {
		fmt.Println("  3. (background service not installed: -no-service)")
	} else {
		fmt.Println("  3. install the background service for your user, start it, and switch JunkMaxxer on")
		fmt.Println("     (the agent and automatic changes stay off until you turn them on)")
	}
	if !*apply {
		fmt.Println("\nNothing was changed. Add -apply to do it. Undo afterwards: jm off, jm daemon uninstall -apply, and delete the policy file.")
		return nil
	}

	// 1. Measure, inside a provisional policy.
	if _, err := policy.Save(home, pol); err != nil {
		return err
	}
	pol, err = policy.Load(home)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	fmt.Println()
	rep, runErr := hwtest.Run(hwtest.Config{Home: home, Policy: pol, Scale: "standard", Dir: *dir, AllowPressure: !*noPressure,
		Only: only, WorkerArgv: []string{exe, "hwtest-worker"}, Log: os.Stderr})
	if rep.ID == "" {
		return fmt.Errorf("the measurement did not run: %w", runErr)
	}

	// 2. The policy, from what was measured.
	chosen := "half the installed RAM (not measured)"
	if rec := rep.Recommend.RAMBudgetMB; rec > 0 {
		pol.RAMBudgetMB = min(rec, pol.Device.RAMTotalMB)
		chosen = "measured: " + strings.Join(rep.Recommend.Basis[:min(1, len(rep.Recommend.Basis))], "")
	}
	if pol.CacheReserveMB >= pol.RAMBudgetMB {
		pol.CacheReserveMB = 0
	}
	if pol.Purpose == "" {
		pol.Purpose = "set up by jm setup; RAM budget from the hardware test " + rep.ID
	}
	if _, err := policy.Save(home, pol); err != nil {
		return err
	}

	// 3. The service.
	serviceLine := "not installed (-no-service)"
	if !*noService {
		if err := cmdDaemon([]string{"install", "-apply"}); err != nil {
			serviceLine = "NOT installed: " + err.Error()
		} else if _, _, err := editControl(func(c *control.Control) error { c.Enabled = true; return nil }); err != nil {
			serviceLine = "installed, but could not be switched on: " + err.Error()
		} else {
			serviceLine = "installed, running, JunkMaxxer on (agent off, automatic changes off)"
		}
	}

	fmt.Println("\n== What setup chose ==")
	fmt.Printf("  RAM budget      %d MB   (%s)\n", pol.RAMBudgetMB, chosen)
	fmt.Printf("  parallel jobs   %s\n", jobsLine(pol, rep))
	fmt.Printf("  scratch budget  %d GB   (declared, not measured: jm policy set -scratch-gb N)\n", pol.ScratchBudgetGB)
	if rep.Recommend.Storage != "" {
		fmt.Printf("  disk            %s\n", rep.Recommend.Storage)
	}
	fmt.Printf("  service         %s\n", serviceLine)
	for _, f := range rep.Findings {
		fmt.Println("  -", f)
	}
	fmt.Println("\nNext, when you want them:")
	fmt.Println("  jm report                          everything about this machine in one view")
	fmt.Println("  jm exec -- <build or test>         run work under the measured limits")
	fmt.Println("  jm tune -name N -- <command>       measure the job count one workload really wants")
	fmt.Println("  jm evolve canary -- <command>      a benchmark that lets the service judge its own changes")
	fmt.Println("  jm agent on / jm evolve auto on    let a model propose, and the service apply, corrections")
	if runErr != nil {
		return fmt.Errorf("setup finished, but a measurement phase failed: %w", runErr)
	}
	return nil
}

func jobsLine(pol policy.Policy, rep hwtest.Report) string {
	byRAM := pol.JobRAMMB() / 1536
	s := fmt.Sprintf("%d at the default 1536 MB each (pass -per-job-mb for smaller jobs)", max(byRAM, 1))
	if rep.Recommend.MaxUseful > 0 {
		s += fmt.Sprintf("; beyond %d CPU-bound jobs more add little", rep.Recommend.MaxUseful)
	}
	return s
}
