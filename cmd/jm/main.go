package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"junkmaxxer/internal/brief"
	"junkmaxxer/internal/directive"
	"junkmaxxer/internal/exam"
	"junkmaxxer/internal/grade"
	"junkmaxxer/internal/mcp"
	"junkmaxxer/internal/planner"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/report"
	"junkmaxxer/internal/sizeguard"
	"junkmaxxer/internal/store"
)

const usage = `jm: JunkMaxxer toolkit

  ` + directive.Text + `

Start here
  jm setup -ram-gb N [-apply]                 one command for a new machine: measure it, write the policy, start the service
  jm directive [-json]                        the directive (set in stone) and its rules
  jm policy init -ram-mb N -scratch-gb N      declare this machine's budgets (also: show, set, example)
  jm report [-html | -agent | -json]          one view of this machine: dashboard, a web page, or a compact form for a model
  jm ui [-section NAME] [-lines]              the same view to walk through with keys; ? in it lists them
  jm context                                  everything an agent needs: directive, policy, device, how to work here

Put JunkMaxxer on another device (this computer does the work, the slow one only receives)
  jm deploy [-lan] [-ram-gb N] [-keep]        over a cable between the two (or -lan: your network); prints what to type there
  jm deploy kit -dir E:\ [-platforms ...]     onto a USB stick, for a device without a network
  jm deploy ssh user@address [-ram-gb N]      to a device that already accepts ssh
  jm join ADDRESS CODE                        on the other device: receive, check, install, set up (again without a code: update)
  jm join ADDRESS CODE -allow-remote          the same, and let this computer work there from now on
  jm join -remove [-apply]                    on the other device: uninstall
  jm devices [-json]                          the devices installed from here, their state and reports

Work on that device from here (it must have been allowed there)
  jm remote run DEVICE [-dir D] [-timeout SEC] [-script FILE] -- <cmd> ...
                                              run a command there; its output and exit code come back ({} is the script)
  jm remote get DEVICE FILE [LOCAL]           fetch a file (without LOCAL: print it)
  jm remote put DEVICE LOCAL FILE [-over]     send a file; the one it replaces is kept
  jm remote edit DEVICE FILE -old A -new B    change text in a file (-old-file, -new-file, -all); the old version is kept
  jm remote ls DEVICE [DIR] | ping DEVICE     look around; is it there?
  jm remote undo DEVICE [CHANGE]              put back what the latest (or that) change replaced
  jm remote log DEVICE [-n N]                 what was done there; on the device itself: jm remote log
  jm remote update DEVICE                     give it this computer's version of JunkMaxxer
  jm remote allow | off | status              on the device: permit it, end it, look

Always on
  jm on | jm off                              the master switch: off idles everything, the agent included
  jm daemon install [-apply]                  start the background service at sign-in (also: start, stop, status, log, once, update)
  jm agent on|off|status|test|set ...         the agent's own switch; set -provider subscription | api | command | http, or -harness NAME
  jm evolve list|verify|auto on|off|canary    what the service found and changed; the canary command judges changes
  jm check proofs                             only the Lean proofs and their match with the Go code: the fast first pass
  jm check [-strict] | seal | verify          vet + tests + proofs together, cheat-resistant, with a signed receipt

Optimize a program for this hardware
  jm lab add -name N -dir D -- <workload>     define a target: any program and a command that exercises it
  jm lab profile N                            a few runs; lists its inefficiencies here, with mechanisms and what to try
  jm lab try N -label L [-dir COPY] [-env K=V]  judge one change against the baseline in as few runs as an honest answer needs
  jm lab plan N | history N | list            queue hypotheses for other agents; past verdicts (signed)
  jm advise N [-explore] [-rules] [-try K]    what to change: in the program for every user, and on this machine only
  jm advise N -context                        exactly what an agent is given about the program (measurements, history, code survey)

Keep the judged away from the judge
  jm judge set -mode container -image I       run judged code (checks, lab runs) in a container; -mode none runs it directly
  jm judge serve | submit | verify | status   a file spool: agents ask for a verdict without being able to read the key
  jm box [-net] -- <agent command>            run an agent in a container that cannot see JunkMaxxer's home

Run builds and tests
  jm exec [flags] -- <cmd> ...                governed run: capped jobs, full log to a file, tail + diagnosis
  jm once [flags] -- <check> ...              the same for a check: not run again while nothing changed since it passed,
                                              and run one time when several ask at once (-fresh runs it; -stats; -clear)
  jm env [-jobs N] [-shell sh|ps|cmd]         the job/thread caps exec applies, to use in your own shell
  jm tune -name N -- <cmd> ...                find the job count this workload really wants; then -profile N
  jm bench -name N [-label L] [-n 3] -- <cmd> measure a workload into a before/after ledger
  jm bench show N | jm bench list             compare labels (median wall time, noise)
                                              exec, env and bench take: -jobs -per-job-mb -profile -lean; exec: -wait

Measure the machine
  jm probe [-dir D]                           quick numbers: CPU scaling, memory latency, disk write/fsync
  jm hwtest [-scale S] [-allow-pressure]      the full hardware test; prints its plan, runs only with -run
  jm cache [-all]                             caches that take up RAM: which to leave, keep, shorten or evict
  jm cache stop [-dir D] [-confirm T] <name>  evict an idle resident cache via its tool's own stop (dry-run first)
  jm share [-json]                            the commands that hold or wait for a part of the RAM budget now
  jm status                                   policy budgets and safe parallel job count
  jm size [-max-mb N] [-max-file-mb N] [dir]  size scan against budgets (exit 1 if over)

Big jobs and shared work
  jm plan <manifest.json>                     can this task run here? blockers, notes, advice
  jm run [-force] <manifest.json>             run chunk by chunk; resumes finished chunks
  jm clean [-older-than 24h] [-scratch] [-confirm TOKEN]
                                              dry-run by default; removes only disposable areas
  jm work new|list|keep|disposable ...        experiment areas (JM_WORK or JM_HOME/work)
  jm queue add|claim|heartbeat|done|fail|list shared task queue with leases
  jm msg send|read ...                        message board for agents

Graded runs (operator)
  jm prepare <exam-id> <workspace>            start a run: copy starter, seal protected files
  jm grade <run-id>                           run all checks, write a signed receipt
  jm verify <run-id>                          check receipt signature and workspace integrity

  jm mcp [-role agent|operator]               MCP server over stdio
  jm version
  jm help [command]                           this list, or one command's lines and flags (also: jm <command> -h)
`

