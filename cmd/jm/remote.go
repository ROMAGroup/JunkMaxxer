package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"junkmaxxer/internal/deploy"
	"junkmaxxer/internal/link"
	"junkmaxxer/internal/remote"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/term"
)

const remoteUsage = "usage: jm remote run|get|put|edit|ls|ping|undo|log|update DEVICE ..., or on the device itself: jm remote allow|off|status|log (jm help remote explains them)"

func sayAllowed(home string, l deploy.Link) {
	who := l.Host
	if who == "" {
		who = "the paired computer"
	}
	jm := typed(newInstaller(home))
	say("%s may now run commands and change files here with your rights (not an administrator's), whenever both are on the same network.\n  what it did:  %s remote log\n  end it:       %s remote off", who, jm, jm)
}

// nearby lists this computer's own private, cable and overlay addresses.
func nearby() []deploy.Reachable {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	return remote.Addresses(ifs, func(i net.Interface) ([]net.Addr, error) { return i.Addrs() })
}

// remoteFind and remotePort are replaced by tests.
var (
	remoteFind = nearby
	remotePort = 0
	deployPort = deploy.DefaultPort
)

func cmdRemote(args []string) error {
	home, err := store.Home()
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return errors.New(remoteUsage)
	}
	verb, args := args[0], args[1:]
	switch verb {
	case "allow":
		return remoteAllow(home, args)
	case "off":
		if len(args) > 0 {
			return errors.New("usage: jm remote off")
		}
		if err := remote.Revoke(home); err != nil {
			return err
		}
		fmt.Println("The paired computer can no longer work here. A command of it that is still running is stopped within seconds.")
		return nil
	case "status":
		l, ok, why := remote.Allowed(home)
		switch {
		case ok:
			fmt.Printf("allowed: %s may work on this device (jm remote off ends it)\n", l.Host)
		default:
			fmt.Printf("not possible: %s\n", why)
		}
		return nil
	case "run", "get", "put", "edit", "ls", "ping", "undo", "log", "update":
	default:
		return errors.New(remoteUsage)
	}

	fs := flag.NewFlagSet("remote "+verb, flag.ContinueOnError)
	wait := fs.Int("wait", 40, "seconds to wait for the device to call")
	addr := fs.String("addr", "", "listen on exactly this IPv4 address of this computer (default: every private one)")
	var argv []string
	dir, script := new(string), new(string)
	timeout, n := new(int64), new(int)
	over, all := new(bool), new(bool)
	oldText, newText, oldFile, newFile := new(string), new(string), new(string), new(string)
	switch verb {
	case "run":
		fs.StringVar(dir, "dir", "", "folder there to run in (default: the user's folder)")
		fs.Int64Var(timeout, "timeout", 600, "seconds after which it is stopped (at most a day)")
		fs.StringVar(script, "script", "", "a script file here, sent along; {} in the command becomes its path there")
		for i, a := range args {
			if a == "--" {
				args, argv = args[:i], args[i+1:]
				break
			}
		}
	case "put":
		fs.BoolVar(over, "over", false, "replace the file if there is one (it is kept for jm remote undo)")
	case "edit":
		fs.StringVar(oldText, "old", "", "the text to replace; it must be in the file exactly once")
		fs.StringVar(newText, "new", "", "what to put there")
		fs.StringVar(oldFile, "old-file", "", "read the text to replace from this file here")
		fs.StringVar(newFile, "new-file", "", "read the new text from this file here")
		fs.BoolVar(all, "all", false, "replace every occurrence")
	case "log":
		fs.IntVar(n, "n", 30, "lines")
	}
	rest, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if verb == "log" && len(rest) == 0 {
		printEvents(remote.Log(home, *n))
		return nil
	}
	// Everything that can be wrong here is found before the device is waited for.
	most := map[string][2]int{"run": {1, 1}, "get": {2, 3}, "put": {3, 3}, "edit": {2, 2}, "ls": {1, 2}, "ping": {1, 1}, "undo": {1, 2}, "log": {1, 1}, "update": {1, 1}}[verb]
	if len(rest) < most[0] || len(rest) > most[1] || verb == "run" && len(argv) == 0 {
		return errors.New("usage:\n" + usageFor("remote"))
	}
	dev, err := remote.Find(home, rest[0])
	if err != nil {
		return err
	}
	find := remoteFind
	if *addr != "" {
		ip := net.ParseIP(*addr).To4()
		if ip == nil {
			return fmt.Errorf("-addr %q is not an IPv4 address", *addr)
		}
		find = func() []deploy.Reachable { return []deploy.Reachable{{IP: ip}} }
	}
	var data, from, to []byte
	op := remote.Op{Argv: argv, Dir: *dir, TimeoutSec: *timeout}
	switch verb {
	case "put":
		if data, err = os.ReadFile(rest[1]); err != nil {
			return err
		}
	case "run":
		if *script != "" {
			if op.Script, err = os.ReadFile(*script); err != nil {
				return err
			}
			if len(op.Script) == 0 {
				return errors.New("the script is empty")
			}
			op.ScriptName = filepath.Base(*script)
			if !strings.Contains(strings.Join(argv, " "), "{}") {
				return errors.New("the command does not say where the script goes: write {} for its path, as in -- powershell -NoProfile -ExecutionPolicy Bypass -File {}")
			}
		}
	case "edit":
		if from, err = textArg(*oldText, *oldFile, "-old"); err != nil {
			return err
		}
		if to, err = textArg(*newText, *newFile, "-new"); err != nil {
			return err
		}
		if len(from) == 0 {
			return errors.New("say what to replace: -old TEXT or -old-file FILE")
		}
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	call := func(wait time.Duration) (*remote.Session, error) {
		s, err := remote.Caller{Device: dev, Find: find, Port: remotePort, Wait: wait}.Connect(ctx)
		if errors.Is(err, remote.ErrAway) {
			if ctx.Err() != nil {
				return nil, errors.New("interrupted")
			}
			return nil, fmt.Errorf(remoteAway, dev.Name, int(wait.Seconds()), dev.Seen.Local().Format("2006-01-02 15:04"))
		}
		if err == nil {
			deploy.Touch(home, dev.ID)
		}
		return s, err
	}
	s, err := call(time.Duration(max(*wait, 1)) * time.Second)
	if err != nil {
		return err
	}
	defer s.Close()
	defer context.AfterFunc(ctx, s.Kill)() // Ctrl+C stops it there too

	switch verb {
	case "ping":
		fmt.Printf("%s is there: jm %s, %s, starts in %s\n", s.Name, s.Version, s.OS, s.Home)
	case "run":
		r, err := s.Run(op, screen(os.Stdout), screen(os.Stderr))
		if err != nil {
			return err
		}
		if r.Exit != 0 {
			fmt.Fprintf(os.Stderr, "jm: exit code %d on %s\n", r.Exit, s.Name)
			return exitCode(max(r.Exit&0xff, 1))
		}
	case "get":
		if len(rest) == 2 {
			_, err := s.Get(rest[1], screen(os.Stdout))
			return err
		}
		to := rest[2]
		if st, err := os.Stat(to); err == nil && st.IsDir() {
			to = filepath.Join(to, rest[1][strings.LastIndexAny(rest[1], `/\`)+1:])
		}
		if _, err := os.Lstat(to); err == nil {
			return fmt.Errorf("%s already exists here; nothing was fetched", to)
		}
		var b bytes.Buffer
		r, err := s.Get(rest[1], &b)
		if err != nil {
			return err
		}
		if err := store.WriteFileAtomic(to, b.Bytes(), 0o600); err != nil {
			return err
		}
		fmt.Printf("%s: %d bytes from %s\n", to, r.Size, r.Path)
	case "put":
		seen := ""
		if *over {
			if seen, err = s.Seen(rest[2]); err != nil {
				return err
			}
		}
		r, err := s.Put(rest[2], seen, data)
		if err != nil {
			return err
		}
		printWritten(s.Name, r)
	case "edit":
		var b bytes.Buffer
		got, err := s.Get(rest[1], &b)
		if err != nil {
			return err
		}
		next, err := remote.Edit(b.Bytes(), from, to, *all)
		if err != nil {
			return fmt.Errorf("%s: %w", got.Path, err)
		}
		r, err := s.Put(rest[1], got.Sum, next)
		if err != nil {
			return err
		}
		printWritten(s.Name, r)
	case "ls":
		at := "~"
		if len(rest) == 2 {
			at = rest[1]
		}
		r, err := s.Do(remote.Op{Do: remote.DoList, Path: at})
		if err != nil {
			return err
		}
		fmt.Println(link.Clean(r.Path))
		for _, e := range r.Entries {
			size := "<dir>"
			if !e.Dir {
				size = strconv.FormatInt(e.Size, 10)
			}
			fmt.Printf("%12s  %s  %s\n", size, e.Time.Local().Format("2006-01-02 15:04"), link.Clean(e.Name))
		}
		if r.More {
			fmt.Println("... and more")
		}
	case "undo":
		id := ""
		if len(rest) == 2 {
			id = rest[1]
		}
		r, err := s.Do(remote.Op{Do: remote.DoUndo, ID: id})
		if err != nil {
			return err
		}
		fmt.Printf("%s is as it was before change %s\n", link.Clean(r.Path), r.ID)
	case "log":
		r, err := s.Do(remote.Op{Do: remote.DoLog, N: *n})
		if err != nil {
			return err
		}
		printEvents(r.Log)
	case "update":
		return remoteUpdate(ctx, home, s, dev, call)
	}
	return nil
}

const remoteAway = `%s did not call within %d s (last heard from: %s). Usual reasons:
  1. it is off, asleep, or nobody has signed in since it started
  2. the two are not on the same network, and share no private network such as Tailscale either
  3. this computer's firewall does not let jm in (Windows asks the first time; public networks count too)
  4. remote work is not allowed there; on that device: jm remote status`

func textArg(text, file, name string) ([]byte, error) {
	if file == "" {
		return []byte(text), nil
	}
	if text != "" {
		return nil, fmt.Errorf("%s and %s-file are two answers to the same question", name, name)
	}
	return os.ReadFile(file)
}

func printWritten(dev string, r remote.Reply) {
	if r.ID == "" {
		fmt.Printf("%s already was like that\n", link.Clean(r.Path))
		return
	}
	fmt.Printf("%s: %d bytes written\nput it back: jm remote undo %s %s\n", link.Clean(r.Path), r.Size, dev, r.ID)
}

func printEvents(es []remote.Event) {
	if len(es) == 0 {
		fmt.Println("nothing has been done yet")
	}
	for _, e := range es {
		fmt.Printf("%s  %-4s %s  ->  %s\n", e.Time.Local().Format("2006-01-02 15:04:05"), link.Clean(e.Do), link.Clean(e.What), link.Clean(e.Result))
	}
}

// screen keeps what a device prints from controlling this terminal. A file or a pipe gets the
// bytes as they are.
func screen(f *os.File) io.Writer {
	if term.IsDevice(f) {
		return plain{f}
	}
	return f
}

type plain struct{ w io.Writer }

func (p plain) Write(b []byte) (int, error) {
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if c >= ' ' && c != 0x7f || c == '\n' || c == '\t' || c == '\r' {
			out = append(out, c)
		}
	}
	_, err := p.w.Write(out)
	return len(b), err
}

func remoteAllow(home string, args []string) error {
	fs := flag.NewFlagSet("remote allow", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "do not ask")
	if err := fs.Parse(args); err != nil {
		return err
	}
	l := deploy.LoadLink(home)
	if l.Device == "" {
		return remote.ErrUnpaired
	}
	if remote.Elevated() {
		return remote.ErrElevated
	}
	if !*yes {
		fmt.Printf("%s will be able to run commands and change files on this device with your rights, until you say jm remote off.\nType yes to allow it: ", l.Host)
		var s string
		_, _ = fmt.Scanln(&s)
		if !strings.EqualFold(s, "yes") {
			return errors.New("not allowed; nothing was changed")
		}
	}
	l, err := remote.Allow(home)
	if err != nil {
		return err
	}
	sayAllowed(home, l)
	return nil
}

// remoteUpdate is a deploy that the device does not have to be asked for by hand.
func remoteUpdate(ctx context.Context, home string, s *remote.Session, dev deploy.Device, call func(time.Duration) (*remote.Session, error)) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	code, err := link.NewCode() // never shown: this device is already paired
	if err != nil {
		return err
	}
	done := make(chan error, 4)
	h := &deploy.Host{Home: home, Name: deviceName(), Version: version, Code: code, Payloads: newPayloads(home, exe, ""), NoSetup: true, Log: say,
		Done: func(d deploy.Device, err error) {
			if d.ID == dev.ID {
				done <- err
			}
		}}
	if err := h.Start(); err != nil {
		return err
	}
	defer h.Stop()
	// The usual port: the device remembers the address for a later "jm join" by hand.
	l, err := net.Listen("tcp4", net.JoinHostPort(s.Local(), strconv.Itoa(deployPort)))
	if err != nil {
		return fmt.Errorf("is jm deploy still running? %w", err)
	}
	defer l.Close()
	go h.Serve(l)
	if err := s.Offer(l.Addr().String()); err != nil {
		return err
	}
	select {
	case err := <-done:
		if err != nil {
			return err
		}
	case <-ctx.Done():
		return errors.New("interrupted")
	case <-time.After(15 * time.Minute):
		return errors.New("the device did not finish within 15 minutes; its own account of it: jm remote get " + dev.Name + " on remote/join.log in JunkMaxxer's folder there")
	}
	say("waiting for its background service to call again ...")
	again, err := call(2 * time.Minute)
	if err != nil {
		return fmt.Errorf("updated, but: %w", err)
	}
	defer again.Close()
	say("%s now runs jm %s", again.Name, again.Version)
	return nil
}
