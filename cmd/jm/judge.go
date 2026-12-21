package main

// Isolation between the judged and the judge: `jm judge` (where judged commands run, and the
// spool through which a party that cannot read JM_HOME asks for a verdict) and `jm box` (run a
// command, typically an agent, in a container that does not see JM_HOME). See JUDGE.md.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"junkmaxxer/internal/gate"
	"junkmaxxer/internal/judge"
	"junkmaxxer/internal/sandbox"
	"junkmaxxer/internal/store"
)

const judgeUsage = `usage:
  jm judge status                              where judged commands run, the engine, the image, the spool
  jm judge set [-mode none|container] [-engine E] [-image I] [-network[=false]] [-memory-mb N] [-cpus N] [-user U] [-spool DIR]
  jm judge serve [-poll 2s]                    answer requests from the spool until interrupted
  jm judge once                                answer the oldest waiting request, if any
  jm judge submit check [-dir D]               (client) ask for a check of a repository
  jm judge submit lab-try -name N -label L [-dir D] [-env K=V]...
                                               (client) ask for a variant to be judged
                                               submit takes: -spool DIR (or JM_SPOOL), -wait 30m, -json
  jm judge verify <result.json>                is this result the judge's, unedited?`

// kvList is a repeatable KEY=VALUE flag.
type kvList []string

func (l *kvList) String() string     { return strings.Join(*l, " ") }
func (l *kvList) Set(s string) error { *l = append(*l, s); return nil }

