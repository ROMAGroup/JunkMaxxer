package main

// The always-on side of jm: the two switches (on/off, agent), the background service (daemon),
// its self-correction (evolve) and the anti-cheat check gate (check).

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"junkmaxxer/internal/agent"
	"junkmaxxer/internal/autostart"
	"junkmaxxer/internal/control"
	"junkmaxxer/internal/daemon"
	"junkmaxxer/internal/deploy"
	"junkmaxxer/internal/evolve"
	"junkmaxxer/internal/gate"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/remote"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/watch"
)

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// editControl loads control.json, applies f and saves it.
func editControl(f func(*control.Control) error) (string, control.Control, error) {
	home, err := store.Home()
	if err != nil {
		return "", control.Control{}, err
	}
	c, err := control.Load(home)
	if err != nil {
		return home, c, fmt.Errorf("%w (fix or delete %s)", err, control.Path(home))
	}
	if err := f(&c); err != nil {
		return home, c, err
	}
	return home, c, control.Save(home, c)
}

func printSwitches(home string, c control.Control) {
	fmt.Printf("JunkMaxxer: %s\n", onOff(c.Enabled))
	agentLine := onOff(c.Agent.Enabled)
	if c.Agent.Enabled && !c.Enabled {
		agentLine = "on, but not running because JunkMaxxer is off"
	}
	fmt.Printf("agent:      %s (%s)\n", agentLine, c.Agent.Provider)
	if s, alive := daemon.Running(home, time.Now()); alive {
		fmt.Printf("service:    running, pid %d, %s\n", s.PID, s.State)
	} else {
		fmt.Println("service:    not running (jm daemon install -apply makes it start at sign-in; jm daemon start starts it now)")
	}
}

func cmdOn(args []string) error {
	if len(args) != 0 {
		return errors.New("usage: jm on")
	}
	home, c, err := editControl(func(c *control.Control) error { c.Enabled = true; return nil })
	if err != nil {
		return err
	}
	printSwitches(home, c)
	return nil
}

func cmdOff(args []string) error {
	if len(args) != 0 {
		return errors.New("usage: jm off")
	}
	home, c, err := editControl(func(c *control.Control) error { c.Enabled = false; return nil })
	if err != nil {
		return err
	}
	printSwitches(home, c)
	fmt.Println("The service process stays up and idle, and resumes at jm on. Job throttles it set no longer apply.")
	return nil
}

