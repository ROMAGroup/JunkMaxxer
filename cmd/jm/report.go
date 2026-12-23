package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/report"
	"junkmaxxer/internal/store"
)

// cmdReport shows everything JunkMaxxer has recorded on this machine in one view. It only reads:
// no command is run and nothing is measured, so it is safe to call at any time, including by an
// agent in the middle of a build.
func cmdReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	width := fs.Int("width", 100, "dashboard width in columns")
	color := fs.Bool("color", false, "ANSI colour in the dashboard")
	full := fs.Bool("full", false, "wrap long text in the dashboard instead of cutting it")
	asHTML := fs.Bool("html", false, "write a self-contained HTML page and print its path")
	out := fs.String("out", "", "with -html: the file to write (default JM_HOME/report/report.html; - for stdout)")
	asAgent := fs.Bool("agent", false, "print the compact columnar format for a language model")
	since := fs.String("since", "", "with -agent: a cursor from an earlier payload; print only the sections that changed")
	sections := fs.String("sections", "", "with -agent: comma-separated section tags to include (all = every section)")
	legend := fs.Bool("legend", false, "with -agent: print the format's legend instead of a report")
	asJSON := fs.Bool("json", false, "print the whole snapshot as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	modes := 0
	for _, on := range []bool{*asHTML, *asAgent, *asJSON} {
		if on {
			modes++
		}
	}
	switch {
	case fs.NArg() > 0:
		return errors.New("usage: jm report [-width N] [-color] [-full] | -html [-out FILE] | -agent [-since CURSOR] [-sections a,b] [-legend] | -json")
	case modes > 1:
		return errors.New("choose one of -html, -agent and -json")
	case (*since != "" || *sections != "" || *legend) && !*asAgent:
		return errors.New("-since, -sections and -legend belong to -agent")
	case *out != "" && !*asHTML:
		return errors.New("-out belongs to -html")
	}
	if *legend {
		fmt.Println(report.Legend)
		return nil
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	snap := report.Collect(home, time.Now())
	switch {
	case *asJSON:
		return printJSON(snap)
	case *asAgent:
		payload, _, err := report.Agent(home, snap, report.AgentOptions{Since: *since, Sections: []string{*sections}})
		if err != nil {
			return err
		}
		fmt.Println(payload)
		return nil
	case *asHTML:
		return writeReportHTML(home, *out, report.HTML(snap))
	}
	fmt.Print(report.Text(snap, report.TextOptions{Width: *width, Color: *color, Full: *full}))
	return nil
}

// writeReportHTML writes the page and prints where it is.
func writeReportHTML(home, out, page string) error {
	if out == "-" {
		fmt.Print(page)
		return nil
	}
	path, err := saveReportHTML(home, out, page)
	if err != nil {
		return err
	}
	fmt.Println(path)
	return nil
}

// saveReportHTML puts the page where asked. Like every other write in jm it respects the
// operator's protected paths, and inside the home it may only touch the report's own folder: a
// mistyped -out must not be able to replace policy.json or a ledger.
func saveReportHTML(home, out, page string) (string, error) {
	perm := os.FileMode(0o644)
	if out == "" {
		// The default copy names the home and everything in it, so it is private like the rest.
		out, perm = filepath.Join(report.Dir(home), "report.html"), 0o600
	}
	abs, err := filepath.Abs(out)
	if err != nil {
		return "", err
	}
	if store.Inside(home, abs) && !store.Inside(report.Dir(home), abs) {
		return "", fmt.Errorf("%s is inside the JunkMaxxer home; a report may only be written to its report folder or outside the home", abs)
	}
	protect, err := policy.ProtectedPaths(home)
	if err != nil {
		return "", err
	}
	if policy.Overlapping(protect, abs) {
		return "", fmt.Errorf("%s is a protected path in policy.json", abs)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return "", err
	}
	if err := store.WriteFileAtomic(abs, []byte(page), perm); err != nil {
		return "", err
	}
	return abs, nil
}
