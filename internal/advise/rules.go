package advise

import (
	"fmt"
	"slices"
	"strings"

	"junkmaxxer/internal/lab"
)

// The built-in advice: for every kind of inefficiency a profile can report, what to change in the
// program and what to change on the machine. It is what `jm advise` gives with no agent, what an
// agent's answer is completed with, and the floor under both: a model that is unavailable,
// over its budget or wrong costs the operator nothing they would have had without it.
//
// The two lists answer different questions and the split between them is not cosmetic.
//
//   software  changes that make the program do LESS: fewer instructions, fewer bytes moved,
//             fewer files opened, fewer waits. Work that is not done is not done on any machine,
//             so these help every user, and they are what an application should ship.
//   hardware  changes that do the SAME work in a shape that fits this machine: how many workers,
//             how much memory, which disk. The right value is a fact about the machine, so these
//             are settings for here and must not become the program's defaults.
//
// A weak machine is the right place to find both. It is where the program's slowest users are,
// and waste that a fast machine hides (a pool sized from the core count, a thousand small file
// reads, a megabyte of logging) is measurable here.

type ruleInput struct {
	name string
	p    lab.Profile
	m    Machine
	st   stack
	in   lab.Inefficiency
}

type ruleOutput struct {
	software, hardware []Item
	notes              []string
}

var ruleFor = map[string]func(ruleInput) ruleOutput{
	"too-short":       ruleTooShort,
	"cold-start":      ruleColdStart,
	"noisy":           ruleNoisy,
	"waiting":         ruleWaiting,
	"oversubscribed":  ruleOversubscribed,
	"single-threaded": ruleSingleThreaded,
	"chatty-output":   ruleChatty,
}

// builtIn turns a profile into advice without a model.
func builtIn(name string, p lab.Profile, m Machine, st stack) (software, hardware []Item, notes []string) {
	for _, in := range p.Inefficiencies {
		f := ruleFor[in.Kind]
		if f == nil {
			notes = append(notes, fmt.Sprintf("the profile reports %q, which this version has no built-in advice for", clip(in.Kind, 40)))
			continue
		}
		out := f(ruleInput{name, p, m, st, in})
		for _, it := range out.software {
			it.Scope, it.Attacks = Software, in.Kind
			software = append(software, it)
		}
		for _, it := range out.hardware {
			it.Scope, it.Attacks = Hardware, in.Kind
			// The same machine change can answer two findings (a slow disk is behind both a cold
			// start and a program that waits). It is said once.
			if !slices.ContainsFunc(hardware, func(h Item) bool { return h.Title == it.Title }) {
				hardware = append(hardware, it)
			}
		}
		notes = append(notes, out.notes...)
	}
	if len(p.Inefficiencies) == 0 {
		notes = append(notes, "the profile found none of the patterns it looks for ("+strings.Join(lab.Kinds[1:], ", ")+"). That does not show the program is efficient; it shows its time goes to steady computing on the cores it uses. What is left is in the code: profile it (see NEXT) and change the hot path in a copy.")
	}
	if idea, ok := gcIdea(p, st); ok {
		hardware = append(hardware, idea)
	}
	return software, hardware, notes
}

func measured(in lab.Inefficiency, why string) string {
	return "Measured: " + in.Summary + ". " + why
}

func ruleTooShort(r ruleInput) ruleOutput {
	return ruleOutput{notes: []string{
		"Measured: " + r.in.Summary + ". Advice built on timings this short would be guesswork, so none is given. Make the workload longer (more input, or a loop around it) with jm lab add, then: jm lab profile " + r.name,
	}}
}