func cmdAgent(args []string) error {
	if len(args) == 0 {
		args = []string{"status"}
	}
	switch args[0] {
	case "on", "off":
		home, c, err := editControl(func(c *control.Control) error { c.Agent.Enabled = args[0] == "on"; return nil })
		if err != nil {
			return err
		}
		printSwitches(home, c)
		return nil
	case "status":
		home, c, err := editControl(func(*control.Control) error { return nil })
		if err != nil {
			return err
		}
		printSwitches(home, c)
		used, _ := agent.Recent(home, time.Now())
		fmt.Printf("provider:   %s\n", c.Agent.Provider)
		switch c.Agent.Provider {
		case control.ProviderSubscription, control.ProviderCommand:
			argv := c.Agent.Command
			if len(argv) == 0 {
				argv = agent.DefaultCommand(c.Agent.Model)
			}
			fmt.Printf("command:    %s\n", joinCommand(argv))
			explore := c.Agent.ExploreCommand
			if len(explore) == 0 && argv[0] == "claude" {
				explore = agent.DefaultExploreCommand(c.Agent.Model)
			}
			if len(explore) > 0 {
				fmt.Printf("explore:    %s   (read-only, only for jm advise -explore)\n", joinCommand(explore))
			} else {
				fmt.Println("explore:    not set (jm advise -explore needs jm agent set -explore-command \"...\")")
			}
		case control.ProviderHTTP:
			fmt.Printf("endpoint:   %s, model %s, key from $%s (set: %v; a local server needs none)\n", agent.ShowURL(c.Agent.URL), c.Agent.Model, c.Agent.APIKeyEnv, os.Getenv(c.Agent.APIKeyEnv) != "")
		default:
			fmt.Printf("model:      %s, key from $%s (set: %v)\n", c.Agent.Model, c.Agent.APIKeyEnv, os.Getenv(c.Agent.APIKeyEnv) != "")
		}
		fmt.Printf("calls:      %d in the last 24h, limit %d\n", used, c.Agent.MaxCallsPerDay)
		return nil
	case "set":
		fs := flag.NewFlagSet("agent set", flag.ContinueOnError)
		provider := fs.String("provider", "", "subscription (a signed-in agent CLI; usage goes to that plan), api (an Anthropic API key), command (any other agent harness run as a command) or http (an OpenAI-compatible chat-completions endpoint, local or remote)")
		model := fs.String("model", "", "model id")
		keyEnv := fs.String("api-key-env", "", "name of the environment variable holding the API key (the key itself is never stored)")
		maxCalls := fs.Int64("max-calls", -1, "most model calls in any 24 hours (0..48)")
		command := fs.String("command", "", "the harness command line (quotes group words; {prompt} marks where the prompt goes, otherwise it is written to stdin); \"default\" restores the built-in one")
		harness := fs.String("harness", "", "a known agent harness, which sets the provider and its command: "+strings.Join(agent.Harnesses(), ", "))
		url := fs.String("url", "", "http provider: base address of the endpoint, for example http://localhost:11434/v1")
		explore := fs.String("explore-command", "", "command that lets the harness READ the folder it is started in, and change nothing, for jm advise -explore; \"default\" restores the built-in one")
		timeout := fs.Int64("timeout", 0, "seconds to wait for one answer (10..900)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("unexpected argument %q (quote a command line: -command \"tool arg arg\")", fs.Arg(0))
		}
		home, c, err := editControl(func(c *control.Control) error {
			if *provider != "" {
				// The stored command belongs to the old provider. Kept, it would send prompts to
				// another vendor than the one just chosen.
				if *provider != control.ProviderCommand && *provider != c.Agent.Provider {
					c.Agent.Command, c.Agent.Harness, c.Agent.ExploreCommand = nil, "", nil
				}
				c.Agent.Provider = *provider
			}
			if p := c.Agent.Provider; *command != "" && *harness == "" && (p == control.ProviderHTTP || p == control.ProviderAPI) {
				return fmt.Errorf("the %s provider runs no command; add -provider command (or subscription) to use -command", p)
			}
			if *model != "" {
				c.Agent.Model = *model
			}
			if *keyEnv != "" {
				c.Agent.APIKeyEnv = *keyEnv
			}
			if *maxCalls >= 0 {
				c.Agent.MaxCallsPerDay = *maxCalls
			}
			if *timeout > 0 {
				c.Agent.TimeoutSec = *timeout
			}
			if *url != "" {
				c.Agent.URL = strings.TrimRight(*url, "/")
			}
			if *harness != "" {
				// A preset's model flag only gets a model named in this same command: the stored
				// default is a Claude model id, which another vendor's harness would reject.
				argv, ok := agent.Harness(*harness, *model)
				if !ok {
					return fmt.Errorf("unknown harness %q: the presets are %s; any other tool works with -provider command -command \"...\"", *harness, strings.Join(agent.Harnesses(), ", "))
				}
				c.Agent.Harness, c.Agent.ExploreCommand = *harness, nil
				if *harness == "claude" {
					c.Agent.Provider, c.Agent.Command = control.ProviderSubscription, nil
				} else {
					c.Agent.Provider, c.Agent.Command = control.ProviderCommand, argv
				}
			}
			switch {
			case *command == "default":
				c.Agent.Command, c.Agent.Harness = nil, ""
			case *command != "":
				argv, err := splitCommand(*command)
				if err != nil {
					return err
				}
				c.Agent.Command, c.Agent.Harness = argv, ""
			}
			switch {
			case *explore == "default":
				c.Agent.ExploreCommand = nil
			case *explore != "":
				argv, err := splitCommand(*explore)
				if err != nil {
					return err
				}
				c.Agent.ExploreCommand = argv
			}
			if c.Agent.Provider == control.ProviderHTTP && c.Agent.Model == control.DefaultModel && *model == "" {
				return errors.New("the http provider needs -model: the name of a model that endpoint serves")
			}
			return nil
		})
		if err != nil {
			return err
		}
		printSwitches(home, c)
		if c.Agent.Provider == control.ProviderCommand || len(c.Agent.Command) > 0 {
			fmt.Printf("command:    %s\n", joinCommand(c.Agent.Command))
			fmt.Println("Check it answers in the agreed form before relying on it: jm agent test")
		}
		return nil
	case "test":
		home, c, err := editControl(func(*control.Control) error { return nil })
		if err != nil {
			return err
		}
		cl, err := agent.New(c.Agent, os.Getenv)
		if err != nil {
			return err
		}
		fmt.Printf("asking the %s provider (%s) one question; this counts as one call...\n", c.Agent.Provider, cl.Describe())
		start := time.Now()
		text, err := agent.Ask(context.Background(), home, c.Agent, cl, "test",
			"You are a connectivity check. Answer with exactly the JSON object asked for and nothing else.",
			`Reply with {"ok": true, "sum": <the value of 17 + 25>}`)
		if err != nil {
			return err
		}
		raw, jerr := agent.ExtractJSON(text)
		fmt.Printf("answer in %.1fs: %s\n", time.Since(start).Seconds(), trunc(strings.TrimSpace(agent.Plain(text)), 200))
		if jerr != nil || !strings.Contains(string(raw), "42") {
			return errors.New("the provider answered, but not with the JSON that was asked for; proposals from it would be discarded")
		}
		fmt.Println("the provider works and follows the answer format")
		return nil
	}
	return errors.New("usage: jm agent on|off|status|test|set [-provider subscription|api|command|http] [-harness NAME] [-model M] [-api-key-env NAME] [-url U] [-command \"...\"] [-explore-command \"...\"] [-max-calls N] [-timeout SEC]")
}