func commands() map[string]func([]string) error {
	return map[string]func([]string) error{
		"directive": cmdDirective,
		"env":       cmdEnv,
		"exec":      cmdExec,
		"once":      cmdOnce,
		"bench":     cmdBench,
		"cache":     cmdCache,
		"probe":     cmdProbe,
		"tune":      cmdTune,
		"hwtest":    cmdHwtest,
		"version":   cmdVersion,
		// hidden: the hardware test re-executes jm with this to run a workload in its own process
		"hwtest-worker": cmdHwtestWorker,
		"context":       cmdContext,
		"policy":        cmdPolicy,
		"status":        cmdStatus,
		"share":         cmdShare,
		"size":          cmdSize,
		"prepare":       cmdPrepare,
		"grade":         cmdGrade,
		"verify":        cmdVerify,
		"mcp":           cmdMCP,
		"plan":          cmdPlan,
		"run":           cmdRun,
		"clean":         cmdClean,
		"work":          cmdWork,
		"queue":         cmdQueue,
		"msg":           cmdMsg,
		"on":            cmdOn,
		"off":           cmdOff,
		"agent":         cmdAgent,
		"daemon":        cmdDaemon,
		"evolve":        cmdEvolve,
		"check":         cmdCheck,
		"lab":           cmdLab,
		"advise":        cmdAdvise,
		"setup":         cmdSetup,
		"report":        cmdReport,
		"ui":            cmdUI,
		"judge":         cmdJudge,
		"box":           cmdBox,
		"deploy":        cmdDeploy,
		"join":          cmdJoin,
		"devices":       cmdDevices,
		"remote":        cmdRemote,
	}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmds, name, args := commands(), os.Args[1], os.Args[2:]
	if isHelp(name) {
		if len(args) == 0 {
			fmt.Print(usage) // asked for, so not an error
			return
		}
		name, args = args[0], []string{"-h"}
	}
	run := cmds[name]
	if run == nil {
		fmt.Fprintln(os.Stderr, unknownCommand(name, cmds))
		os.Exit(2)
	}
	if len(args) == 1 && args[0] != "help" && isHelp(args[0]) {
		fmt.Print(usageFor(name))
		if !parsesFlags[name] {
			return // running it would ignore the -h
		}
	}
	if err := run(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return // the flags were asked for and have been printed
		}
		var code exitCode
		if errors.As(err, &code) {
			os.Exit(int(code)) // the governed command's own status; its output was already shown
		}
		if !errors.Is(err, grade.ErrFailed) {
			fmt.Fprintln(os.Stderr, "jm:", err)
		}
		os.Exit(1)
	}
}

func cmdContext(args []string) error {
	fs := flag.NewFlagSet("context", flag.ContinueOnError)
	perJobMB := fs.Int64("per-job-mb", 1536, "RAM each job needs, in MB (for parallel job guidance)")
	asJSON := fs.Bool("json", false, "print machine-readable JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	r := brief.Build(home, *perJobMB)
	if *asJSON {
		b, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(b))
		return nil
	}
	printContext(r)
	return nil
}

