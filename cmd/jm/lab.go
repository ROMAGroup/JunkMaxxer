package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"junkmaxxer/internal/advise"
	"junkmaxxer/internal/agent"
	"junkmaxxer/internal/control"
	"junkmaxxer/internal/judge"
	"junkmaxxer/internal/lab"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/store"
)

type multi []string

func (m *multi) String() string     { return strings.Join(*m, " ") }
func (m *multi) Set(s string) error { *m = append(*m, s); return nil }

func printLabProfile(p lab.Profile) {
	fmt.Printf("target %s on %d CPUs (%d runs spent)\n", p.Target, p.CPUs, p.Runs)
	fmt.Printf("  first run %.2fs, then %.2fs median (spread %.0f%%), CPU busy %.1f cores\n", p.ColdSec, p.WarmSec, p.SpreadPct, p.CPUPerWall)
	if p.DetectablePct > 0 {
		fmt.Printf("  an experiment here should catch speed-ups of about %.0f%% or more (rough, from these runs)\n", p.DetectablePct)
	}
	if p.OneThreadSec > 0 {
		fmt.Printf("  held to one thread: %.2fs\n", p.OneThreadSec)
	}
	if len(p.Inefficiencies) == 0 {
		fmt.Println("  no inefficiency found by these measurements")
	}
	for _, in := range p.Inefficiencies {
		fmt.Printf("\n  [%s] %s\n    why: %s\n", in.Kind, in.Summary, in.Mechanism)
		for _, t := range in.Try {
			fmt.Println("    try:", t)
		}
	}
	for _, n := range p.Notes {
		fmt.Println("\n  note:", n)
	}
}

func printResult(r lab.Result) {
	d := r.Decision
	basis := "mean of each side's faster half"
	if d.BestRun {
		basis = "each side's fastest run (timings have a slow tail)"
	}
	switch d.Verdict {
	case lab.Broken:
		fmt.Printf("%s: BROKEN: %s (%d command(s), %.1fs)\n", r.Variant.Label, r.Reason, r.Runs, r.SpentSec)
		return
	case lab.Faster, lab.Slower:
		fmt.Printf("%s: %s %+.1f%%  (95%% interval %+.1f%% to %+.1f%%, p=%.4f)\n", r.Variant.Label, strings.ToUpper(d.Verdict), d.DeltaPct, d.LowPct, d.HighPct, d.P)
	case lab.NoDifference:
		fmt.Printf("%s: NO DIFFERENCE: shown to be within the target's margin either way (estimate %+.1f%%)\n", r.Variant.Label, d.DeltaPct)
	default:
		fmt.Printf("%s: INCONCLUSIVE after %d runs a side: estimate %+.1f%%, but anything from %+.1f%% to %+.1f%% fits the runs (p=%.2f)\n", r.Variant.Label, d.N, d.DeltaPct, d.LowPct, d.HighPct, d.P)
		fmt.Println("  not a pass and not a fail: the machine's noise hides an effect this size. More runs (jm lab add ... -max-runs N) or a quieter machine would settle it.")
	}
	fmt.Printf("  baseline %v\n  variant  %v\n", rounded(r.BaseSec), rounded(r.VariantSec))
	fmt.Printf("  compared on %s; false-positive rate of the whole experiment at most %.0f%%\n", basis, d.Alpha*100)
	fmt.Printf("  cost: %d command(s), %.1fs; %d baseline run(s) reused\n", r.Runs, r.SpentSec, r.BaselineReuse)
}

func rounded(v []float64) []string {
	out := make([]string, len(v))
	for i, x := range v {
		out[i] = fmt.Sprintf("%.2f", x)
	}
	return out
}