// splitCommand splits a command line into arguments. Double or single quotes group words, and an
// empty pair of quotes is an empty argument (some tools need one, as in --tools "").
func splitCommand(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	quote, open := rune(0), false
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, open = r, true
		case r == ' ' || r == '\t':
			if open {
				out, open = append(out, cur.String()), false
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
			open = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unclosed %c in the command line", quote)
	}
	if open {
		out = append(out, cur.String())
	}
	if len(out) == 0 {
		return nil, errors.New("the command line is empty")
	}
	return out, nil
}

// joinCommand shows a command line so that splitCommand would read it back the same. An argument
// holding one kind of quote is wrapped in the other. One holding both cannot be written for
// splitCommand at all (it has no escape), so that one is shown as it is, for reading only.
func joinCommand(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		switch {
		case strings.Contains(a, `"`) && !strings.Contains(a, "'"):
			a = "'" + a + "'"
		case a == "" || strings.ContainsAny(a, " \t'"):
			a = `"` + a + `"`
		}
		parts[i] = a
	}
	return strings.Join(parts, " ")
}

// serviceBinary is where the service's own copy of jm lives, so rebuilding or moving the jm you
// run by hand never breaks (or is blocked by) the running service.
func serviceBinary(home string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "service", "jm-service"+filepath.Ext(exe)), nil
}

func launcher(home, kind string) (autostart.Entry, error) {
	bin, err := serviceBinary(home)
	if err != nil {
		return autostart.Entry{}, err
	}
	jmHome := ""
	if os.Getenv("JM_HOME") != "" {
		jmHome = home
	}
	return autostart.Pick(autostart.Detect(autostart.Real(), bin, jmHome), kind)
}

// busyWait is how long an update waits for a service that is measuring.
var busyWait = 10 * time.Minute

// stopWait is how long a service that is not measuring takes at most to notice a request.
var stopWait = 3 * daemon.Tick

