package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"junkmaxxer/internal/autostart"
	"junkmaxxer/internal/daemon"
	"junkmaxxer/internal/deploy"
	"junkmaxxer/internal/link"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/remote"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/term"
)

// parseMixed parses flags wherever they stand: people type "jm join ADDRESS CODE -ram-gb 4".
func parseMixed(fs *flag.FlagSet, args []string) (rest []string, err error) {
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return rest, nil
		}
		rest, args = append(rest, fs.Arg(0)), fs.Args()[1:]
	}
}

var printMu sync.Mutex

func say(format string, args ...any) {
	printMu.Lock()
	defer printMu.Unlock()
	fmt.Printf(format+"\n", args...)
}

func deviceName() string {
	if n, err := os.Hostname(); err == nil && n != "" {
		return n
	}
	return "unnamed device"
}

func newInstaller(home string) *deploy.Installer {
	exe, _ := os.Executable()
	return &deploy.Installer{Home: home, Ext: filepath.Ext(exe), Run: deploy.RunBinary, Log: say}
}

func addSetupFlags(fs *flag.FlagSet) (s *deploy.SetupArgs, none *bool) {
	s = &deploy.SetupArgs{}
	fs.Float64Var(&s.RAMGB, "ram-gb", 0, "RAM installed in the other device, in GB (without this, the person at the device is asked)")
	fs.Int64Var(&s.ScratchGB, "scratch-gb", 0, "disk space jm may use there for working files (default 20)")
	fs.BoolVar(&s.Pressure, "measure", false, "also measure how much RAM is usable there (minutes of heavy load; the device should be idle)")
	fs.BoolVar(&s.NoService, "no-service", false, "do not start the background service there")
	return s, fs.Bool("no-setup", false, "only install the program; do not set it up")
}

