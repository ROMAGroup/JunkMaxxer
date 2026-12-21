package main

// jm cache: maintain caches that take up RAM. Read-only by default; the only action is a
// token-confirmed stop through a tool's own official stop command.

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"junkmaxxer/internal/cache"
	"junkmaxxer/internal/meter"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/store"
)

const cachePrinciples = `Cache maintenance (RAM):
  1. OS file cache (standby list / page cache) is reclaimable. Leave it alone; never purge it.
     Purging only forces the next build to re-read from disk. Judge pressure by AVAILABLE memory, not free.
  2. Resident caches (build daemons, language servers, WSL/Docker VMs) are NOT reclaimable. Count the
     ones you keep in policy cache_reserve_mb (jobs are planned from what's left), shorten their idle
     lifetimes, and evict the idle ones.
  3. Evict only with the tool's own stop command (jm cache stop), never by killing a process.
     Eviction makes the next run cold. Measure keep vs lean: jm bench -label keep ... / -lean -label lean ...`

func cmdCache(args []string) error {
	if len(args) > 0 && args[0] == "stop" {
		return cacheStop(args[1:])
	}
	fs := flag.NewFlagSet("cache", flag.ContinueOnError)
	all := fs.Bool("all", false, "show every known cache, not only those whose tool is installed")
	asJSON := fs.Bool("json", false, "print machine-readable JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	entries := cache.Installed()
	if !*all {
		var keep []cache.Entry
		for _, e := range entries {
			if e.Installed {
				keep = append(keep, e)
			}
		}
		entries = keep
	}
	reserve := cacheReserveLine()
	if *asJSON {
		return printJSON(map[string]any{"principles": strings.Split(cachePrinciples, "\n"), "policy": reserve, "caches": entries})
	}
	fmt.Println(cachePrinciples)
	fmt.Println()
	fmt.Println("policy:", reserve)
	for _, e := range entries {
		fmt.Println()
		state := ""
		if e.Tool != "" {
			state = " (" + e.Tool + " found on PATH)"
			if !e.Installed {
				state = " (" + e.Tool + " not on PATH)"
			}
		}
		fmt.Printf("[%s] %s%s\n", e.Kind, e.Name, state)
		fmt.Println("  holds:    ", e.Holds)
		fmt.Println("  why RAM:  ", e.Mechanism)
		fmt.Println("  lifetime: ", e.Lifetime)
		if e.Lean != "" {
			fmt.Println("  lean:     ", e.Lean)
		}
		fmt.Println("  maintain: ", e.Maintain)
		fmt.Println("  measure:  ", e.Measure)
		if len(e.Stop) > 0 {
			fmt.Printf("  evict:     jm cache stop %s   (runs: %s; dry run first)\n", e.Name, strings.Join(e.Stop, " "))
			fmt.Println("  cost:     ", e.StopCost)
		}
		fmt.Println("  rollback: ", e.Rollback)
	}
	if !*all {
		fmt.Println("\n(-all shows caches for tools not found on PATH)")
	}
	return nil
}

func cacheReserveLine() string {
	home, err := store.Home()
	if err != nil {
		return err.Error()
	}
	p, err := policy.Load(home)
	if err != nil {
		return "no usable policy.json (" + err.Error() + ")"
	}
	return fmt.Sprintf("ram_budget_mb=%d cache_reserve_mb=%d -> %d MB left for jobs", p.RAMBudgetMB, p.CacheReserveMB, p.JobRAMMB())
}

func cacheStop(args []string) error {
	fs := flag.NewFlagSet("cache stop", flag.ContinueOnError)
	dir := fs.String("dir", ".", "directory to run the stop command in (the workspace, for per-workspace servers)")
	confirm := fs.String("confirm", "", "token from the dry run; required to actually stop")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: jm cache stop [-dir D] [-confirm TOKEN] <name>")
	}
	e, ok := cache.Find(fs.Arg(0))
	if !ok {
		return fmt.Errorf("unknown cache %q (jm cache -all lists them)", fs.Arg(0))
	}
	if len(e.Stop) == 0 {
		return fmt.Errorf("%s has no automated stop: %s", e.Name, e.Maintain)
	}
	abs, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	token := cache.StopToken(e, abs)
	if *confirm == "" {
		fmt.Printf("would run: %s\n  in:   %s\n  cost: %s\n", strings.Join(e.Stop, " "), abs, e.StopCost)
		fmt.Printf("nothing was stopped. Re-run with -confirm %s to run exactly this.\n", token)
		return nil
	}
	if *confirm != token {
		return fmt.Errorf("token does not match this action (expected for %s in %s: run the dry run again); nothing was stopped", e.Name, abs)
	}
	logPath, err := defaultLog("cache-stop-" + e.Name)
	if err != nil {
		return err
	}
	r, err := meter.Run(e.Stop, meter.Options{Dir: abs, LogPath: logPath, TailLines: 10})
	if err != nil {
		return err
	}
	for _, l := range r.Tail {
		fmt.Println(l)
	}
	fmt.Fprintf(os.Stdout, "%s: exit=%d in %.2fs (log %s)\n", strings.Join(e.Stop, " "), r.ExitCode, r.WallSec, r.LogPath)
	if r.ExitCode != 0 {
		return exitCode(r.ExitCode)
	}
	return nil
}
