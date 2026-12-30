package main

// Build/test performance commands: directive, env, exec, bench. These are the part of jm that
// serves the directive most directly. They govern how agents run, build and test on a weak machine,
// and they measure the result.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"junkmaxxer/internal/bench"
	"junkmaxxer/internal/control"
	"junkmaxxer/internal/directive"
	"junkmaxxer/internal/govern"
	"junkmaxxer/internal/meter"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/share"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/tune"
)

// exitCode makes jm exit with a child command's status, without printing an extra error.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func cmdDirective(args []string) error {
	fs := flag.NewFlagSet("directive", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print machine-readable JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(directive.Get())
	}
	printDirective()
	return nil
}

func printDirective() {
	d := directive.Get()
	fmt.Println("DIRECTIVE (set in stone, sha256 " + d.Hash[:12] + "):")
	fmt.Println("  " + d.Text)
	for i, r := range d.Rules {
		fmt.Printf("  %d. %s\n", i+1, r)
	}
}

// governFlags registers the flags shared by env, exec and bench.
type governFlags struct {
	jobs     *int
	perJobMB *int64
	lean     *bool
	profile  *string
	fs       *flag.FlagSet
}

// given reports whether the flag was typed, even with its default value.
func (g governFlags) given(name string) (yes bool) {
	g.fs.Visit(func(f *flag.Flag) { yes = yes || f.Name == name })
	return yes
}

func addGovernFlags(fs *flag.FlagSet) governFlags {
	return governFlags{
		fs:       fs,
		jobs:     fs.Int("jobs", 0, "parallel jobs (default: from policy.json RAM budget; 1 without a policy)"),
		perJobMB: fs.Int64("per-job-mb", govern.DefaultPerJobMB, "RAM one build/test job needs, in MB"),
		lean:     fs.Bool("lean", false, "leave no resident build daemons holding RAM after the run (Gradle, Nx, sccache); see jm cache"),
		profile:  fs.String("profile", "", "use the job count jm tune measured for this workload (jm tune -name NAME -- <command>)"),
	}
}

func (g governFlags) plan() (govern.Plan, error) { return g.planBeside(0) }

// claim enters the planned command in the machine's RAM ledger and returns the plan for the jobs it
// may start with. exact keeps the job count: the command then waits until all of it fits. The lease
// is nil when there is no budget to share.
func (g governFlags) claim(p govern.Plan, argv []string, wait time.Duration, exact bool) (govern.Plan, *share.Lease, error) {
	home, err := store.Home()
	if err != nil {
		return p, nil, err
	}
	ask := share.Ask{What: share.Name(argv), Want: p.Jobs, PerJobMB: p.PerJobMB, BudgetMB: p.PolicyRAMMB - p.CacheReserveMB, Wait: wait,
		Note: func(s string) { fmt.Fprintln(os.Stderr, "jm:", s) }}
	if p.PolicyRAMMB == 0 {
		return p, nil, nil
	}
	if exact || *g.jobs > 0 { // the operator's own number is not lowered
		ask.Least = ask.Want
	}
	l, err := share.Acquire(context.Background(), home, ask)
	if err != nil {
		p.Notes = append(p.Notes, "the RAM ledger could not be used, so this ran as if nothing else were running: "+err.Error())
		return p, nil, nil
	}
	if l.Jobs < p.Jobs {
		if p, err = g.planBeside(l.Jobs); err != nil {
			l.Release()
			return p, nil, err
		}
	}
	if l.Waited > 0 {
		p.Notes = append(p.Notes, fmt.Sprintf("waited %.1fs for other governed commands to free RAM (not counted in wall)", l.Waited.Seconds()))
	}
	if l.Late {
		p.Notes = append(p.Notes, "there was still no room after the wait, so it ran over the RAM budget with its smallest job count")
	}
	return p, l, nil
}

// planBeside is the plan when other commands leave room for only that many jobs (0: no limit).
func (g governFlags) planBeside(shareJobs int) (govern.Plan, error) {
	if *g.jobs < 0 || *g.perJobMB < 0 {
		return govern.Plan{}, errors.New("-jobs and -per-job-mb cannot be negative")
	}
	home, err := store.Home()
	if err != nil {
		return govern.Plan{}, err
	}
	var pol *policy.Policy
	p, perr := policy.Load(home)
	if perr == nil {
		pol = &p
	}
	perJob := *g.perJobMB
	if in := share.PerJobMB(home); in > 0 && !g.given("per-job-mb") {
		perJob = in // inside another governed command, which said what a job here needs
	}
	opt := govern.Options{Jobs: *g.jobs, PerJobMB: perJob, Lean: *g.lean, ShareJobs: shareJobs}
	fromProfile := false
	if *g.profile != "" && opt.Jobs == 0 { // an explicit -jobs still wins
		prof, err := tune.Load(home, *g.profile)
		if err != nil {
			return govern.Plan{}, err
		}
		opt.Jobs, opt.PerJobMB, opt.Measured, fromProfile = prof.Jobs, prof.PerJobMB, true, true
	}
	if t, ok := control.ActiveThrottle(home, time.Now()); ok {
		opt.CapPct, opt.CapWhy = t.JobsPct, t.Why
	}
	plan := govern.Build(pol, perr, opt, os.Environ())
	if fromProfile {
		plan.Source = "profile " + *g.profile
	}
	return plan, nil
}

