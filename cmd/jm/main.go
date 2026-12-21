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
  jm context                                  everything an agent needs: directive, policy, device, how to work here

Always on
  jm on | jm off                              the master switch: off idles everything, the agent included
  jm daemon install [-apply]                  start the background service at sign-in (also: start, stop, status, log, once)
  jm agent on|off|status|test|set ...         the agent's own switch; -provider subscription (a signed-in CLI) or api (a key)
  jm evolve list|verify|auto on|off|canary    what the service found and changed; the canary command judges changes
  jm check [-strict] | seal | verify          vet + tests + proofs together, cheat-resistant, with a signed receipt

Optimize a program for this hardware
  jm lab add -name N -dir D -- <workload>     define a target: any program and a command that exercises it
  jm lab profile N                            a few runs; lists its inefficiencies here, with mechanisms and what to try
  jm lab try N -label L [-dir COPY] [-env K=V]  judge one change against the baseline in as few runs as an honest answer needs
  jm lab plan N | history N | list            queue hypotheses for other agents; past verdicts (signed)

Keep the judged away from the judge
  jm judge set -mode container -image I       run judged code (checks, lab runs) in a container; -mode none runs it directly
  jm judge serve | submit | verify | status   a file spool: agents ask for a verdict without being able to read the key
  jm box [-net] -- <agent command>            run an agent in a container that cannot see JunkMaxxer's home

Run builds and tests
  jm exec [flags] -- <cmd> ...                governed run: capped jobs, full log to a file, tail + diagnosis
  jm env [-jobs N] [-shell sh|ps|cmd]         the job/thread caps exec applies, to use in your own shell
  jm tune -name N -- <cmd> ...                find the job count this workload really wants; then -profile N
  jm bench -name N [-label L] [-n 3] -- <cmd> measure a workload into a before/after ledger
  jm bench show N | jm bench list             compare labels (median wall time, noise)
                                              exec, env and bench take: -jobs -per-job-mb -profile -lean

Measure the machine
  jm probe [-dir D]                           quick numbers: CPU scaling, memory latency, disk write/fsync
  jm hwtest [-scale S] [-allow-pressure]      the full hardware test; prints its plan, runs only with -run
  jm cache [-all]                             caches that take up RAM: which to leave, keep, shorten or evict
  jm cache stop [-dir D] [-confirm T] <name>  evict an idle resident cache via its tool's own stop (dry-run first)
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
`

func main() {
	cmds := map[string]func([]string) error{
		"directive": cmdDirective,
		"env":       cmdEnv,
		"exec":      cmdExec,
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
		"setup":         cmdSetup,
		"report":        cmdReport,
		"judge":         cmdJudge,
		"box":           cmdBox,
	}
	if len(os.Args) < 2 || cmds[os.Args[1]] == nil {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err := cmds[os.Args[1]](os.Args[2:]); err != nil {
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