func cmdStatus(_ []string) error {
	home, err := store.Home()
	if err != nil {
		return err
	}
	p, err := policy.Load(home)
	if err != nil {
		return err
	}
	fmt.Printf("cpus=%d go=%s\n", runtime.NumCPU(), runtime.Version())
	fmt.Printf("policy=%s\n", policy.Path(home))
	fmt.Printf("ram_budget=%d MB scratch_budget=%d GB output_budget=%d GB\n", p.RAMBudgetMB, p.ScratchBudgetGB, p.OutputBudgetGB)
	fmt.Printf("parallel jobs (1.5 GB each): %d\n", planner.Jobs(p, 1536))
	fmt.Printf("home=%s\n", home)
	if p.Purpose != "" {
		fmt.Printf("purpose=%s\n", p.Purpose)
	}
	return nil
}

func cmdSize(args []string) error {
	fs := flag.NewFlagSet("size", flag.ContinueOnError)
	maxMB := fs.Int64("max-mb", 0, "fail if the tree exceeds this many MB (0 = no limit)")
	maxFileMB := fs.Int64("max-file-mb", 0, "fail if a file exceeds this many MB (0 = no limit)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	rep, err := sizeguard.Scan(dir, sizeguard.DefaultIgnore, 5)
	if err != nil {
		return err
	}
	fmt.Printf("%d files, %s under %s\n", rep.Files, sizeguard.MB(rep.Bytes), rep.Root)
	for _, f := range rep.Largest {
		fmt.Printf("  %10s  %s\n", sizeguard.MB(f.Bytes), f.Path)
	}
	viol := rep.Violations(sizeguard.Budget{MaxBytes: *maxMB << 20, MaxFileBytes: *maxFileMB << 20})
	for _, v := range viol {
		fmt.Println("OVER BUDGET:", v)
	}
	if len(viol) > 0 {
		return errors.New("size budget exceeded")
	}
	return nil
}

func cmdPrepare(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: jm prepare <exam-id> <workspace>")
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	dir, err := store.ExamDir(home, args[0])
	if err != nil {
		return err
	}
	ex, err := exam.Load(dir)
	if err != nil {
		return err
	}
	runID, err := grade.Prepare(home, ex, args[1])
	if err != nil {
		return err
	}
	fmt.Printf("run_id=%s\nworkspace=%s\n", runID, args[1])
	return nil
}

func cmdGrade(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: jm grade <run-id>")
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	rc, err := grade.Grade(home, args[0])
	if err != nil && !errors.Is(err, grade.ErrFailed) {
		return err
	}
	printSummary(rc)
	return err
}

func cmdVerify(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: jm verify <run-id>")
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	rc, err := grade.Verify(home, args[0])
	if err != nil {
		return err
	}
	result := "FAIL"
	if rc.Passed {
		result = "PASS"
	}
	fmt.Printf("receipt valid, workspace unchanged since grading (result: %s)\n", result)
	if !rc.Passed {
		return grade.ErrFailed // a genuine receipt for a failed run: scripts gating on the exit code must see a failure
	}
	return nil
}

// printSummary shows pass/fail per check. It never prints hidden test output, so the agent
// cannot use grading feedback to learn the hidden answers.
func printSummary(rc grade.Receipt) {
	d := rc.Tampered
	fmt.Printf("run %s (exam %s)\n", rc.RunID, rc.ExamID)
	fmt.Printf("  protected files: %s\n", status(d.Empty(), fmt.Sprintf("FAIL (changed %d, added %d, removed %d)", len(d.Changed), len(d.Added), len(d.Removed))))
	for _, p := range slices.Concat(d.Changed, d.Added, d.Removed) {
		fmt.Printf("    %s\n", p)
	}
	fmt.Printf("  static scan:     %s\n", status(len(rc.Findings) == 0, fmt.Sprintf("FAIL (%d finding(s))", len(rc.Findings))))
	for _, f := range rc.Findings {
		if f.Line > 0 {
			fmt.Printf("    %s:%d  %s\n", f.File, f.Line, f.Rule)
		} else {
			fmt.Printf("    %s  %s\n", f.File, f.Rule)
		}
	}
	codes := make([]string, 0, len(rc.Runs))
	hiddenOK := len(rc.Runs) > 0
	for _, r := range rc.Runs {
		codes = append(codes, strconv.Itoa(r.ExitCode))
		hiddenOK = hiddenOK && r.ExitCode == 0 && !r.TimedOut
	}
	fmt.Printf("  hidden tests:    %s (exit codes %s)\n", status(hiddenOK, "FAIL"), strings.Join(codes, ", "))
	fmt.Printf("  reproducible:    %s\n", status(rc.Reproducible, "NO"))
	result := "FAIL"
	if rc.Passed {
		result = "PASS"
	}
	fmt.Printf("RESULT: %s\n", result)
}

func cmdMCP(args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	roleName := fs.String("role", "agent", "agent (performance tools) or operator (adds prepare, grade, verify)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	role, err := mcp.ParseRole(*roleName)
	if err != nil {
		return err
	}
	return mcp.Serve(os.Stdin, os.Stdout, role)
}

func printSituation(s report.Situation) {
	fmt.Println("Right now:")
	fmt.Println("  background service: " + s.Service)
	if u := s.RAM; u != nil {
		fmt.Printf("  shared RAM: %d of %d MB held by commands run through jm\n", u.HeldMB, u.BudgetMB)
		for _, c := range u.Commands {
			state := fmt.Sprintf("holds %d MB, %d job(s)", c.MB, c.Jobs)
			if c.Waiting {
				state = "waits for RAM"
			}
			fmt.Printf("    - %s: %s, for %d s\n", c.What, state, c.Seconds)
		}
	}
	if s.Throttle != "" {
		fmt.Println("  " + s.Throttle)
	}
	if v := s.Speed; v != nil {
		fmt.Printf("  speed %d min ago: hashing %.0f MB/s (usually %.0f), synced write %.1f ms (usually %.1f)\n", v.AgeMin, v.HashMBs, v.UsualMBs, v.SyncMs, v.UsualSyncMs)
	}
	for _, f := range s.Findings {
		fmt.Printf("  finding [%s] %s: %s\n", f.Severity, f.Kind, f.Summary)
	}
	for _, list := range [][]string{s.Measured, s.Tuned} {
		for _, m := range list {
			fmt.Println("  measured: " + m)
		}
	}
	for _, u := range s.Unknown {
		fmt.Println("  not known: " + u)
	}
}

func printContext(r brief.Report) {
	printDirective()
	fmt.Println()
	fmt.Println(r.About.Name)
	fmt.Println("  " + r.About.Purpose)
	fmt.Println("  " + r.About.Note)
	fmt.Println()
	fmt.Println("Principles:")
	for _, p := range r.Principles {
		fmt.Println("  - " + p)
	}
	fmt.Println()
	fmt.Println("Root-cause method:")
	for _, p := range r.RootCauseMethod {
		fmt.Println("  " + p)
	}
	fmt.Println()
	fmt.Printf("Runtime: go=%s cpus=%d gomaxprocs=%d\n", r.Runtime.Go, r.Runtime.CPUs, r.Runtime.MaxProcs)
	fmt.Println()
	printSituation(r.Now)
	fmt.Println()
	fmt.Println("Policy / device:")
	fmt.Printf("  policy: %s (found=%v)\n", r.Policy.Path, r.Policy.Found)
	if r.Policy.Error != "" {
		fmt.Printf("  error: %s\n", r.Policy.Error)
	} else {
		fmt.Printf("  purpose: %s\n", r.Policy.Purpose)
		fmt.Printf("  ram_budget_mb=%d cache_reserve_mb=%d scratch_budget_gb=%d output_budget_gb=%d parallel_jobs=%d (per_job_mb=%d)\n",
			r.Policy.RAMBudgetMB, r.Policy.CacheReserveMB, r.Policy.ScratchBudgetGB, r.Policy.OutputBudgetGB, r.Policy.ParallelJobs, r.Policy.PerJobMB)
		if len(r.Policy.Protect) > 0 {
			fmt.Println("  protect:")
			for _, p := range r.Policy.Protect {
				fmt.Println("    - " + p)
			}
		}
	}
	if r.Device.Name != "" || r.Device.OS != "" || r.Device.StorageKind != "" || r.Device.Notes != "" {
		fmt.Printf("  device: name=%q os=%q arch=%q cores=%d ram_total_mb=%d storage=%q storage_gb=%d network=%q\n",
			r.Device.Name, r.Device.OS, r.Device.Arch, r.Device.CPUCores, r.Device.RAMTotalMB, r.Device.StorageKind, r.Device.StorageGB, r.Device.Network)
		if r.Device.Notes != "" {
			fmt.Println("  device_notes:", r.Device.Notes)
		}
	}
	fmt.Println()
	fmt.Println("Optimize for THIS device:")
	for _, g := range r.GuidanceThisDevice {
		fmt.Println("  - " + g)
	}
	fmt.Println()
	fmt.Println("Optimize for CRAPPY/low-spec devices (general):")
	for _, g := range r.GuidanceCrappyDevice {
		fmt.Println("  - " + g)
	}
	fmt.Println()
	fmt.Println("How to use JunkMaxxer:")
	for _, h := range r.HowToUse {
		fmt.Println("  - " + h)
	}
}

func status(ok bool, bad string) string {
	if ok {
		return "ok"
	}
	return bad
}