// updateService gives an installed service this very build. One that was stopped stays stopped, and
// where none is installed nothing happens.
func updateService(home string) error {
	bin, err := serviceBinary(home)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	have := deploy.FileSHA256(bin)
	if have == "" {
		fmt.Println("the background service is not installed; nothing to update")
		return nil
	}
	if have == deploy.FileSHA256(exe) {
		fmt.Println("the background service already is this build")
		return nil
	}
	was, err := stopService(home)
	if err != nil && was { // asked to stop, but busy measuring: giving up now would leave it off
		gone := func() bool { _, alive := daemon.Running(home, time.Now()); return !alive }
		if !waitFor(busyWait, gone) {
			// Left in place, the request would end the service later, with nobody to start it again.
			daemon.WithdrawStop(home)
			if time.Sleep(time.Second); !gone() {
				return fmt.Errorf("the service is still busy, so it keeps running the old build; try again later: %w", err)
			}
		}
		err = nil
	}
	if err != nil {
		return err
	}
	next := bin + ".new" // a full disk or a lost power supply must not leave half a service
	if err = copyFile(exe, next); err == nil {
		err = whenFree(func() error { return os.Rename(next, bin) })
	}
	if err != nil {
		_ = os.Remove(next)
		if was {
			_ = cmdDaemon([]string{"start"}) // the old one is better than none
		}
		return fmt.Errorf("copy the service binary: %w", err)
	}
	fmt.Println("the background service now is this build")
	if was {
		return cmdDaemon([]string{"start"})
	}
	return nil
}

func waitFor(d time.Duration, cond func() bool) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}

// whenFree repeats a change to the service's binary for a while: a service that has just said it is
// stopped may still be ending what it ran for the paired computer, and Windows does not let a
// running program be replaced.
func whenFree(f func() error) (err error) {
	waitFor(15*time.Second, func() bool { err = f(); return err == nil })
	return err
}

func stopService(home string) (bool, error) {
	was, err := daemon.RequestStop(home, time.Now())
	if err != nil || !was {
		return was, err
	}
	if !waitFor(stopWait, func() bool { _, alive := daemon.Running(home, time.Now()); return !alive }) {
		return true, fmt.Errorf("the service did not stop within %s; it may be in the middle of a canary run, try again shortly", stopWait)
	}
	return true, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		return err
	}
	_, cerr := io.Copy(out, in)
	if err := out.Close(); cerr == nil {
		cerr = err
	}
	return cerr
}