func cmdDeploy(args []string) error {
	home, err := store.Home()
	if err != nil {
		return err
	}
	mode := ""
	if len(args) > 0 && (args[0] == "kit" || args[0] == "usb" || args[0] == "ssh") {
		mode, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet(strings.TrimSpace("deploy "+mode), flag.ContinueOnError)
	setup, noSetup := addSetupFlags(fs)
	src := fs.String("src", "", "JunkMaxxer's source folder, to build for other kinds of device (default: found by itself)")
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	payloads := func() *deploy.Payloads { return newPayloads(home, exe, *src) }
	check := func() error {
		if setup.RAMGB < 0 || setup.ScratchGB < 0 {
			return errors.New("sizes cannot be negative")
		}
		return os.MkdirAll(filepath.Join(home, "payloads"), 0o700)
	}

	switch mode {
	case "kit", "usb":
		dir := fs.String("dir", "", "the stick, for example E:\\ (required); everything goes into a JunkMaxxer folder on it")
		plats := fs.String("platforms", "windows-amd64,windows-386,windows-arm64,linux-amd64,linux-arm64,linux-arm,linux-386,darwin-arm64,darwin-amd64",
			"kinds of device to carry; \"all\" adds "+strings.Join(deploy.Platforms[9:], ", "))
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() > 0 || *dir == "" {
			return errors.New("usage: jm deploy kit -dir E:\\ [-platforms windows-amd64,linux-arm64,...] [-ram-gb N]")
		}
		if err := check(); err != nil {
			return err
		}
		list := strings.Split(*plats, ",")
		if *plats == "all" {
			list = deploy.Platforms
		}
		out, err := deploy.WriteKit(*dir, deploy.Kit{Version: version, Setup: *setup, NoSetup: *noSetup}, payloads(), list)
		var less *deploy.Incomplete
		if errors.As(err, &less) {
			fmt.Println(less)
		} else if err != nil {
			return err
		}
		fmt.Printf("ready: %s\nEject the stick, plug it into the other device, open the JunkMaxxer folder on it, and\n  Windows:       double-click install.cmd\n  Linux, macOS:  sh install.sh\n", out)
		return nil
	case "ssh":
		plat := fs.String("platform", "", "the kind of device, for example linux-arm64 (default: ask it)")
		rest, err := parseMixed(fs, args)
		if err != nil {
			return err
		}
		if len(rest) != 1 {
			return errors.New("usage: jm deploy ssh user@address [-ram-gb N]")
		}
		if err := check(); err != nil {
			return err
		}
		var pass []string
		for _, a := range setup.Args()[1:] {
			switch {
			case a == "-ram-gb=0" || a == "-apply" || a == "-no-pressure":
			default:
				pass = append(pass, a)
			}
		}
		if setup.Pressure {
			pass = append(pass, "-measure")
		}
		if *noSetup {
			pass = append(pass, "-no-setup")
		}
		for _, tool := range []string{"ssh", "scp"} {
			if _, err := exec.LookPath(tool); err != nil {
				return fmt.Errorf("this computer has no %s; use the cable (jm deploy) or a stick (jm deploy kit)", tool)
			}
		}
		fmt.Println("ssh may ask for the device's password up to four times; a key (ssh-copy-id) ends that.")
		s := &deploy.SSH{Home: home, Dest: rest[0], Platform: *plat, Args: pass, Payloads: payloads(), Log: say, Out: os.Stdout,
			Run: func(out io.Writer, name string, args ...string) error {
				c := exec.Command(name, args...)
				c.Stdin, c.Stdout, c.Stderr = os.Stdin, out, os.Stderr
				return c.Run()
			}}
		d, err := s.Deploy()
		if err != nil {
			return err
		}
		return doneWith(home, d)
	}

	lan := fs.Bool("lan", false, "also listen on this computer's Wi-Fi or router network, not only on a direct cable")
	addr := fs.String("addr", "", "listen on exactly this address (ip or ip:port) instead")
	port := fs.Int("port", deploy.DefaultPort, "port to listen on")
	keep := fs.Bool("keep", false, "stay open for more devices after the first (Ctrl+C ends it)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected %q; jm deploy -h lists what it takes", fs.Arg(0))
	}
	if err := check(); err != nil {
		return err
	}
	find := func() []deploy.Reachable {
		ifs, err := net.Interfaces()
		if err != nil {
			return nil
		}
		return deploy.Addresses(ifs, func(i net.Interface) ([]net.Addr, error) { return i.Addrs() }, *lan)
	}
	if *addr != "" {
		h, p, err := net.SplitHostPort(*addr)
		if err != nil {
			h, p = *addr, strconv.Itoa(*port)
		}
		ip := net.ParseIP(h).To4()
		if *port, err = strconv.Atoi(p); err != nil || ip == nil || *port < 1 || *port > 65535 {
			return fmt.Errorf("-addr %q is not an IPv4 address of this computer", *addr)
		}
		find = func() []deploy.Reachable {
			return []deploy.Reachable{{IP: ip, Iface: "given", Direct: ip.IsLinkLocalUnicast()}}
		}
	}
	return serveDeploy(home, payloads(), *setup, *noSetup, *keep, *lan, *port, find)
}

func newPayloads(home, exe, src string) *deploy.Payloads {
	cwd, _ := os.Getwd()
	from := []string{src}
	if src == "" {
		from = []string{filepath.Dir(exe), cwd, rememberedSource(home)}
	}
	p := &deploy.Payloads{Dir: filepath.Join(home, "payloads"), Self: exe, Host: runtime.GOOS + "-" + runtime.GOARCH, Version: version, Log: os.Stdout, Go: deploy.RunGo}
	if p.Source = deploy.FindSource(from...); p.Source != "" {
		if _, err := exec.LookPath("go"); err != nil {
			p.Source = ""
		} else {
			_ = store.WriteFileAtomic(filepath.Join(home, "payloads", "source"), []byte(p.Source), 0o600)
		}
	}
	return p
}

func rememberedSource(home string) string {
	b, _ := os.ReadFile(filepath.Join(home, "payloads", "source"))
	return string(b)
}