func cmdEnv(args []string) error {
	fs := flag.NewFlagSet("env", flag.ContinueOnError)
	g := addGovernFlags(fs)
	shell := fs.String("shell", "", "print only a script to apply the settings: sh, ps (PowerShell) or cmd")
	asJSON := fs.Bool("json", false, "print machine-readable JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	p, err := g.plan()
	if err != nil {
		return err
	}
	switch {
	case *asJSON:
		return printJSON(p)
	case *shell != "":
		s, err := p.Script(*shell)
		if err != nil {
			return err
		}
		fmt.Print(s)
		return nil
	}
	fmt.Printf("jobs=%d (%s)  threads_per_job=%d  per_job_mb=%d  cache_reserve_mb=%d  lean=%v  cpus=%d\n", p.Jobs, p.Source, p.ThreadsPerJob, p.PerJobMB, p.CacheReserveMB, p.Lean, p.CPUs)
	for _, n := range p.Notes {
		fmt.Println("note:", n)
	}
	fmt.Println("set:")
	for _, v := range p.Set {
		fmt.Printf("  %s=%s\n      %s\n", v.Name, v.Value, v.Why)
	}
	if len(p.Kept) > 0 {
		fmt.Println("kept (already set by you):")
		for _, v := range p.Kept {
			fmt.Printf("  %s=%s\n", v.Name, v.Value)
		}
	}
	fmt.Println("apply: jm exec -- <command>   or   jm env -shell sh|ps|cmd")
	fmt.Println("rollback: these apply only to the child process (jm exec) or the current shell session; nothing is persisted")
	return nil
}

func defaultLog(kind string) (string, error) {
	id, err := store.NewRunID()
	if err != nil {
		return "", err
	}
	return filepath.Join(os.TempDir(), "junkmaxxer-logs", kind+"-"+id+".log"), nil
}

// execFlags are the flags of a governed run, shared by jm exec and jm once.
type execFlags struct {
	g       governFlags
	raw     *bool
	logPath *string
	tailN   *int
	timeout *time.Duration
	show    *bool
	asJSON  *bool
	wait    *time.Duration
}

func addExecFlags(fs *flag.FlagSet) execFlags {
	return execFlags{
		g:       addGovernFlags(fs),
		raw:     fs.Bool("raw", false, "do not govern: run with the environment unchanged (for a baseline)"),
		logPath: fs.String("log", "", "full output log (default: a new file under the OS temp dir)"),
		tailN:   fs.Int("tail", 40, "lines of output to print after the run"),
		timeout: fs.Duration("timeout", 0, "kill the command after this long (0 = no limit)"),
		show:    fs.Bool("show", false, "stream output live as well as logging it"),
		asJSON:  fs.Bool("json", false, "print the result as JSON"),
		wait:    fs.Duration("wait", share.DefaultWait, "how long to wait for RAM that other governed commands hold, before starting anyway with 1 job (or with -jobs, if given)"),
	}
}

func cmdExec(args []string) error {
	fs := flag.NewFlagSet("exec", flag.ContinueOnError)
	x := addExecFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	argv := fs.Args()
	if len(argv) == 0 {
		return errors.New("usage: jm exec [flags] -- <command> [args...]")
	}
	r, p, err := x.run(argv)
	if err != nil {
		return err
	}
	if err := x.print("jm exec", r, p, nil); err != nil {
		return err
	}
	return exitOf(r)
}

// run runs one command under the caps, beside whatever else is running.
func (x execFlags) run(argv []string) (r meter.Result, p govern.Plan, err error) {
	if p, err = x.g.plan(); err != nil {
		return r, p, err
	}
	log := *x.logPath
	if log == "" {
		if log, err = defaultLog("exec"); err != nil {
			return r, p, err
		}
	}
	opt := meter.Options{LogPath: log, TailLines: *x.tailN, Timeout: *x.timeout}
	if !*x.raw {
		var lease *share.Lease
		if p, lease, err = x.g.claim(p, argv, *x.wait, false); err != nil {
			return r, p, err
		}
		defer lease.Release()
		opt.Env = append(p.Env(), lease.Env()...)
	}
	if *x.show && !*x.asJSON {
		opt.Echo = os.Stdout
	}
	r, err = meter.Run(argv, opt)
	return r, p, err
}

// print shows a finished run. extra goes into the JSON form beside it.
func (x execFlags) print(title string, r meter.Result, p govern.Plan, extra map[string]any) error {
	jobs := p.Jobs
	if *x.raw {
		jobs = p.CPUs // ungoverned tools size themselves from the CPU count
	}
	diag := meter.Diagnose(r, jobs, p.CPUs)
	if *x.asJSON {
		out := map[string]any{"result": r, "governed": !*x.raw, "govern": p, "diagnosis": diag}
		maps.Copy(out, extra)
		return printJSON(out)
	}
	if !*x.show {
		fmt.Printf("--- output tail (%d line(s) kept; full log %s, %d bytes) ---\n", len(r.Tail), r.LogPath, r.LogBytes)
		for _, l := range r.Tail {
			fmt.Println(l)
		}
	}
	mode := fmt.Sprintf("governed jobs=%d (%s) threads/job=%d lean=%v", p.Jobs, p.Source, p.ThreadsPerJob, p.Lean)
	if *x.raw {
		mode = "raw (ungoverned)"
	}
	fmt.Println("---", title, "---")
	fmt.Printf("exit=%d wall=%.2fs user=%.2fs sys=%.2fs cpu/wall=%.2f  %s\n", r.ExitCode, r.WallSec, r.UserSec, r.SysSec, r.CPUPerWall, mode)
	for _, n := range p.Notes {
		fmt.Println("note:", n)
	}
	for _, d := range diag {
		fmt.Println("diagnosis:", d)
	}
	return nil
}

// exitOf passes the command's own status on.
func exitOf(r meter.Result) error {
	if r.TimedOut {
		return exitCode(124) // the conventional "timed out" status, the same on every OS
	}
	if r.ExitCode != 0 {
		return exitCode(r.ExitCode)
	}
	return nil
}

// errNoRoom: a time measured beside other work says nothing about the command.
var errNoRoom = errors.New("nothing was measured: other governed commands still hold the RAM it needs, and a run beside them would not be a clean one. Try again when they have ended (jm share lists them)")

func cmdBench(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "show":
			return benchShow(args[1:])
		case "list":
			return benchList()
		}
	}
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	g := addGovernFlags(fs)
	name := fs.String("name", "", "benchmark name (required): one ledger per workload")
	label := fs.String("label", "", "label for this batch, e.g. before/after (default: governed or raw)")
	n := fs.Int("n", 3, "measured runs")
	warmup := fs.Int("warmup", 0, "unrecorded runs first (warms disk/build caches so runs compare like with like)")
	raw := fs.Bool("raw", false, "do not govern: the ungoverned baseline")
	wait := fs.Duration("wait", share.DefaultWait, "how long to wait for RAM that other governed commands hold, before giving up")
	timeout := fs.Duration("timeout", 0, "kill each run after this long (0 = no limit)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	argv := fs.Args()
	if *name == "" || len(argv) == 0 {
		return errors.New("usage: jm bench -name NAME [-label L] [-n 3] [-warmup 0] [-raw] -- <command> [args...]\n       jm bench show NAME | jm bench list")
	}
	if *n < 1 || *warmup < 0 {
		return errors.New("-n must be at least 1 and -warmup cannot be negative")
	}
	if !store.ValidName(*name) {
		return fmt.Errorf("invalid benchmark name %q", *name)
	}
	if *label == "" {
		*label = map[bool]string{true: "raw", false: "governed"}[*raw]
		if *g.lean && !*raw {
			*label = "governed-lean"
		}
	}
	p, err := g.plan()
	if err != nil {
		return err
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	opt := meter.Options{TailLines: 20, Timeout: *timeout}
	if !*raw {
		// Runs of one label are only comparable with one job count, so it is not lowered here.
		beside, lease, err := g.claim(p, argv, *wait, true)
		if err != nil {
			return err
		}
		for _, n := range beside.Notes[len(p.Notes):] {
			fmt.Fprintln(os.Stderr, "note:", n)
		}
		defer lease.Release()
		if lease != nil && lease.Late {
			return errNoRoom
		}
		opt.Env = append(p.Env(), lease.Env()...)
	}
	// One log file is reused while runs pass, so a batch doesn't litter the temp dir. After a
	// failed run a fresh file is started, so that run's output is still there to read.
	newLog := func() error {
		opt.LogPath, err = defaultLog("bench-" + *name)
		return err
	}
	if err := newLog(); err != nil {
		return err
	}
	for i := 1; i <= *warmup; i++ {
		r, err := meter.Run(argv, opt)
		if err != nil {
			return err
		}
		fmt.Printf("warmup %d/%d: %.2fs exit=%d (not recorded)\n", i, *warmup, r.WallSec, r.ExitCode)
	}
	var failed int
	for i := 1; i <= *n; i++ {
		r, err := meter.Run(argv, opt)
		if err != nil {
			return err
		}
		rec := bench.Record{
			Time: r.Start, Label: *label, Argv: argv, Dir: r.Dir, Governed: !*raw,
			WallSec: r.WallSec, UserSec: r.UserSec, SysSec: r.SysSec, CPUPerWall: r.CPUPerWall,
			ExitCode: r.ExitCode, Directive: directive.Hash(), Lean: *g.lean && !*raw,
		}
		if !*raw {
			rec.Jobs = p.Jobs
		}
		// Record each run as it finishes, so a crash mid-batch keeps the runs already measured.
		if err := bench.Append(home, *name, rec); err != nil {
			return err
		}
		fmt.Printf("run %d/%d [%s]: %.2fs cpu/wall=%.2f exit=%d\n", i, *n, *label, r.WallSec, r.CPUPerWall, r.ExitCode)
		if r.ExitCode != 0 {
			failed++
			fmt.Printf("  failed; output kept in %s\n", r.LogPath)
			if err := newLog(); err != nil {
				return err
			}
		}
	}
	fmt.Println()
	if err := benchShow([]string{*name}); err != nil {
		return err
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d run(s) failed; failed runs are not timed", failed, *n)
	}
	return nil
}

func benchList() error {
	home, err := store.Home()
	if err != nil {
		return err
	}
	names, err := bench.Names(home)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		fmt.Println("no benchmarks yet (jm bench -name NAME -- <command>)")
	}
	for _, n := range names {
		fmt.Println(n)
	}
	return nil
}