func ruleColdStart(r ruleInput) ruleOutput {
	coldVerify := fmt.Sprintf("jm lab try %s -label <name> -dir <your modified copy> shows warm runs did not get slower. The cold gain itself: point a second target at the copy (jm lab add -name %s-new -dir <copy> -- <same workload>) and compare the first-run times of jm lab profile on both. A first run is only cold if its files are not already in memory (after a restart, or the first use of the day).", r.name, r.name)
	out := ruleOutput{software: []Item{
		{
			Title:     "Load less at start-up",
			What:      "Defer imports, plugins, configuration and data until the code path that needs them runs.",
			Mechanism: measured(r.in, "The gap is what a fresh start reads from disk and builds before doing any work. Every user who starts the program fresh pays it, and pays more on a slow disk, where each file that is not in memory costs a separate read."),
			Change:    "List what start-up loads (NEXT names the tool for this language), then make the heavy parts lazy: import inside the function that uses the module, read data files on first use, register plugins by name and load one when it is asked for.",
			Verify:    coldVerify,
			Expected:  "the first run moves toward the warm time; warm runs change little",
			Risk:      Safe, Effort: "medium",
		},
		{
			Title:     "Keep what the first run builds",
			What:      "Store derived results between runs, or build them at release time and ship them.",
			Mechanism: measured(r.in, "Part of a first run is rebuilding things that depend only on the program's own files: compiled templates and bytecode, parsed configuration, indexes. Rebuilding them on every fresh start is repeated work."),
			Change:    "Write each derived result to a cache folder under a key made from a hash of its inputs, and reuse it when the hash matches; or produce it in the release build. Key on content, not timestamps, so a stale entry can never be used.",
			Verify:    coldVerify,
			Expected:  "second and later fresh starts skip the rebuild",
			Risk:      Safe, Effort: "medium",
			Cautions: []string{"a cache that is keyed wrongly returns wrong results: include everything the result depends on in the key, including the program's version"},
		},
		{
			Title:     "Fewer, larger files",
			What:      "Bundle the many small files read at start-up into one that is read front to back.",
			Mechanism: measured(r.in, "Opening a file is a directory lookup, a permission check and, on machines with real-time scanning, a scan; on a spinning disk it is also a seek. A thousand small files cost a thousand of each; one bundle costs one, and reads sequentially. This lowers the per-file cost for every user without anyone touching their security settings."),
			Change:    "Pack resources (templates, translations, small data files, source modules where the language supports it) into one archive or bundle at build time and read from that.",
			Verify:    coldVerify,
			Expected:  "largest on hard disks and on machines that scan files as they are opened",
			Risk:      Safe, Effort: "medium",
		},
	}}
	out.hardware = append(out.hardware, diskItem(r, "A cold start is mostly reading files that are not yet in memory, so its length is set by the disk they are on."))
	keep := Item{
		Title:     "Do not let other work push its files out of memory",
		What:      "Keep parallel jobs inside the RAM budget so the operating system can go on holding this program's files in memory.",
		Mechanism: measured(r.in, "Later runs are fast because the operating system keeps recently read files in RAM that nothing else is using. A job that fills RAM takes that memory back, and the next run of this program is cold again."),
		Verify:    fmt.Sprintf("jm lab profile %s after a heavy job has run: the first-run time should stay near the warm time", r.name),
		Rollback:  "nothing to undo: it is a limit on other work, not a change to this program",
		Risk:      Safe, Effort: "small",
	}
	if r.m.Policy {
		keep.Change = fmt.Sprintf("Run builds and tests through jm exec, which holds them to the policy (RAM budget %d MB: %d job(s) at %d MB each). jm status shows the numbers.", r.m.RAMBudgetMB, r.m.ParallelJobs, r.m.PerJobMB)
	} else {
		keep.Change = "This machine has no policy.json yet, so there is no RAM budget to hold to. Create one from measurements (jm setup), then run builds and tests through jm exec."
	}
	out.hardware = append(out.hardware, keep, Item{
		Title:     "If it has a server or daemon mode, keep it running",
		What:      "Start the program once and send it work, instead of starting it fresh for every use.",
		Mechanism: measured(r.in, "A process that stays up pays the cold start once. This is what compiler daemons, language servers and test runners' watch modes are for."),
		Change:    "Use the program's own resident mode if it has one, and record the memory it holds so jobs are planned around it: jm policy set -cache-reserve-mb <MB>. jm cache lists what is resident and what it costs.",
		Verify:    fmt.Sprintf("time the workload against the running instance; jm cache shows its memory; jm lab profile %s for the before", r.name),
		Rollback:  "stop it with its own stop command (jm cache stop <name> shows the plan first) and set cache_reserve_mb back",
		Risk:      Safe, Effort: "small",
		Cautions: []string{"a resident process holds RAM all the time: on a machine short of memory that can cost more than the start-up it saves. Measure both ways."},
	})
	return out
}