func serveDeploy(home string, p *deploy.Payloads, setup deploy.SetupArgs, noSetup, keep, lan bool, port int, find func() []deploy.Reachable) error {
	code, err := link.NewCode()
	if err != nil {
		return err
	}
	type end struct {
		d   deploy.Device
		err error
	}
	ended := make(chan end, 16)
	h := &deploy.Host{Home: home, Name: deviceName(), Version: version, Code: code, Payloads: p, Setup: setup, NoSetup: noSetup,
		Log: say, Done: func(d deploy.Device, err error) { ended <- end{d, err} }}
	if err := h.Start(); err != nil {
		return err
	}
	defer h.Stop()
	stop, up := make(chan struct{}), make(chan bool, 64)
	var listening sync.WaitGroup
	listening.Add(1)
	go func() {
		defer listening.Done()
		h.Listen(find, port, 2*time.Second, stop, func(r deploy.Reachable, isUp bool, err error) {
			switch {
			case err != nil:
				say("cannot listen on %s yet: %v", r.IP, err)
				return
			case isUp:
				say("%s", instructions(h, r, port, code))
			default:
				say("%s is gone (cable out?); waiting for it to come back", r.IP)
			}
			select {
			case up <- isUp:
			default:
			}
		})
	}()
	defer listening.Wait()
	defer close(stop)

	say("JunkMaxxer deploy. Pairing code: %s (valid until this ends; Ctrl+C ends it)", code)
	say("Connect the two computers now: a USB4/Thunderbolt cable or an Ethernet cable between them.")
	if !lan {
		say("Only a direct cable is listened on. Same Wi-Fi or router instead: jm deploy -lan. No cable at all: jm deploy kit -dir E:\\")
	}
	// Built while the person is still plugging things in.
	go func() {
		for _, name := range []string{deploy.Bootstrap, "linux-amd64"} {
			if _, err := p.Get(name); err != nil {
				say("%v", err)
			}
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	defer signal.Stop(sig)
	hint := time.NewTimer(time.Minute)
	defer hint.Stop()
	any := false
	for {
		select {
		case <-sig:
			say("ended; the code is no longer valid")
			return nil
		case isUp := <-up:
			any = any || isUp
		case <-hint.C:
			if !any {
				say("%s", noAddress)
			} else {
				say("Nobody has finished yet. If the other device cannot reach this one, this computer's firewall is the usual reason: allow jm when it asks (for public networks too, which is what an unnamed cable counts as).")
			}
		case e := <-ended:
			if e.err != nil {
				if keep {
					say("%s did not finish: %v", e.d.Name, e.err)
					continue
				}
				return fmt.Errorf("%s: %w", e.d.Name, e.err)
			}
			if err := doneWith(home, e.d); err != nil {
				return err
			}
			if !keep {
				return nil
			}
			say("waiting for the next device, same code")
		}
	}
}

const noAddress = `No direct connection has appeared yet.
  - Ordinary USB cables do not join two computers. It takes USB4/Thunderbolt on both, or an Ethernet cable.
  - After plugging in, a computer may need up to a minute to give itself an address (169.254.x.x).
  - Linux may never do so by itself; there:  sudo ip addr add 169.254.77.2/16 dev <the cable's interface>
  - Or use your Wi-Fi (jm deploy -lan) or a USB stick (jm deploy kit -dir E:\).`

func instructions(h *deploy.Host, r deploy.Reachable, port int, code string) string {
	at := net.JoinHostPort(r.IP.String(), strconv.Itoa(port))
	var b strings.Builder
	fmt.Fprintf(&b, "\nReady on %s (%s). On the OTHER device, open a terminal and type:\n", at, r.Iface)
	fmt.Fprintf(&b, "  Windows:       curl.exe -o jm.exe http://%s/win\n                 .\\jm.exe join %s %s\n", at, at, code)
	b.WriteString("                 (32-bit or ARM Windows: win32 instead of win)\n")
	fmt.Fprintf(&b, "  Linux, macOS:  curl -fsSL http://%s/sh | sh -s %s\n", at, code)
	fmt.Fprintf(&b, "  (no curl? open http://%s in its browser)\n", at)
	if !r.Direct {
		b.WriteString("  This is a shared network. The first download cannot prove where it came from, so only do this on a network you trust.\n")
		if pl, err := h.Payloads.Get(deploy.Bootstrap); err == nil {
			fmt.Fprintf(&b, "  To check it on Windows before running it:  certutil -hashfile jm.exe SHA256\n  It must say: %s\n", pl.Manifest.SHA256)
		}
	}
	return b.String()
}

func doneWith(home string, d deploy.Device) error {
	dir, err := deploy.DeviceDir(home, d.ID)
	if err != nil {
		return err
	}
	say("\n%s is done: JunkMaxxer %s installed%s.", d.Name, d.Version, map[bool]string{true: ", set up", false: ", not set up yet"}[d.Setup])
	if _, err := os.Stat(filepath.Join(dir, "report.txt")); err == nil {
		say("Its report, for you or an agent: %s", filepath.Join(dir, "report.txt"))
	}
	return nil
}

func cmdJoin(args []string) error {
	home, err := store.Home()
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	setup, noSetup := addSetupFlags(fs)
	kit := fs.String("kit", "", "install from this folder on a stick, without a network")
	self := fs.Bool("self", false, "install this very binary, without a network")
	machine := fs.Bool("machine", false, "end with a line for the jm on the other end of an ssh connection")
	plat := fs.String("platform", "", "the kind of device this is (default: found by itself)")
	remove := fs.Bool("remove", false, "uninstall from this device; lists what would go, does it with -apply")
	apply := fs.Bool("apply", false, "with -remove: do it")
	allow := fs.Bool("allow-remote", false, "let the computer this device is paired with run commands and change files here from now on, with your rights (end it with jm remote off)")
	rest, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if *remove && *allow {
		return errors.New("-remove and -allow-remote contradict each other")
	}
	in := newInstaller(home)
	if *remove {
		return joinRemove(home, in, *apply)
	}
	old := deploy.LoadLink(home)
	if *plat == "" {
		if *plat = old.Platform; *plat == "" {
			*plat = deploy.ThisPlatform()
		}
	}
	_, perr := policy.Load(home)
	set := !errors.Is(perr, policy.ErrMissing)
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if *allow && remote.Elevated() { // also: the service it starts would have those rights
		return remote.ErrElevated
	}
	if *allow && (*self || *kit != "") {
		return errors.New("-allow-remote needs a pairing, which a stick does not make: jm join ADDRESS CODE -allow-remote")
	}
	if *self || *kit != "" {
		if len(rest) > 0 || *self && *kit != "" {
			return errors.New("usage: jm join -kit DIR | -self")
		}
		var m deploy.Manifest
		file := exe
		if *kit != "" {
			var k deploy.Kit
			if k, m, file, err = deploy.ReadKit(*kit, *plat); err != nil {
				return err
			}
			if setup.RAMGB == 0 {
				setup.RAMGB = k.Setup.RAMGB
			}
			if setup.ScratchGB == 0 {
				setup.ScratchGB = k.Setup.ScratchGB
			}
			setup.Pressure, setup.NoService = setup.Pressure || k.Setup.Pressure, setup.NoService || k.Setup.NoService
			*noSetup = *noSetup || k.NoSetup
		} else {
			f, err := os.Open(exe)
			if err != nil {
				return err
			}
			m, err = deploy.NewManifest(*plat, version, f)
			f.Close()
			if err != nil {
				return err
			}
		}
		if !*noSetup && !set && setup.RAMGB == 0 && !*machine {
			setup.RAMGB = askRAM(os.Stdin, os.Stdout, term.IsDevice(os.Stdin))
		}
		return joinLocal(in, m, file, *kit, *setup, *noSetup || set, set, *machine)
	}

	var addr, code string
	switch len(rest) {
	case 0:
		if addr = old.Addr; addr == "" {
			return errors.New("usage: jm join ADDRESS CODE (jm deploy on the other computer shows both)")
		}
	case 1:
		if old.Addr == "" {
			return errors.New("the pairing code is missing: jm join ADDRESS CODE")
		}
		addr = rest[0]
	case 2:
		addr, code = rest[0], rest[1]
	case 5: // the code typed with spaces
		addr, code = rest[0], strings.Join(rest[1:], "")
	default:
		return errors.New("usage: jm join ADDRESS CODE")
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, strconv.Itoa(deploy.DefaultPort))
	}
	if code != "" { // before asking anything else
		if _, err := link.CodeSecret(code); err != nil {
			return err
		}
	}
	t := &deploy.Target{In: in, Addr: addr, Code: code, Platform: *plat, Name: deviceName(), CPUs: runtime.NumCPU(), RAMGB: setup.RAMGB,
		Policy: set, NoSetup: *noSetup, Self: exe, Log: say, Sleep: time.Sleep, Limit: 10,
		AskRAM: func() float64 { return askRAM(os.Stdin, os.Stdout, term.IsDevice(os.Stdin)) },
		Task: func(t deploy.Task) (string, error) {
			if t.Name == "setup" {
				say("setting up: measuring this device and starting the background service; on a slow one this takes a few minutes ...")
				// This device's own choices can only ask for less.
				t.Setup.NoService = t.Setup.NoService || setup.NoService
			}
			return in.Do(t)
		}}
	jerr := t.Join()
	if jerr == nil {
		sayInstalled(in)
	}
	// Also after a setup that failed: the computer can then help with that. But only if this run
	// reached it, or no new pairing was asked for.
	if now := deploy.LoadLink(home); *allow && (jerr == nil || code == "" || !bytes.Equal(now.Key, old.Key)) {
		l, err := remote.Allow(home)
		if err != nil {
			return errors.Join(jerr, err)
		}
		sayAllowed(home, l)
	}
	return jerr
}

func fileName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '_'
	}, s)
}