func benchShow(args []string) error {
	fs := flag.NewFlagSet("bench show", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print machine-readable JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: jm bench show [-json] NAME")
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	recs, bad, err := bench.Load(home, fs.Arg(0))
	if err != nil {
		return err
	}
	groups := bench.Summarize(recs)
	if *asJSON {
		return printJSON(map[string]any{"name": fs.Arg(0), "groups": groups, "corrupt_lines": bad})
	}
	fmt.Printf("benchmark %s: %d run(s), %d label(s)\n", fs.Arg(0), len(recs), len(groups))
	fmt.Printf("%-14s %4s %4s %9s %8s %8s %8s %5s %9s  %s\n", "label", "runs", "fail", "median_s", "min_s", "max_s", "cpu/wall", "jobs", "vs_first", "verdict")
	for _, g := range groups {
		jobs := "raw"
		if g.Governed {
			jobs = fmt.Sprint(g.Jobs)
		}
		vs := fmt.Sprintf("%+.1f%%", g.VsFirstPct)
		switch {
		case g.Runs == 0:
			vs = "no passing runs"
		case g.Baseline:
			vs = "baseline"
		}
		verdict := ""
		switch g.Verdict {
		case "faster", "slower":
			verdict = fmt.Sprintf("%s (p=%.3f, %+.1f%% to %+.1f%%)", strings.ToUpper(g.Verdict), g.P, g.LowPct, g.HighPct)
		case "equivalent":
			verdict = fmt.Sprintf("same within %.0f%%", bench.MarginPct)
		case "undecided":
			verdict = fmt.Sprintf("cannot tell (p=%.2f): more runs needed", g.P)
		}
		fmt.Printf("%-14s %4d %4d %9.2f %8.2f %8.2f %8.2f %5s %9s  %s\n", trunc(g.Label, 14), g.Runs, g.Failed, g.MedianWall, g.MinWall, g.MaxWall, g.MedianCPU, jobs, vs, verdict)
	}
	var noisy []string
	for _, g := range groups {
		if g.Runs > 0 && g.NoiseWarning {
			noisy = append(noisy, g.Label)
		}
	}
	if len(noisy) > 0 {
		fmt.Printf("noise: %s had <3 passing runs or >20%% spread. Go by the verdict column, not by vs_first: a label needs about 5 runs before a real difference can be told from noise (jm bench -n 5).\n", strings.Join(noisy, ", "))
	}
	if bad > 0 {
		fmt.Printf("warning: %d corrupt ledger line(s) skipped\n", bad)
	}
	return nil
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "~"
}

func printJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}