func cmdJudge(args []string) error {
	if len(args) == 0 {
		args = []string{"status"}
	}
	// submit is the client. It must work where there is no JM_HOME at all, so it is handled
	// before anything asks for the home.
	if args[0] == "submit" {
		return judgeSubmit(args[1:])
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	switch args[0] {
	case "status":
		return judgeStatus(home)
	case "set":
		return judgeSet(home, args[1:])
	case "warm":
		return judgeWarm(home, args[1:])
	case "serve", "once":
		fs := flag.NewFlagSet("judge "+args[0], flag.ContinueOnError)
		poll := fs.Duration("poll", 2*time.Second, "how often to look for new requests")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		spool, err := judge.SpoolDir(home)
		if err != nil {
			return err
		}
		sb, err := sandbox.Open(home)
		if err != nil {
			return err
		}
		j := judge.Judge{Home: home, Spool: spool, Sandbox: &sb}
		if args[0] == "once" {
			res, handled, err := j.ProcessOne(context.Background())
			if err != nil {
				return err
			}
			if !handled {
				fmt.Println("no request is waiting in", spool)
				return nil
			}
			printJudged(spool, res)
			return nil
		}
		if err := judge.Ensure(home, spool); err != nil {
			return err
		}
		fmt.Printf("judging requests from %s\njudged commands run: %s\nstop with Ctrl-C\n", spool, sb.Describe())
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		// After the first interrupt, hand the signal back: a second one ends the process even
		// if a judged command is slow to die.
		go func() { <-ctx.Done(); stop() }()
		lastErr := ""
		return j.Serve(ctx, *poll, func(res judge.Result, err error) {
			if err != nil {
				// Trouble is retried at every poll; say it once, not once per poll.
				if err.Error() != lastErr {
					fmt.Fprintln(os.Stderr, "jm judge:", err)
				}
				lastErr = err.Error()
				return
			}
			lastErr = ""
			printJudged(spool, res)
		})
	case "verify":
		if len(args) != 2 {
			return errors.New("usage: jm judge verify <result.json>")
		}
		res, err := judge.Verify(home, args[1])
		if err != nil {
			return err
		}
		fmt.Printf("result %s is the judge's own and unedited (%s)\n", res.ID, res.Time.Local().Format("2006-01-02 15:04"))
		printJudgeVerdict(res)
		if res.Check != nil {
			// The signature says what the judge saw then. Whether the code is still that code
			// is a separate question, which the gate's own receipt answers.
			if p, lerr := gate.Latest(home, res.Check.Root); lerr == nil && filepath.Base(p) == "receipt-"+res.Check.ID+".json" {
				if _, verr := gate.Verify(home, p); verr != nil {
					fmt.Println("note:", verr)
				} else {
					fmt.Println("the code on disk is still the code that was checked")
				}
			} else {
				fmt.Println("note: a newer check of that repository exists, or its receipt is gone; this result is not about the code as it is now")
			}
		}
		if res.Error != "" || res.Verdict == "FAIL" {
			return exitCode(1)
		}
		return nil
	}
	return errors.New(judgeUsage)
}

func judgeStatus(home string) error {
	c, err := sandbox.Load(home)
	if err != nil {
		return err
	}
	sb, err := sandbox.Open(home)
	if err != nil {
		return err
	}
	if c.Mode == sandbox.ModeContainer {
		fmt.Println("mode:     container (judged commands run in a container that does not see JM_HOME)")
	} else {
		fmt.Println("mode:     none (judged commands run directly on this machine, as you: no isolation)")
	}
	if engine, err := sb.Engine(); err == nil {
		fmt.Println("engine:   found:", engine)
	} else {
		fmt.Println("engine:   not found:", err)
	}
	if c.Image == "" {
		fmt.Println("image:    not set (jm judge set -image NAME; nothing is pulled for you)")
	} else {
		fmt.Println("image:    " + c.Image)
	}
	if c.Mode == sandbox.ModeContainer || c.Image != "" {
		net := "off"
		if c.Network {
			net = "on"
		}
		fmt.Println("network:  " + net + " for judged commands")
		switch {
		case c.MemoryMB > 0:
			fmt.Printf("memory:   %d MB\n", c.MemoryMB)
		case sb.Config.MemoryMB > 0:
			fmt.Printf("memory:   %d MB (the policy's job RAM)\n", sb.Config.MemoryMB)
		default:
			fmt.Println("memory:   not capped (no -memory-mb and no policy)")
		}
		if c.CPUs > 0 {
			fmt.Println("cpus:     " + strconv.FormatFloat(c.CPUs, 'f', -1, 64))
		} else {
			fmt.Println("cpus:     not capped")
		}
		if c.User != "" {
			fmt.Println("user:     " + c.User)
		}
	}
	spool, err := judge.SpoolDir(home)
	if err != nil {
		return err
	}
	if n, err := judge.Pending(spool); err == nil {
		fmt.Printf("spool:    %s (%d waiting)\n", spool, n)
	} else {
		fmt.Printf("spool:    %s (not created yet; jm judge serve creates it)\n", spool)
	}
	return nil
}

func judgeSet(home string, args []string) error {
	fs := flag.NewFlagSet("judge set", flag.ContinueOnError)
	mode := fs.String("mode", "", "none (run judged commands directly) or container")
	engine := fs.String("engine", "", "container program; \"auto\" = docker if found, else podman")
	image := fs.String("image", "", "container image that can build and run what is judged; you pull it, jm never does")
	network := fs.Bool("network", false, "give judged commands network access (default off)")
	memory := fs.Int64("memory-mb", 0, "container RAM cap in MB; 0 = the policy's job RAM")
	cpus := fs.Float64("cpus", 0, "container CPU cap; 0 = none")
	user := fs.String("user", "", "run containers as this UID:GID; \"default\" = the image's user")
	spool := fs.String("spool", "", "folder for requests and results, outside JM_HOME; \"default\" = beside the home")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(judgeUsage)
	}
	c, err := sandbox.Load(home)
	if err != nil {
		return fmt.Errorf("%w (fix or delete %s)", err, sandbox.Path(home))
	}
	var perr error
	fs.Visit(func(f *flag.Flag) { // only what was given changes
		switch f.Name {
		case "mode":
			c.Mode = *mode
		case "engine":
			if c.Engine = *engine; *engine == "auto" {
				c.Engine = ""
			}
		case "image":
			c.Image = *image
		case "network":
			c.Network = *network
		case "memory-mb":
			c.MemoryMB = *memory
		case "cpus":
			c.CPUs = *cpus
		case "user":
			if c.User = *user; *user == "default" {
				c.User = ""
			}
		case "spool":
			if c.Spool = ""; *spool != "default" {
				c.Spool, perr = filepath.Abs(*spool)
			}
		}
	})
	if perr != nil {
		return perr
	}
	if err := sandbox.Save(home, c); err != nil {
		return err
	}
	return judgeStatus(home)
}