func joinLocal(in *deploy.Installer, m deploy.Manifest, file, kit string, setup deploy.SetupArgs, noSetup, set, machine bool) error {
	report := deploy.SelfReport{State: deploy.State{Name: deviceName(), Platform: m.Platform, CPUs: runtime.NumCPU()}, Setup: set}
	changed, err := in.InstallFile(m, file)
	if err == nil {
		report.State.Installed = m.SHA256
		say(map[bool]string{true: "installed: %s", false: "already exactly this version: %s"}[changed], in.Cur())
		if set {
			var out string
			if out, err = in.Do(deploy.Task{Name: "service"}); err != nil {
				err = fmt.Errorf("installed, but its background service still runs the old version: %w\n%s", err, out)
			}
		} else if !noSetup && setup.RAMGB > 0 {
			say("setting up: measuring this device and starting the background service; on a slow one this takes a few minutes ...")
			var out string
			if out, err = in.Do(deploy.Task{Name: "setup", Setup: setup}); err != nil {
				err = fmt.Errorf("installed, but its setup failed: %w\n%s", err, out)
			} else {
				report.Setup = true
			}
		}
		report.Report, _ = in.Do(deploy.Task{Name: "report"})
	}
	if err == nil {
		sayInstalled(in)
	}
	if kit != "" && report.Report != "" { // back to the fast computer; a write-protected stick is fine too
		dir := filepath.Join(kit, "reports")
		_ = os.MkdirAll(dir, 0o755)
		to := filepath.Join(dir, fileName(deviceName())+".txt")
		if store.WriteFileAtomic(to, []byte(report.Report+"\n"), 0o644) == nil {
			say("Its report is on the stick, for you or an agent: %s", to)
		}
	}
	if machine {
		if err != nil {
			report.Error = err.Error()
		}
		b, jerr := json.Marshal(report)
		if jerr != nil {
			return jerr
		}
		say("%s%s", deploy.MachineLine, b)
	}
	return err
}