// diskItem is the one hardware answer to slow file access. It quotes what is known about this
// machine's storage and claims nothing about what is not.
func diskItem(r ruleInput, why string) Item {
	known := "The policy does not record what kind of storage this machine has."
	switch strings.ToLower(r.m.StorageKind) {
	case "hdd":
		known = "This machine's storage is recorded as a hard disk: a read that is not in memory waits for the head to move, around ten milliseconds each."
	case "mixed":
		known = "This machine is recorded as having mixed storage: which disk the folder is on matters."
	case "ssd", "nvme":
		known = "This machine's storage is recorded as " + strings.ToLower(r.m.StorageKind) + ": if the folder is on the internal disk, the disk is probably not the limit and the software changes matter more."
	}
	if r.m.FsyncMs > 0 {
		known += fmt.Sprintf(" The background service's samples put a small synced write here at %.1f ms (median of %d).", r.m.FsyncMs, r.m.Samples)
	}
	return Item{
		Title:     "Keep the program's files on the fastest local disk",
		What:      "Put the program's folder, its caches and its temporary files on the internal disk with the best measured numbers.",
		Mechanism: measured(r.in, why+" "+known+" Network shares, cloud-synced folders and USB drives add a round trip or a sync client to every access."),
		Change:    "Measure the candidates, do not guess: jm probe -dir <folder> prints write and synced-write speed for the disk that folder is on. Keep the folder on the best one, outside any folder a sync client watches.",
		Verify:    fmt.Sprintf("jm probe -dir <old folder> and jm probe -dir <new folder>; then jm lab profile %s with the target pointed at the new place", r.name),
		Rollback:  "move the folder back",
		Risk:      Safe, Effort: "small",
	}
}

func ruleNoisy(r ruleInput) ruleOutput {
	see := ""
	if r.p.DetectablePct > 0 {
		see = fmt.Sprintf(" At present an experiment on it can only see differences of about %.0f%% or more.", r.p.DetectablePct)
	}
	return ruleOutput{
		software: []Item{{
			Title:     "Take what varies out of the hot path",
			What:      "Remove dependence on the network, the clock, retries and random choices from the work being timed.",
			Mechanism: measured(r.in, "If part of the variation is the program's own (a timeout, a retry loop, a request to another machine, an unseeded random choice), users see it as a program that is sometimes slow for no reason, and nothing about it can be optimized until it holds still."+see),
			Change:    "In the measured workload replace live network calls with recorded responses, seed random choices, and look for sleeps, polling loops and retry-with-backoff on the path. Where a wait is real, wait on the event instead of polling for it.",
			Expected:  "a tighter spread, so experiments need fewer runs and can see smaller effects",
			Risk:      Safe, Effort: "medium",
		}},
		hardware: []Item{{
			Title:     "Measure on a quiet machine",
			What:      "Take other load off the machine while the lab is timing.",
			Mechanism: measured(r.in, "If the program is deterministic, the variation is the machine's: other programs taking the cores and the disk, heat making the processor slow itself down, or work landing on a slow core on processors that have fast and slow ones."+see),
			Change:    "While measuring: close programs you recognise as your own and do not need (browser tabs, sync clients, other builds), plug a laptop in, and let it cool after heavy work. Leave alone anything you do not recognise. If it stays noisy, let experiments spend more runs: jm lab add with the same settings and a higher -max-runs.",
			Verify:    fmt.Sprintf("jm lab profile %s: the spread should fall under 15%%", r.name),
			Rollback:  "nothing to undo",
			Risk:      Safe, Effort: "small",
		}},
	}
}

