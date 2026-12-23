package main

import (
	"flag"
	"fmt"
	"time"

	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/share"
	"junkmaxxer/internal/store"
)

func cmdShare(args []string) error {
	fs := flag.NewFlagSet("share", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print machine-readable JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	pol, err := policy.Load(home)
	if err != nil {
		return err
	}
	es, err := share.List(home)
	if err != nil {
		return err
	}
	var held int64
	for _, e := range es {
		held += e.MB
	}
	if *asJSON {
		return printJSON(map[string]any{"budget_mb": pol.JobRAMMB(), "held_mb": held, "commands": append([]share.Entry{}, es...)})
	}
	fmt.Printf("%d of %d MB of the RAM budget are taken\n", held, pol.JobRAMMB())
	for _, e := range es {
		state := fmt.Sprintf("%d job(s), %d MB", e.Jobs, e.MB)
		if e.Waiting {
			state = fmt.Sprintf("waiting, wants %d job(s)", e.Jobs)
		}
		fmt.Printf("  %-24s pid %-7d %s, for %s\n", e.What, e.PID, state, time.Since(e.Since).Round(time.Second))
	}
	return nil
}
