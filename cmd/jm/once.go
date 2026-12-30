package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"junkmaxxer/internal/once"
	"junkmaxxer/internal/store"
)

// list is a flag that can be given more than once.
type list []string

func (l *list) String() string { return strings.Join(*l, ",") }

func (l *list) Set(s string) error {
	if s == "" {
		return errors.New("it is empty")
	}
	*l = append(*l, s)
	return nil
}

// cmdOnce runs a check, unless its result is known: the same command passed on the same files, or
// somebody runs it at this moment.
func cmdOnce(args []string) error {
	fs := flag.NewFlagSet("once", flag.ContinueOnError)
	x := addExecFlags(fs)
	fresh := fs.Bool("fresh", false, "run it in any case")
	maxAge := fs.Duration("max-age", once.DefaultMaxAge, "a pass older than this does not count (at most 168h)")
	stats := fs.Bool("stats", false, "only show what this has saved so far")
	clearAll := fs.Bool("clear", false, "only forget all results")
	var ignore, with list
	fs.Var(&ignore, "ignore", "an ignored folder or file in the project that does not matter for the result, such as a report the check writes (can be repeated)")
	fs.Var(&with, "with", "a file or folder that matters although it is outside the project, or hidden in a cache folder (can be repeated)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	book, argv := once.Open(home), fs.Args()
	switch {
	case *stats:
		return onceStats(book, *x.asJSON)
	case *clearAll:
		n, err := book.Clear()
		fmt.Printf("forgot %d record(s); the next checks run\n", n)
		return err
	case len(argv) == 0:
		return errors.New("usage: jm once [flags] -- <check> [args...]")
	case *maxAge < 0 || *maxAge > once.LongestAge:
		return fmt.Errorf("-max-age is between 0 and %s", once.LongestAge)
	}

	secret, err := store.Key(home)
	if err != nil {
		return err
	}
	look := once.Look{Dir: ".", Argv: argv, Env: os.Environ(), Ignore: ignore, With: with, Secret: secret}
	print, err := once.Take(look)
	var turn *once.Turn
	var why string
	switch {
	case err != nil:
		why = "its result is not kept, because " + err.Error()
	default:
		turn, err = book.Begin(context.Background(), once.Ask{Print: print, MaxAge: *maxAge, Fresh: *fresh,
			Note: func(s string) { fmt.Fprintln(os.Stderr, "jm:", s) }})
		if err != nil {
			why = "the records could not be used: " + err.Error()
		} else if turn.Got != nil {
			return onceGot(x, turn, print, argv)
		} else {
			why = "it ran because of this: " + turn.Why
		}
	}

	r, p, err := x.run(argv)
	if err != nil {
		_, _, _ = turn.Finish(once.Result{Exit: -1}, nil)
		return err
	}
	notes := []string{why}
	var kept, shaky bool
	if turn != nil {
		var after *once.Print
		if now, err := once.Take(look); err != nil {
			notes = append(notes, "its result is not kept, because "+err.Error())
		} else if after = &now; now.Key != print.Key {
			notes = append(notes, "its result is not kept, because "+print.Diff(now)+" changed while it ran. If the check writes that itself, and it does not matter for the result, name it with -ignore")
		}
		if r.TimedOut || r.LeftChildren {
			after = nil // not a result that others should take
		}
		var ferr error
		kept, shaky, ferr = turn.Finish(once.Result{Exit: r.ExitCode, WallSec: r.WallSec, Tail: r.Tail, LogPath: r.LogPath}, after)
		if ferr != nil {
			notes = append(notes, "the records could not be written: "+ferr.Error())
		}
		if shaky {
			notes = append(notes, "WARNING: this check has both passed and failed on the very same files. It is flaky, or depends on something jm cannot see (a service, the network, the time). Its result is not reused")
		} else if kept {
			notes = append(notes, fmt.Sprintf("passed, and on record for %s: the same check on the same files will not run again (looking took %.2fs)", *maxAge, print.Seconds))
		}
	}
	if err := x.print("jm once", r, p, map[string]any{"once": map[string]any{"ran": true, "kept": kept, "shaky": shaky, "notes": notes}}); err != nil {
		return err
	}
	if !*x.asJSON {
		for _, n := range notes {
			fmt.Println("once:", n)
		}
	}
	return exitOf(r)
}

// onceGot hands on a result that this command did not produce, and says so.
func onceGot(x execFlags, t *once.Turn, p once.Print, argv []string) error {
	g := t.Got
	age := time.Since(g.At).Round(time.Second)
	if *x.asJSON {
		if err := printJSON(map[string]any{"once": map[string]any{"ran": false, "shared": t.Shared, "age_sec": age.Seconds(),
			"waited_sec": t.Waited.Seconds(), "look_sec": p.Seconds, "result": g, "argv": argv}}); err != nil {
			return err
		}
	} else {
		tail := g.Tail
		if n := max(0, *x.tailN); len(tail) > n {
			tail = tail[len(tail)-n:]
		}
		fmt.Printf("--- output tail of that run (%d line(s); its full log was %s) ---\n", len(tail), g.LogPath)
		for _, l := range tail {
			fmt.Println(l)
		}
		fmt.Println("--- jm once ---")
		if t.Shared {
			fmt.Printf("NOT RUN A SECOND TIME: the same check was already running; this is its result: exit=%d after %.2fs (waited %.2fs for it)\n", g.Exit, g.WallSec, t.Waited.Seconds())
		} else {
			fmt.Printf("NOT RUN: this check passed %s ago in %.2fs, and its files, tools and environment are the same now (%d files compared in %.2fs)\n", age, g.WallSec, p.Count, p.Seconds)
		}
		fmt.Println("jm cannot see the network, databases or files outside the project. To run it anyway: jm once -fresh -- ...")
	}
	if g.Exit != 0 {
		return exitCode(g.Exit)
	}
	return nil
}

func onceStats(b once.Book, asJSON bool) error {
	s, err := b.Stats()
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(s)
	}
	if s.Since.IsZero() {
		fmt.Println("nothing yet: run a check with jm once -- <check>")
		return nil
	}
	asked := s.Ran + s.Reused + s.Shared
	fmt.Printf("since %s: %d checks asked for, %d ran\n", s.Since.Local().Format("2006-01-02 15:04"), asked, s.Ran)
	fmt.Printf("  %d answered from an earlier pass, %d from a run that was already going on\n", s.Reused, s.Shared)
	fmt.Printf("  the runs whose results were used again had taken %s\n", (time.Duration(s.SavedSec * float64(time.Second))).Round(time.Second))
	return nil
}