func ruleWaiting(r ruleInput) ruleOutput {
	sync := ""
	if r.m.FsyncMs > 0 {
		sync = fmt.Sprintf(" On this machine one small synced write takes about %.1f ms (median of the background service's %d samples), so a thousand of them is %.1f seconds of waiting.", r.m.FsyncMs, r.m.Samples, r.m.FsyncMs)
	}
	out := ruleOutput{
		software: []Item{
			{
				Title:     "Batch small reads and writes",
				What:      "Do the same I/O in fewer, larger operations, and sync only where durability is required.",
				Mechanism: measured(r.in, "Each read, write and sync is a trip into the operating system, and a sync waits for the device to confirm. Many small ones cost far more than one large one moving the same bytes."+sync),
				Change:    "Wrap files in buffered readers and writers and flush once per batch; open a file once, not once per record; where each record really must survive a crash, commit records in groups rather than one at a time.",
				Expected:  "largest on slow disks, which is where the program's slowest users are",
				Risk:      Safe, Effort: "small",
				Cautions: []string{"removing a sync changes what survives a crash or power loss: keep it wherever losing the last write would matter"},
			},
			{
				Title:     "Do independent I/O at the same time",
				What:      "Start requests that do not depend on each other together instead of one after another.",
				Mechanism: measured(r.in, "Waits that happen in sequence add up; waits that overlap cost only the longest one. The processor is idle during them either way."),
				Change:    "Use a small bounded pool (or the language's async I/O) for independent file and network requests. Bound it: a handful of concurrent requests, not one per item.",
				Expected:  "the waiting part of the run shrinks toward its longest single wait",
				Risk:      Safe, Effort: "medium",
				Cautions: []string{"an unbounded pool trades waiting for contention, which this machine punishes: cap it and measure the cap"},
			},
			{
				Title:     "Stop asking twice",
				What:      "Remember the results of repeated lookups and move repeated scans out of loops.",
				Mechanism: measured(r.in, "A program that waits this much is often asking for the same thing repeatedly: the same file's status, the same directory listing, the same remote record, once per loop iteration."),
				Change:    "Find the repeated calls with the language's profiler or by logging I/O calls once, then read once and keep the result for the length of the operation.",
				Expected:  "proportional to how much of the I/O was repeated",
				Risk:      Safe, Effort: "small",
			},
		},
		hardware: []Item{diskItem(r, "A program that mostly waits is limited by what it waits for; when that is the disk, the disk's speed is the program's speed.")},
		notes:    []string{"The waiting reading counts only the process's own CPU time. On some systems the CPU time of programs it starts is not included, so a workload that mostly launches other programs can look as if it waits. jm exec -- <the workload> gives a second reading."},
	}
	// A build tool that starts one job at a time looks exactly like this: its own process sits
	// idle while a single child works.
	items, notes := jobItems(r, "The workload is a build tool that starts one job at a time unless told otherwise, and waits for it; that alone would give this reading.")
	out.hardware = append(out.hardware, items...)
	if len(items) > 0 {
		out.notes = append(out.notes, notes...)
	}
	return out
}

func ruleOversubscribed(r ruleInput) ruleOutput {
	cpus := max(r.p.CPUs, 1)
	half := max(2, cpus/2)
	var out ruleOutput
	out.software = []Item{{
		Title:     "Size worker pools from the work, not from the core count",
		What:      "Start only as many threads or processes as have work to do and room to do it.",
		Mechanism: measured(r.in, "Workers beyond what helps compete for the same cores, caches and memory bandwidth, and coordinating them costs more than they return. A default of one worker per core is tuned on the developer's machine; on a smaller one it is a slowdown the user cannot see the cause of."),
		Change:    "Set each pool to the smallest of: the number of independent items, the cores available, and for memory-heavy work the free memory divided by what one worker needs. Do not create a pool inside a task that already runs in a pool. Honour the usual limit settings so an operator can cap it without a rebuild.",
		Expected:  "at least the gap the profile measured between one thread and the default, on machines like this one; no change on large machines",
		Risk:      Safe, Effort: "medium",
	}}
	confirm := lab.OneThreadEnv()
	out.hardware = append(out.hardware, Item{
		Title:     "Confirm it: every usual thread setting at 1",
		What:      "Run the workload with the common runtimes and build tools all held to one worker, and have the lab judge the difference properly.",
		Mechanism: measured(r.in, "The profile saw this in a few runs; an experiment gives it a verdict with an error bar. It also tells the settings apart: if this is faster and none of the single settings below is, the program's workers come from somewhere these settings do not reach."),
		Env:       confirm,
		Expected:  "faster, by about the gap the profile measured",
		Risk:      Safe, Effort: "small",
	})
	fams := workerKnobs(r.st)
	if len(fams) > 3 {
		fams = fams[:3]
	}
	for _, f := range fams {
		n := half
		if cpus <= 2 {
			n = 1
		}
		out.hardware = append(out.hardware, Item{
			Title:     fmt.Sprintf("Cap %s at %d", f.name, n),
			What:      fmt.Sprintf("Run the workload with %s limited to %d of this machine's %d logical CPUs.", f.name, n, cpus),
			Mechanism: measured(r.in, "The best worker count lies somewhere between one and the core count, and this setting is the likeliest place the program's count comes from."),
			Env:       f.set(n),
			Expected:  "faster if this is the pool that is too large; no difference if the program does not read the setting",
			Risk:      Safe, Effort: "small",
		})
	}
	if len(fams) == 0 {
		out.notes = append(out.notes, "Nothing in the workload's command or the folder's files says which runtime its workers come from, so only the all-settings experiment is offered. If the program has its own worker option, try that: jm lab try "+r.name+" -label workers-2 -env <ITS_SETTING>=2")
	} else {
		out.notes = append(out.notes, "The capped experiments show a better count, not the best one. To find the best: jm tune -name "+r.name+" -- <the workload command>")
	}
	return out
}