func cmdDaemon(args []string) error {
	home, err := store.Home()
	if err != nil {
		return err
	}
	if len(args) == 0 {
		args = []string{"status"}
	}
	switch args[0] {
	case "run":
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		log := daemon.Log{Home: home}
		// Work for the paired computer (jm remote). It only does anything where that was allowed.
		rctx, stop := context.WithCancel(ctx)
		dev := &remote.Device{Home: home, Name: deviceName(), Version: version, JM: newInstaller(home).Cur(), Elevated: remote.Elevated,
			Log: func(format string, args ...any) {
				fmt.Fprintf(log, time.Now().UTC().Format("2006-01-02 15:04:05")+"Z "+format+"\n", args...)
			}}
		ended := make(chan struct{})
		if _, alive := daemon.Running(home, time.Now()); !alive { // else Run below refuses to start
			go func() { defer close(ended); dev.Serve(rctx) }()
		} else {
			close(ended)
		}
		err := daemon.Run(ctx, home, daemon.Real(log))
		stop()
		select { // its commands end with it
		case <-ended:
		case <-time.After(10 * time.Second):
		}
		return err
	case "once":
		c, err := control.Load(home)
		if err != nil {
			return err
		}
		rep, err := daemon.Cycle(context.Background(), home, c, daemon.Real(nil), true)
		if err != nil {
			return err
		}
		fmt.Printf("sample: %.0f MB/s one core, fsync %.2f ms, cost %d ms\n", rep.Sample.CPUMBs, rep.Sample.FsyncMs, rep.Sample.CostMs)
		printFindings(rep.Findings)
		fmt.Printf("proposer: %s\n", rep.Proposer)
		for _, e := range rep.Entries {
			printEntry(e)
		}
		for _, d := range rep.Dropped {
			fmt.Println("discarded agent proposal:", d)
		}
		if rep.Note != "" {
			fmt.Println(rep.Note)
		}
		return nil
	case "status":
		c, cerr := control.Load(home)
		if cerr != nil {
			fmt.Println("control file unreadable (treated as off):", cerr)
			c = control.Default()
		}
		printSwitches(home, c)
		s, ok := daemon.ReadStatus(home)
		if !ok {
			return nil
		}
		fmt.Printf("interval:   %ds, cycles so far %d, automatic changes %s\n", c.IntervalSec, s.Cycles, onOff(c.AutoApply))
		if s.LastSample != nil {
			fmt.Printf("last sample: %.0f MB/s one core, fsync %.2f ms (%s)\n", s.LastSample.CPUMBs, s.LastSample.FsyncMs, s.LastSample.Time.Local().Format("15:04:05"))
		}
		if s.LastError != "" {
			fmt.Println("last error:", s.LastError)
		}
		printFindings(s.Findings)
		return nil
	case "log":
		fs := flag.NewFlagSet("daemon log", flag.ContinueOnError)
		n := fs.Int("n", 30, "lines")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		for _, l := range daemon.Tail(home, *n) {
			fmt.Println(l)
		}
		return nil
	case "stop":
		was, err := stopService(home)
		if err != nil {
			return err
		}
		if !was {
			fmt.Println("the service is not running")
			return nil
		}
		fmt.Println("service stopped (it starts again at next sign-in if installed; jm daemon uninstall -apply removes that)")
		return nil
	case "start":
		if s, alive := daemon.Running(home, time.Now()); alive {
			fmt.Printf("already running, pid %d\n", s.PID)
			return nil
		}
		e, err := launcher(home, "")
		if err != nil {
			return err
		}
		if _, err := os.Stat(e.File); err != nil {
			return errors.New("the service is not installed yet: jm daemon install -apply")
		}
		// No pipes: the service is a descendant of this command and would inherit them, and
		// waiting for a pipe the service holds open means waiting for the service to exit.
		if err := exec.Command(e.Start[0], e.Start[1:]...).Run(); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(e.Start, " "), err)
		}
		if !waitFor(15*time.Second, func() bool { _, alive := daemon.Running(home, time.Now()); return alive }) {
			return fmt.Errorf("the launcher ran but the service did not report in within 15s; see %s", daemon.LogPath(home))
		}
		s, _ := daemon.ReadStatus(home)
		fmt.Printf("service running, pid %d\n", s.PID)
		return nil
	case "update":
		return updateService(home)
	case "install", "uninstall":
		fs := flag.NewFlagSet("daemon "+args[0], flag.ContinueOnError)
		apply := fs.Bool("apply", false, "do it (without this, only show what would be done)")
		kind := fs.String("kind", "", "launcher to use: windows-startup, systemd-user or launchd-agent (default: the first one found)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		e, err := launcher(home, *kind)
		if err != nil {
			return err
		}
		bin, _ := serviceBinary(home)
		exe, _ := os.Executable()
		if args[0] == "uninstall" {
			fmt.Printf("Launcher: %s\nWould stop the service, then remove %s (and %v if present)\n", e.Kind, e.File, e.Stale)
			for _, c := range e.Disable {
				fmt.Println("and run:", strings.Join(c, " "))
			}
			if !*apply {
				fmt.Println("\nNothing was changed. Add -apply to do it.")
				return nil
			}
			if _, err := stopService(home); err != nil {
				return err
			}
			for _, c := range e.Disable {
				if out, err := exec.Command(c[0], c[1:]...).CombinedOutput(); err != nil {
					fmt.Printf("warning: %s: %v: %s\n", strings.Join(c, " "), err, strings.TrimSpace(string(out)))
				}
			}
			for _, f := range append([]string{e.File}, e.Stale...) {
				if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
			fmt.Println("removed. The service will no longer start at sign-in. Settings and history in", home, "are untouched.")
			return nil
		}
		fmt.Printf("Launcher: %s (%s)\n", e.Kind, e.Note)
		fmt.Printf("Would copy %s\n        to %s (the service's own copy)\n", exe, bin)
		if e.CopyFrom != "" {
			fmt.Printf("Would copy the compiled launcher %s\n        to %s\n", e.CopyFrom, e.File)
		} else {
			fmt.Printf("Would write %s:\n\n%s\n", e.File, indent(e.Content))
		}
		for _, f := range e.Stale {
			if _, err := os.Stat(f); err == nil {
				fmt.Println("Would remove the launcher it replaces:", f)
			}
		}
		fmt.Println("Then start it with:", strings.Join(e.Start, " "))
		fmt.Println("Per-user only: no administrator rights, no system-wide setting. Undo: jm daemon uninstall -apply")
		if !*apply {
			fmt.Println("\nNothing was changed. Add -apply to do it.")
			return nil
		}
		if _, err := stopService(home); err != nil {
			return err
		}
		if err := whenFree(func() error { return copyFile(exe, bin) }); err != nil {
			return fmt.Errorf("copy the service binary: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(e.File), 0o755); err != nil {
			return err
		}
		if e.CopyFrom != "" {
			if err := copyFile(e.CopyFrom, e.File); err != nil {
				return fmt.Errorf("copy the launcher: %w", err)
			}
		} else if err := store.WriteFileAtomic(e.File, []byte(e.Content), 0o644); err != nil {
			return err
		}
		for _, f := range e.Stale {
			if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		fmt.Println("\ninstalled.")
		return cmdDaemon([]string{"start"})
	}
	return errors.New("usage: jm daemon status|start|stop|log [-n N]|once|run|update|install [-apply] [-kind K]|uninstall [-apply]")
}

func indent(s string) string {
	return "    " + strings.ReplaceAll(strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n"), "\n", "\n    ")
}

func printFindings(fs []watch.Finding) {
	if len(fs) == 0 {
		fmt.Println("findings:   none")
		return
	}
	fmt.Printf("findings:   %d\n", len(fs))
	for _, f := range fs {
		fmt.Printf("  [%s] %s: %s\n         cause: %s\n", f.Severity, f.Key(), f.Summary, f.Cause)
	}
}

func printEntry(e evolve.Entry) {
	params := ""
	for k, v := range e.Proposal.Action.Params {
		params += fmt.Sprintf(" %s=%d", k, v)
	}
	fmt.Printf("%s  %s  %-11s %s%s  for %s  (by %s)\n", e.Time.Local().Format("01-02 15:04"), e.ID, e.Status, e.Proposal.Action.Kind, params, e.Proposal.Finding, e.Proposal.Source)
	if e.BeforeMs > 0 {
		fmt.Printf("      canary: %d ms before, %d ms after (p=%.3f)\n", e.BeforeMs, e.AfterMs, e.P)
	}
	if e.Proposal.Reason != "" {
		fmt.Printf("      why: %s\n", e.Proposal.Reason)
	}
	if e.Detail != "" {
		fmt.Printf("      note: %s\n", e.Detail)
	}
}

func cmdEvolve(args []string) error {
	home, err := store.Home()
	if err != nil {
		return err
	}
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("evolve list", flag.ContinueOnError)
		n := fs.Int("n", 20, "entries")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		j, err := evolve.Journal(home)
		if err != nil {
			return err
		}
		if len(j) == 0 {
			fmt.Println("nothing has been proposed or changed yet")
			return nil
		}
		for _, e := range j[max(0, len(j)-*n):] {
			printEntry(e)
		}
		if t, ok := control.ActiveThrottle(home, time.Now()); ok {
			fmt.Printf("\nin force now: governed jobs at %d%% until %s (%s)\n", t.JobsPct, t.Until.Local().Format("15:04"), t.Why)
		}
		return nil
	case "verify":
		n, err := evolve.Verify(home)
		if err != nil {
			return fmt.Errorf("journal check FAILED after %d good entries: %w", n, err)
		}
		fmt.Printf("journal intact: %d entries, chained and signed\n", n)
		return nil
	case "auto":
		if len(args) != 2 || (args[1] != "on" && args[1] != "off") {
			return errors.New("usage: jm evolve auto on|off")
		}
		_, c, err := editControl(func(c *control.Control) error { c.AutoApply = args[1] == "on"; return nil })
		if err != nil {
			return err
		}
		fmt.Println("automatic changes:", onOff(c.AutoApply))
		if c.AutoApply {
			fmt.Println("The service may now apply reversible setting changes itself. Changes that affect running work still need a canary (jm evolve canary -- <command>).")
		}
		return nil
	case "canary":
		if len(args) == 2 && args[1] == "clear" {
			_, _, err := editControl(func(c *control.Control) error { c.Canary = control.Canary{}; return nil })
			return err
		}
		fs := flag.NewFlagSet("evolve canary", flag.ContinueOnError)
		dir := fs.String("dir", "", "folder to run it in (default: here)")
		runs := fs.Int("runs", 5, "runs per measurement (5..12): fewer cannot tell a real speed-up from chance")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			c, err := control.Load(home)
			if err != nil {
				return err
			}
			if len(c.Canary.Argv) == 0 {
				fmt.Println("no canary set. Usage: jm evolve canary [-dir D] [-runs N] -- <command>   (a build or test you care about, a minute or less)")
				return nil
			}
			fmt.Printf("canary: %s\n   in: %s, %d runs\n", strings.Join(c.Canary.Argv, " "), c.Canary.Dir, c.Canary.Runs)
			return nil
		}
		d := *dir
		if d == "" {
			if d, err = os.Getwd(); err != nil {
				return err
			}
		}
		if d, err = filepath.Abs(d); err != nil {
			return err
		}
		_, c, err := editControl(func(c *control.Control) error {
			c.Canary = control.Canary{Argv: fs.Args(), Dir: d, Runs: *runs}
			return nil
		})
		if err != nil {
			return err
		}
		fmt.Printf("canary set: %s (in %s, %d runs)\n", strings.Join(c.Canary.Argv, " "), c.Canary.Dir, c.Canary.Runs)
		return nil
	case "apply":
		if len(args) != 2 {
			return errors.New("usage: jm evolve apply <id>   (an id from jm evolve list with status proposed)")
		}
		j, err := evolve.Journal(home)
		if err != nil {
			return err
		}
		e, ok := evolve.Find(j, args[1])
		if !ok {
			return fmt.Errorf("no entry %q", args[1])
		}
		if e.Status != evolve.Proposed {
			return fmt.Errorf("entry %s is %s, not a pending proposal", e.ID, e.Status)
		}
		if e.Class == evolve.ClassOperator {
			return errors.New("that entry is advice for you to carry out, not a change jm can make: " + e.Proposal.Reason)
		}
		c, err := control.Load(home)
		if err != nil {
			return err
		}
		st := evolve.State{Control: c, Now: time.Now()}
		if p, perr := policy.Load(home); perr == nil {
			st.Policy = &p
		}
		st.MeasuredRAM, _ = watch.LatestRecommendation(home)
		p := e.Proposal
		p.Source = "operator"
		res, err := evolve.Apply(evolve.Env{Home: home, Auto: true, Measure: daemon.Real(nil).Canary(home, c.Canary)}, p, st, true)
		if err != nil {
			return err
		}
		printEntry(res)
		return nil
	}
	return errors.New("usage: jm evolve list [-n N] | verify | auto on|off | canary [-dir D] [-runs N] -- <command> | canary clear | apply <id>")
}

func printCheck(c gate.Check) {
	fmt.Printf("%-10s %-12s %6.1fs  %s\n", strings.ToUpper(c.Status), c.Name, c.Seconds, c.Summary)
	for _, d := range c.Details {
		fmt.Println("             ", d)
	}
}

func cmdCheck(args []string) error {
	home, err := store.Home()
	if err != nil {
		return err
	}
	sub := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	dir := fs.String("dir", ".", "repository to check")
	serial := fs.Bool("serial", false, "run the checks one after another instead of together (to measure the difference)")
	strict := fs.Bool("strict", false, "exit non-zero unless the verdict is PASS (an INCOMPLETE run also fails)")
	asJSON := fs.Bool("json", false, "print the receipt as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch sub {
	case "seal":
		n, err := gate.Seal(home, *dir, time.Now())
		if err != nil {
			return err
		}
		fmt.Printf("sealed %d checking files (tests, proofs, CI, directive lock). Later jm check runs fail if any of them changes.\n", n)
		return nil
	case "vectors":
		root, err := filepath.Abs(*dir)
		if err != nil {
			return err
		}
		n, err := gate.Vectors(context.Background(), root, exec.LookPath)
		if err != nil {
			return err
		}
		fmt.Printf("wrote %d vectors computed by Lean to proofs/vectors.jsonl. Review the diff, run the Go tests, then jm check seal.\n", n)
		return nil
	case "proofs":
		root, err := filepath.Abs(*dir)
		if err != nil {
			return err
		}
		start, failed := time.Now(), false
		for _, c := range gate.Proofs(context.Background(), root, exec.LookPath) {
			printCheck(c)
			failed = failed || c.Status == gate.Fail || (*strict && c.Status != gate.Pass)
		}
		fmt.Printf("\nproofs only, in %.1fs. No receipt: jm check is the full check.\n", time.Since(start).Seconds())
		if failed {
			return exitCode(1)
		}
		return nil
	case "verify":
		path := fs.Arg(0)
		if fs.NArg() > 1 {
			return fmt.Errorf("one receipt at a time: %q was not read (-dir goes before the receipt)", fs.Args()[1:])
		}
		if path == "" {
			if path, err = gate.Latest(home, *dir); err != nil {
				return err
			}
		}
		r, err := gate.Verify(home, path)
		if err != nil {
			return err
		}
		// A genuine receipt of some other repository says nothing about this one, so the
		// repository is always named, and must be the one asked about when -dir names one.
		asked := false
		fs.Visit(func(f *flag.Flag) { asked = asked || f.Name == "dir" })
		if asked && !(store.Inside(*dir, r.Root) && store.Inside(r.Root, *dir)) {
			return fmt.Errorf("the receipt is genuine, but it is for %s, not for %s", r.Root, *dir)
		}
		fmt.Printf("receipt %s for %s is genuine and matches the code on disk: %s (%s)\n", r.ID, r.Root, r.Verdict, r.Time.Local().Format("2006-01-02 15:04"))
		if r.Verdict != "PASS" {
			return exitCode(1)
		}
		return nil
	case "":
	default:
		return errors.New("usage: jm check [-dir D] [-serial] [-strict] [-json] | jm check seal | jm check verify [-dir D] [receipt] | jm check vectors | jm check proofs")
	}
	r, path, err := gate.Run(context.Background(), gate.Options{Home: home, Root: *dir, Serial: *serial})
	if err != nil {
		return err
	}
	if *asJSON {
		if err := printJSON(r); err != nil {
			return err
		}
	} else {
		for _, c := range r.Checks {
			printCheck(c)
		}
		mode := "together"
		if *serial {
			mode = "one after another"
		}
		fmt.Printf("\n%s in %.1fs, checks run %s (their times add up to %.1fs)\nreceipt: %s\n", r.Verdict, r.WallSec, mode, r.SerialSec, path)
		if r.Verdict == "INCOMPLETE" {
			fmt.Println("INCOMPLETE means nothing failed, but something could not be checked here; it is not a pass.")
		}
	}
	if r.Verdict == "FAIL" || (*strict && r.Verdict != "PASS") {
		return exitCode(1)
	}
	return nil
}