func printJudgeVerdict(res judge.Result) {
	switch {
	case res.Error != "":
		fmt.Println("not judged:", res.Error)
	case res.Check != nil:
		fmt.Printf("check of %s: %s\n", res.Check.Root, res.Verdict)
		for _, c := range res.Check.Checks {
			fmt.Printf("  %-10s %-12s %6.1fs  %s\n", strings.ToUpper(c.Status), c.Name, c.Seconds, c.Summary)
		}
		if res.Verdict == "INCOMPLETE" {
			fmt.Println("  INCOMPLETE means nothing failed, but something could not be checked; it is not a pass.")
		}
	case res.LabTry != nil:
		d := res.LabTry.Decision
		fmt.Printf("lab-try %s / %s: %s", res.LabTry.Target, res.LabTry.Variant.Label, strings.ToUpper(res.Verdict))
		if res.LabTry.Reason != "" {
			fmt.Printf(" (%s)", res.LabTry.Reason)
		} else {
			fmt.Printf(" (%+.1f%%)", d.DeltaPct)
		}
		fmt.Printf(", %d command(s), %.1fs\n", res.LabTry.Runs, res.LabTry.SpentSec)
	}
	if res.Sandbox != "" && res.Error == "" {
		fmt.Println("judged commands ran:", res.Sandbox)
	}
}

func printJudged(spool string, res judge.Result) {
	fmt.Printf("%s  request %s\n", time.Now().Format("15:04:05"), res.ID)
	printJudgeVerdict(res)
	fmt.Println("result:", judge.ResultPath(spool, res.ID))
}

// judgeSubmit is the client. It reads the spool's location from -spool or JM_SPOOL. Only when
// neither is given does it look at the home's settings, which is a convenience for an operator
// on the judge's own account; inside a box JM_SPOOL is always set.
func judgeSubmit(args []string) error {
	if len(args) == 0 || (args[0] != judge.KindCheck && args[0] != judge.KindLabTry) {
		return errors.New(judgeUsage)
	}
	kind := args[0]
	fs := flag.NewFlagSet("judge submit "+kind, flag.ContinueOnError)
	spool := fs.String("spool", os.Getenv(sandbox.SpoolEnv), "the judge's spool folder (default: $JM_SPOOL)")
	wait := fs.Duration("wait", 30*time.Minute, "how long to wait for the verdict; 0 = submit and return")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	dir := fs.String("dir", "", "check: the repository (default: here). lab-try: the modified copy")
	name := fs.String("name", "", "lab-try: the lab target")
	label := fs.String("label", "", "lab-try: a short name for this idea")
	var env kvList
	fs.Var(&env, "env", "lab-try: KEY=VALUE setting for the variant's runs (repeatable)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(judgeUsage)
	}
	if *spool == "" {
		home, err := store.Home()
		if err != nil {
			return err
		}
		if *spool, err = judge.SpoolDir(home); err != nil {
			return err
		}
	}
	req := judge.Request{Kind: kind}
	if kind == judge.KindCheck && *dir == "" {
		*dir = "."
	}
	if *dir != "" {
		abs, err := filepath.Abs(*dir)
		if err != nil {
			return err
		}
		// Inside a box this path is the container's. The judge is on the host and needs the
		// host's name for the same folder; the box was told the mapping.
		if m := os.Getenv(sandbox.PathMapEnv); m != "" {
			host, ok := sandbox.HostPath(m, filepath.ToSlash(abs))
			if !ok {
				return fmt.Errorf("%s is not inside a folder this box shares with the host, so the judge cannot reach it", abs)
			}
			abs = host
		}
		req.Dir = abs
	}
	if kind == judge.KindLabTry {
		req.Target, req.Label, req.Env = *name, *label, env
	}
	id, err := judge.NewID()
	if err != nil {
		return err
	}
	req.ID = id
	raw, err := judge.Encode(req)
	if err != nil {
		return err
	}
	if _, err := judge.Submit(*spool, req); err != nil {
		return err
	}
	path := judge.ResultPath(*spool, id)
	if *wait <= 0 {
		fmt.Printf("submitted %s; the result will appear at %s\n", id, path)
		return nil
	}
	fmt.Fprintf(os.Stderr, "submitted %s; waiting up to %s for the judge...\n", id, *wait)
	res, err := judge.Wait(*spool, id, *wait)
	if err != nil {
		return err
	}
	if res.RequestSHA != judge.Digest(raw) {
		return fmt.Errorf("%s does not answer the request that was submitted (its request digest differs)", path)
	}
	if *asJSON {
		if err := printJSON(res); err != nil {
			return err
		}
	} else {
		printJudgeVerdict(res)
		fmt.Println("result:", path)
		fmt.Println("(not verified here: that takes the judge's key. The operator runs: jm judge verify <result>)")
	}
	if res.Error != "" || res.Verdict == "FAIL" {
		return exitCode(1)
	}
	return nil
}