// typed is the installed jm as it has to be typed on this device.
func typed(in *deploy.Installer) string {
	jm := in.Cur()
	if strings.Contains(jm, " ") {
		jm = `"` + jm + `"`
		if in.Ext == ".exe" {
			jm = "& " + jm // PowerShell
		}
	}
	return jm
}

func sayInstalled(in *deploy.Installer) {
	jm := typed(in)
	if _, err := policy.Load(in.Home); errors.Is(err, policy.ErrMissing) {
		say("JunkMaxxer is on this device. It is not set up yet; when you know how much RAM the device has:\n  %s setup -ram-gb N -no-pressure -apply", jm)
		return
	}
	say("JunkMaxxer is on this device.\n  look:       %s ui\n  uninstall:  %s join -remove", jm, jm)
}

// askRAM asks the one thing jm cannot find out portably. 0 means "not now".
func askRAM(in io.Reader, out io.Writer, person bool) float64 {
	if !person {
		return 0
	}
	r := bufio.NewReader(in)
	for range 3 {
		fmt.Fprint(out, "How much RAM does this device have, in GB? (Windows: Task Manager, Performance, Memory. Enter to skip): ")
		s, err := r.ReadString('\n')
		s = strings.TrimSpace(strings.TrimSuffix(strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), ",", ".")), "GB"))
		if s == "" {
			if err != nil {
				fmt.Fprintln(out)
			}
			return 0
		}
		if n, perr := strconv.ParseFloat(s, 64); perr == nil && n > 0 && n <= 1<<20 {
			return n
		}
		fmt.Fprintln(out, "That is not a number of GB, such as 4 or 0.5.")
		if err != nil {
			break
		}
	}
	return 0
}

