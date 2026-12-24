package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"

	"junkmaxxer/internal/advise"
	"junkmaxxer/internal/agent"
	"junkmaxxer/internal/control"
	"junkmaxxer/internal/judge"
	"junkmaxxer/internal/lab"
	"junkmaxxer/internal/store"
)

const adviseUsage = `usage: jm advise <target> [flags]     (targets: jm lab list)

  (no flags)        write advice: the built-in rules, and the agent's when it is switched on
  -rules            built-in rules only; no model is called
  -explore          let the agent read the target's files itself, read-only and confined to that folder
  -include FILE     also show the agent this file from the target's folder (repeatable)
  -show             print the stored advice again; nothing is called or measured
  -try N            time up to N (1..4) of the untried settings experiments through the lab
  -context          print exactly what an agent is given about this target, and stop
  -json             print JSON`

func cmdAdvise(args []string) error {
	home, err := store.Home()
	if err != nil {
		return err
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New(adviseUsage)
	}
	fs := flag.NewFlagSet("advise", flag.ContinueOnError)
	rulesOnly := fs.Bool("rules", false, "built-in rules only; no model is called")
	explore := fs.Bool("explore", false, "let the agent read the target's files itself (read-only)")
	var include multi
	fs.Var(&include, "include", "a file in the target's folder to show the agent (repeatable)")
	show := fs.Bool("show", false, "print the stored advice; call and measure nothing")
	try := fs.Int("try", 0, "time up to N untried settings experiments through the lab (1..4)")
	asContext := fs.Bool("context", false, "print what an agent is given about this target, and stop")
	asJSON := fs.Bool("json", false, "print JSON")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, adviseUsage) }
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q\n%s", fs.Arg(0), adviseUsage)
	}
	asked := false
	fs.Visit(func(f *flag.Flag) { asked = asked || f.Name == "try" })
	if asked && (*try < 1 || *try > 4) {
		return errors.New("-try takes 1 to 4: each experiment is many runs of the workload")
	}
	t, err := lab.Load(home, args[0])
	if err != nil {
		return err
	}
	if *asContext {
		c, err := advise.Pack(home, t, include)
		if err != nil {
			return err
		}
		return printJSON(c)
	}

	var a advise.Advice
	switch {
	case *show || *try > 0:
		// -try works on the advice already written, so the numbering on screen stays the numbering
		// that is run. With none stored it starts from the built-in rules; it never calls a model.
		a, err = advise.Load(home, t.Name)
		if errors.Is(err, advise.ErrNone) && *try > 0 {
			a, err = advise.Build(context.Background(), home, control.Control{}, nil, t, advise.Options{})
		}
		if err != nil {
			return err
		}
		if advise.Stale(home, a) && !slices.Contains(a.Notes, advise.StaleNote(t.Name)) {
			a.Notes = append(a.Notes, advise.StaleNote(t.Name))
		}
	default:
		ctl, err := control.Load(home)
		if err != nil {
			return err
		}
		useAgent := !*rulesOnly
		if useAgent && ctl.AgentMayRun() {
			fmt.Fprintln(os.Stderr, "asking the agent (one call from its daily limit)...")
		}
		a, err = advise.Build(context.Background(), home, ctl, func(c control.Agent) (agent.Client, error) { return agent.New(c, os.Getenv) }, t,
			advise.Options{Include: include, UseAgent: useAgent, Explore: *explore})
		if err != nil {
			return err
		}
		if a, err = advise.Store(home, a); err != nil {
			return err
		}
	}

	if *try > 0 {
		if advise.Untried(a) == 0 {
			fmt.Fprintln(os.Stderr, "no untried settings experiment in this advice")
		} else {
			l, err := judge.Lab(home)
			if err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "timing up to %d settings experiment(s); each is several runs of the workload...\n", *try)
			_, terr := advise.Try(l, t, &a, *try, func(it advise.Item, r lab.Result) {
				if !*asJSON {
					fmt.Printf("%s  %s\n", it.ID, it.Title)
					printResult(r)
					fmt.Println()
				}
			})
			// Verdicts already reached are kept even when a later experiment could not run.
			if err := advise.Save(home, a); err != nil {
				return err
			}
			if terr != nil {
				return terr
			}
		}
	}
	if *asJSON {
		return printJSON(a)
	}
	printAdvice(a)
	return nil
}