// shellWord quotes one argument for display, so a printed command can be read back unambiguously.
func shellWord(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n\"'\\$&|;<>()*?[]{}!#~`") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// cmdBox runs a command inside the configured container: the work folder read-write, the spool
// read-write, JM_HOME not there at all. It never runs the command unboxed.
func cmdBox(args []string) error {
	fs := flag.NewFlagSet("box", flag.ContinueOnError)
	dir := fs.String("dir", ".", "the work folder: the one folder of this machine the boxed command can read and change")
	net := fs.Bool("net", false, "give the boxed command network access (an agent that calls a model API needs it)")
	show := fs.Bool("print", false, "print the engine command instead of running it")
	var env kvList
	fs.Var(&env, "env", "KEY=VALUE to set inside the box (repeatable); nothing else of your environment gets in")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("usage: jm box [-dir D] [-net] [-env K=V]... [-print] -- <command> ...")
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	sb, err := sandbox.Open(home)
	if err != nil {
		return err
	}
	work, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	spool, err := judge.SpoolDir(home)
	if err != nil {
		return err
	}
	if err := judge.Ensure(home, spool); err != nil {
		return err
	}
	// The box's network is its own switch: off unless asked for here, whatever judged commands get.
	sb.Config.Network = *net
	tty := isTerminal(os.Stdin) && isTerminal(os.Stdout)
	c, err := sb.Container(sandbox.Spec{Argv: fs.Args(), Dir: work, Env: env, Mounts: []sandbox.Mount{{Host: work}},
		Spool: spool, Interactive: true, TTY: tty})
	if err != nil {
		return fmt.Errorf("not run: a box needs a container, and %w", err)
	}
	for _, k := range c.Dropped {
		fmt.Fprintf(os.Stderr, "jm box: %s was not passed into the box (JM_ settings are the judge's)\n", k)
	}
	if !sb.Contained() {
		fmt.Fprintln(os.Stderr, "jm box: warning: judged commands still run directly on this machine (mode none). Code the boxed program hands to the judge is executed outside the box, with JM_HOME in reach. Close that with: jm judge set -mode container")
	}
	if *show {
		words := make([]string, len(c.Argv))
		for i, a := range c.Argv {
			words[i] = shellWord(a)
		}
		fmt.Println(strings.Join(words, " "))
		return nil
	}
	cmd := exec.Command(c.Argv[0], c.Argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	// An interrupt goes to the engine's client along with this process; it passes it on to the
	// container. This process only has to outlive it to report the exit status.
	signal.Ignore(os.Interrupt)
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exitCode(exit.ExitCode())
	}
	return err
}

// judgeWarm builds an image that already contains what every check would otherwise rebuild (the
// compiled standard library and vet's facts, for Go), and makes it the judge's image.
func judgeWarm(home string, args []string) error {
	fs := flag.NewFlagSet("judge warm", flag.ContinueOnError)
	from := fs.String("from", "", "image to start from (default: the one set now, or the one it was warmed from)")
	var extra multi
	fs.Var(&extra, "run", "an extra shell command to run in the image, for example fetching dependencies (repeatable)")
	apply := fs.Bool("apply", false, "build it and switch to it (without this, only the plan is printed)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	sb, err := sandbox.Open(home)
	if err != nil {
		return err
	}
	base := *from
	if base == "" {
		base = sb.Config.WarmedFrom
	}
	if base == "" {
		base = sb.Config.Image
	}
	if base == "" {
		return errors.New("no image to start from: jm judge warm -from IMAGE (an image you have pulled that can build what is judged)")
	}
	w, err := sb.WarmImage(base, extra)
	if err != nil {
		return err
	}
	fmt.Printf("Would build image %s with:\n  %s\nfrom this recipe:\n\n%s\n", w.Tag, strings.Join(w.Argv, " "), indent(w.Dockerfile))
	fmt.Println("Nothing of what is judged goes into it. A fresh container starts from this image, so each check")
	fmt.Println("finds the compiled standard library instead of rebuilding it, and cannot alter it for the next.")
	if !*apply {
		fmt.Println("\nNothing was changed. Add -apply to build it and use it.")
		return nil
	}
	cmd := exec.Command(w.Argv[0], w.Argv[1:]...)
	cmd.Stdin = strings.NewReader(w.Dockerfile)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	start := time.Now()
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("the image build failed: %w", err)
	}
	cfg := sb.Config
	cfg.Image, cfg.WarmedFrom = w.Tag, base
	if err := sandbox.Save(home, cfg); err != nil {
		return err
	}
	fmt.Printf("built %s in %.0fs and switched to it (was %s). Undo: jm judge set -image %s\n", w.Tag, time.Since(start).Seconds(), base, base)
	return nil
}