func ruleSingleThreaded(r ruleInput) ruleOutput {
	var out ruleOutput
	split := Item{
		Title:     "Split independent work across cores",
		What:      "Process independent items (files, records, requests) on several cores, with a bounded pool.",
		Mechanism: measured(r.in, "The other cores are idle while one does everything. Where the items do not depend on each other, the work divides."),
		Change:    "Find the outermost loop over independent items and run its body in a pool sized from the items and the cores available. Keep results in input order if the output must stay the same.",
		Expected:  "up to the number of cores for the part that divides; the part that does not sets the limit",
		Risk:      Safe, Effort: "medium",
		Cautions: []string{"every worker holds its own memory: on a machine short of RAM, more workers can turn a slow run into one that swaps. Cap the pool and measure."},
	}
	out.software = []Item{
		{
			Title:     "Profile the hot loop before adding threads",
			What:      "Find where the one busy core spends its time, and make that cheaper first.",
			Mechanism: measured(r.in, "A program that is bound by one core is bound by what that core does per item: an algorithm that repeats work, or data laid out so that each step waits on memory. On low-end processors, with small caches and slow memory, the second is common, and threads do not fix either."),
			Change:    "Run the language's own profiler on the workload (NEXT names it). Look for a function that dominates, for work repeated inside a loop, and for structures walked by pointer where an array would do. Change that, in a copy.",
			Expected:  "often larger than threading gives, and it helps single-core machines too",
			Risk:      Safe, Effort: "medium",
		},
		split,
	}
	items, notes := jobItems(r, "This build tool starts one job at a time unless told otherwise, whatever the machine has.")
	out.hardware = append(out.hardware, items...)
	out.notes = append(out.notes, notes...)
	return out
}

// jobItems offers a parallel-jobs experiment for the build tools whose own default is one job.
func jobItems(r ruleInput, why string) (items []Item, notes []string) {
	fams := jobKnobs(r.st)
	if len(fams) == 0 {
		return nil, []string{"No machine setting makes a single-threaded program use more cores: that change is in its code (see SOFTWARE). The build tools that default to one job (make, cmake) would get a setting here; this workload is not one of them."}
	}
	n := max(1, max(r.p.CPUs, 1)-1)
	basis := "one core is left free for the rest of the machine"
	if r.m.Policy && r.m.ParallelJobs > 0 {
		n, basis = r.m.ParallelJobs, fmt.Sprintf("the count the policy's RAM budget allows at %d MB a job", r.m.PerJobMB)
	}
	if n < 2 {
		return nil, []string{"The workload's build tool runs one job at a time by default, but this machine only has room for one job, so no parallel-jobs experiment is offered. If its jobs are small, try a count yourself: jm lab try " + r.name + " -label jobs-2 -env MAKEFLAGS=-j2"}
	}
	for _, f := range fams {
		items = append(items, Item{
			Title:     fmt.Sprintf("Run %s at %d", f.name, n),
			What:      fmt.Sprintf("Let the build start %d jobs at once (%s).", n, basis),
			Mechanism: measured(r.in, why),
			Env:       f.set(n),
			Expected:  "faster, if the build has independent steps and each fits in memory",
			Risk:      Safe, Effort: "small",
			Cautions: []string{"each job needs its own memory: if the machine starts swapping the build gets slower, not faster. The lab's verdict will show it."},
		})
	}
	return items, nil
}