func cmdLab(args []string) error {
	home, err := store.Home()
	if err != nil {
		return err
	}
	if len(args) == 0 {
		args = []string{"list"}
	}
	l, err := judge.Lab(home)
	if err != nil {
		return err
	}
	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("lab add", flag.ContinueOnError)
		name := fs.String("name", "", "target name (required)")
		dir := fs.String("dir", ".", "the program's folder; the baseline runs here")
		build := fs.String("build", "", "command run once in a variant's folder before timing it (space-separated)")
		check := fs.String("check", "", "command that must exit 0 on a variant for it to count (space-separated)")
		same := fs.Bool("same-output", false, "a variant must print exactly what the baseline prints")
		timeout := fs.Int("timeout", 600, "seconds allowed for one command")
		maxRuns := fs.Int("max-runs", 10, "most timed runs a side in one experiment (5..80); more runs can see smaller effects")
		alpha := fs.Float64("alpha", 0.05, "chance, over a whole experiment, of calling a difference that is not there")
		margin := fs.Float64("margin", 2, "percent: a variant shown to be within this of the baseline is \"no difference\"")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		t := lab.Target{Name: *name, Dir: *dir, Run: fs.Args(), Build: strings.Fields(*build), Check: strings.Fields(*check), SameOutput: *same, TimeoutSec: *timeout, MaxRuns: *maxRuns, Alpha: *alpha, MarginPct: *margin}
		var protect []string
		if p, perr := policy.Load(home); perr == nil {
			protect = p.Protect
		}
		if err := lab.Save(home, protect, t); err != nil {
			return err
		}
		fmt.Printf("target %q saved. Next: jm lab profile %s\n", *name, *name)
		return nil
	case "list":
		names := lab.Names(home)
		if len(names) == 0 {
			fmt.Println("no targets. Define one: jm lab add -name N -dir D [-check \"cmd\"] [-same-output] -- <the workload command>")
			return nil
		}
		for _, n := range names {
			t, err := lab.Load(home, n)
			if err != nil {
				continue
			}
			h, _, _ := lab.History(home, n)
			fmt.Printf("%-16s %s   (%s)   %d experiment(s)\n", n, strings.Join(t.Run, " "), t.Dir, len(h))
		}
		return nil
	case "profile", "try", "history", "plan":
		if len(args) < 2 {
			return fmt.Errorf("usage: jm lab %s <target> ...", args[0])
		}
		t, err := lab.Load(home, args[1])
		if err != nil {
			return err
		}
		switch args[0] {
		case "profile":
			fs := flag.NewFlagSet("lab profile", flag.ContinueOnError)
			asJSON := fs.Bool("json", false, "print JSON")
			if err := fs.Parse(args[2:]); err != nil {
				return err
			}
			fmt.Fprintln(os.Stderr, "profiling: about six runs of the workload, one at a time...")
			p, err := l.ProfileTarget(t)
			if err != nil {
				return err
			}
			if *asJSON {
				return printJSON(p)
			}
			printLabProfile(p)
			fmt.Printf("\nNext: jm lab plan %s (queue these for agents), or jm lab try %s -label L -dir <modified copy>\n", t.Name, t.Name)
			return nil
		case "try":
			fs := flag.NewFlagSet("lab try", flag.ContinueOnError)
			label := fs.String("label", "", "short name for this idea (required)")
			dir := fs.String("dir", "", "a modified copy of the program (default: the target's own folder, with -env)")
			var env multi
			fs.Var(&env, "env", "KEY=VALUE setting for the variant's runs (repeatable)")
			asJSON := fs.Bool("json", false, "print JSON")
			if err := fs.Parse(args[2:]); err != nil {
				return err
			}
			r, err := l.Try(t, lab.Variant{Label: *label, Dir: *dir, Env: env, By: "operator"})
			if err != nil {
				return err
			}
			if *asJSON {
				return printJSON(r)
			}
			printResult(r)
			return nil
		case "history":
			h, forged, err := lab.History(home, t.Name)
			if err != nil {
				return err
			}
			for _, r := range h {
				printResult(r)
			}
			if forged > 0 {
				return fmt.Errorf("%d record(s) fail their signature: they were edited or not written by this JunkMaxxer", forged)
			}
			return nil
		case "plan":
			p, err := lab.LoadProfile(home, t.Name)
			if err != nil {
				return err
			}
			ctl, err := control.Load(home)
			if err != nil {
				return err
			}
			ids, by, note, err := lab.Plan(context.Background(), home, ctl, func(a control.Agent) (agent.Client, error) { return agent.New(a, os.Getenv) }, t, p,
				func() (any, error) { return advise.Pack(home, t, nil) })
			if err != nil {
				return err
			}
			if note != "" {
				fmt.Println(note)
			}
			fmt.Printf("queued %d hypothesis item(s), written by %s. Agents claim them with jm_queue_claim (MCP) or: jm queue claim\n", len(ids), by)
			for _, id := range ids {
				fmt.Println(" ", id)
			}
			return nil
		}
	}
	return errors.New("usage: jm lab add -name N [-dir D] [-build C] [-check C] [-same-output] -- <workload> | list | profile N | plan N | try N -label L [-dir D] [-env K=V]... | history N")
}