func joinRemove(home string, in *deploy.Installer, apply bool) error {
	files := in.PlanRemove()
	if len(files) == 0 {
		fmt.Println("jm join has not installed anything here.")
		return nil
	}
	_, alive := daemon.Running(home, time.Now())
	fmt.Printf("Would stop the background service (now %s), take it out of the sign-in programs, and delete:\n", map[bool]string{true: "running", false: "not running"}[alive])
	for _, f := range files {
		fmt.Println("  " + f)
	}
	fmt.Printf("Settings and measurements in %s stay.\n", home)
	if !apply {
		fmt.Println("\nNothing was changed. Add -apply to do it.")
		return nil
	}
	err := cmdDaemon([]string{"uninstall", "-apply"})
	if errors.Is(err, autostart.ErrNone) {
		_, err = stopService(home) // it may still have been started by hand
	}
	if err != nil {
		return fmt.Errorf("the service could not be removed, so nothing was deleted: %w", err)
	}
	if left := in.Remove(); len(left) > 0 {
		fmt.Printf("Still in use, delete by hand after this window is closed: %s\n", strings.Join(left, ", "))
		return nil
	}
	fmt.Println("removed")
	return nil
}

func cmdDevices(args []string) error {
	fs := flag.NewFlagSet("devices", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "machine-readable, without the pairing keys")
	if err := fs.Parse(args); err != nil {
		return err
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	ds := deploy.Devices(home)
	if *asJSON {
		type row struct {
			deploy.Device
			Key    *struct{} `json:"key,omitempty"`
			Folder string    `json:"folder"`
		}
		rows := []row{}
		for _, d := range ds {
			dir, _ := deploy.DeviceDir(home, d.ID)
			rows = append(rows, row{Device: d, Folder: dir})
		}
		b, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(b))
		return nil
	}
	if len(ds) == 0 {
		fmt.Println("No devices yet. jm deploy installs JunkMaxxer on one over a cable, jm deploy kit from a USB stick.")
		return nil
	}
	slices.Reverse(ds) // the latest ends up next to the prompt
	for _, d := range ds {
		state := "installed, set up"
		switch {
		case d.LastError != "":
			state = "PROBLEM: " + d.LastError
		case d.Installed == "":
			state = "not finished"
		case !d.Setup:
			state = "installed, not set up"
		}
		dir, _ := deploy.DeviceDir(home, d.ID)
		fmt.Printf("%-20s %-15s %3d CPUs  jm %-7s %s  %s\n%20s %s\n", d.Name, d.Platform, d.CPUs, d.Version, d.Seen.Local().Format("2006-01-02 15:04"), state, "", dir)
	}
	return nil
}