func printAdvice(a advise.Advice) {
	advise.Clean(&a)
	fmt.Printf("advice for %q   by: %s   %s\n", a.Target, a.By, a.Time.Local().Format("2006-01-02 15:04"))
	section := func(title string, items []advise.Item, none string) {
		fmt.Printf("\n%s\n", title)
		if len(items) == 0 {
			fmt.Println("  " + none)
		}
		for _, it := range items {
			basis := "unmeasured idea"
			if it.Basis == advise.Measured {
				basis = "measured problem: " + it.Attacks
			}
			tags := []string{basis, it.Risk}
			if it.Effort != "" {
				tags = append(tags, it.Effort+" effort")
			}
			if it.Source == "agent" {
				tags = append(tags, "from the agent")
			}
			fmt.Printf("\n  %s  %s\n      [%s]\n", it.ID, it.Title, strings.Join(tags, "; "))
			line := func(label, text string) {
				if text == "" {
					return
				}
				for i, l := range wrapText(text, 92) {
					if i == 0 {
						fmt.Printf("      %-10s %s\n", label, l)
					} else {
						fmt.Printf("      %-10s %s\n", "", l)
					}
				}
			}
			line("what", it.What)
			line("why", it.Mechanism)
			line("change", it.Change)
			if len(it.Env) > 0 {
				line("settings", strings.Join(it.Env, "  "))
			}
			line("expect", it.Expected)
			line("verify", it.Verify)
			line("roll back", it.Rollback)
			for _, c := range it.Cautions {
				line("CAUTION", c)
			}
			if r := it.Result; r != nil {
				text := strings.ToUpper(r.Verdict)
				switch r.Verdict {
				case lab.Faster, lab.Slower:
					text += fmt.Sprintf(" %+.1f%% (95%% interval %+.1f%% to %+.1f%%, %d runs a side)", r.DeltaPct, r.LowPct, r.HighPct, r.Runs)
				case lab.Broken:
					text += ": " + r.Reason
				default:
					text += fmt.Sprintf(" (estimate %+.1f%%, %d runs a side)", r.DeltaPct, r.Runs)
				}
				line("LAB SAYS", text+", "+r.Time.Local().Format("2006-01-02"))
			}
		}
	}
	section("SOFTWARE - for the program in general (every user, every machine)", a.Software,
		"nothing yet: software advice needs a measured profile, or an agent that has seen the code")
	section("HARDWARE - for this machine only (do not ship these as the program's defaults)", a.Hardware,
		"nothing for this machine from these measurements")
	if len(a.Next) > 0 {
		fmt.Println("\nNEXT")
		for _, n := range a.Next {
			for i, l := range wrapText(n, 100) {
				if i == 0 {
					fmt.Println("  - " + l)
				} else {
					fmt.Println("    " + l)
				}
			}
		}
	}
	for _, n := range a.Notes {
		for i, l := range wrapText(n, 100) {
			if i == 0 {
				fmt.Println("\nnote: " + l)
			} else {
				fmt.Println("      " + l)
			}
		}
	}
	if n := advise.Untried(a); n > 0 {
		fmt.Printf("\n%d settings experiment(s) not yet timed: jm advise %s -try %d\n", n, a.Target, min(n, 4))
	}
}

// wrapText breaks text at spaces so no line is longer than width, except a single word that is.
func wrapText(s string, width int) []string {
	var lines []string
	line := ""
	for _, w := range strings.Fields(s) {
		if line != "" && len(line)+1+len(w) > width {
			lines = append(lines, line)
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += w
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}