func ruleChatty(r ruleInput) ruleOutput {
	return ruleOutput{
		software: []Item{{
			Title:     "Write less by default",
			What:      "Lower the default log level and buffer what is still written.",
			Mechanism: measured(r.in, "Every line is formatted, copied and written, and a program that flushes per line waits for each one. Whoever reads the output pays again: a terminal has to draw it, and an AI agent has to spend context on it."),
			Change:    "Make the default level show results and problems only, with a flag for more. Write through a buffer and flush at the end or on a timer, not per line. Do not build log strings that the level will discard.",
			Expected:  "small on fast machines, real on slow terminals and disks; much less to read",
			Risk:      Safe, Effort: "small",
		}},
		hardware: []Item{{
			Title:     "Send its output to a file, not the terminal",
			What:      "Redirect the output when running it on this machine and read the end of the file.",
			Mechanism: measured(r.in, "A terminal is far slower than a file at taking text, and the program waits for it."),
			Change:    "sh: <command> > out.log 2>&1    PowerShell: <command> *> out.log    Or run it through jm exec, which keeps the whole log in a file and prints only the tail.",
			Verify:    "time the command both ways yourself: the lab already captures output without a terminal, so it cannot show this difference",
			Rollback:  "run it without the redirection",
			Risk:      Safe, Effort: "small",
		}},
	}
}

// gcIdea is the one built-in suggestion that no measurement backs. It is offered only where it can
// be judged for free, and it is labelled as what it is.
func gcIdea(p lab.Profile, st stack) (Item, bool) {
	if !st.golang || p.WarmSec < 0.2 || p.CPUPerWall < 0.7 {
		return Item{}, false
	}
	return Item{
		Scope:     Hardware,
		Title:     "Let the Go heap grow further between collections",
		What:      "Run the workload with the Go garbage collector's target doubled.",
		Mechanism: "Not measured: the profile cannot see how much of the CPU time is garbage collection. The program is written in Go and is busy computing; if it allocates heavily, collecting half as often trades memory for time.",
		Env:       []string{"GOGC=200"},
		Expected:  "unknown until judged: faster if collection is a real share of the work, no difference otherwise",
		Risk:      Safe, Effort: "small",
		Cautions: []string{"the heap can grow to about three times the live data instead of two: on a machine short of RAM that can cost more than it saves"},
	}, true
}

// nextSteps is what to do with the advice: how to find the hot path with tools the machine
// already has, and how a change gets a verdict.
func nextSteps(name string, st stack, profiled bool) []string {
	var out []string
	if !profiled {
		out = append(out, "Profile it first, so advice rests on measurements: jm lab profile "+name)
	}
	if st.golang {
		out = append(out, "Find the hot path (Go, nothing to install): go test -run '^$' -bench . -cpuprofile cpu.out <package>, then go tool pprof -top cpu.out")
	}
	if st.python {
		out = append(out, "Find slow start-up (Python): python -X importtime -c \"import <module>\" 2> imports.log    Find the hot path: python -m cProfile -s cumtime <script> > profile.txt")
	}
	if st.node {
		out = append(out, "Find the hot path (Node, built in): node --cpu-prof <script> writes a .cpuprofile file")
	}
	if st.cargo {
		out = append(out, "See where build time goes (Cargo, built in): cargo build --timings")
	}
	out = append(out,
		"Make each software change in a COPY of the folder, never in the original, then: jm lab try "+name+" -label <short-name> -dir <copy>. The lab times it against the original, checks the output still matches, and gives the verdict.",
		"After adopting anything: jm lab profile "+name+" and then jm advise "+name+" again. Advice follows the measurements.")
	return out
}
