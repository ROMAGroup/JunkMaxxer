package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/control"
	"junkmaxxer/internal/deploy"
	"junkmaxxer/internal/link"
	"junkmaxxer/internal/policy"
)

// The commands that the tests run on "the device" are this test binary.
func TestMain(m *testing.M) {
	switch os.Getenv("JM_REMOTE_TEST") {
	case "":
		os.Exit(m.Run())
	case "talk":
		wd, _ := os.Getwd()
		fmt.Println("out", strings.Join(os.Args[1:], ","), wd)
		fmt.Fprintln(os.Stderr, "err")
		if len(os.Args) > 1 {
			if b, err := os.ReadFile(os.Args[1]); err == nil {
				fmt.Println("script:", string(b), filepath.Ext(os.Args[1]))
			}
		}
		os.Exit(7)
	case "sleep":
		fmt.Println("started")
		time.Sleep(2 * time.Minute)
	case "flood":
		os.Stdout.Write(bytes.Repeat([]byte("0123456789abcdef"), 200_000))
	}
	os.Exit(0)
}

type pair struct {
	host, dev string // the two JM_HOMEs
	d         *Device
	w         Caller
	stop      func()
}

func write(t *testing.T, name string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(name string) string { b, _ := os.ReadFile(name); return string(b) }

func writeJSON(t *testing.T, name string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	write(t, name, b)
}

func setLink(t *testing.T, home string, key []byte) {
	writeJSON(t, filepath.Join(home, "link.json"), deploy.Link{Device: "dev1", Addr: "127.0.0.1:7717", Host: "", Key: key})
}

func newPair(t *testing.T) *pair {
	t.Helper()
	p := &pair{host: t.TempDir(), dev: t.TempDir()}
	key := bytes.Repeat([]byte{9}, 32)
	writeJSON(t, filepath.Join(p.host, "devices", "dev1", "device.json"), deploy.Device{ID: "dev1", Name: "Old Laptop", Key: key})
	setLink(t, p.dev, key)
	c := control.Default()
	c.Enabled = true
	if err := control.Save(p.dev, c); err != nil {
		t.Fatal(err)
	}
	if _, err := Allow(p.dev); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	p.d = &Device{Home: p.dev, Name: "Old Laptop", Version: "9", Port: port,
		Pause: func(ctx context.Context, _ time.Duration) {
			select {
			case <-ctx.Done():
			case <-time.After(20 * time.Millisecond):
			}
		}}
	dev, err := Find(p.host, "old laptop")
	if err != nil {
		t.Fatal(err)
	}
	p.w = Caller{Device: dev, Port: port, Wait: 20 * time.Second,
		Find: func() []deploy.Reachable { return []deploy.Reachable{{IP: net.IPv4(127, 0, 0, 1).To4()}} }}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); p.d.Serve(ctx) }()
	p.stop = func() {
		cancel()
		select {
		case <-ended:
		case <-time.After(15 * time.Second):
			t.Error("the service did not end")
		}
	}
	t.Cleanup(p.stop)
	return p
}

func (p *pair) connect(t *testing.T) *Session {
	t.Helper()
	s, err := p.w.Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Kill)
	return s
}

func away(t *testing.T, p *pair) {
	t.Helper()
	w := p.w
	w.Wait = 400 * time.Millisecond
	if s, err := w.Connect(context.Background()); err == nil {
		s.Kill()
		t.Error("the device called although it may not")
	}
}

func TestRunShowsOutputAndExitCode(t *testing.T) {
	p := newPair(t)
	t.Setenv("JM_REMOTE_TEST", "talk")
	s := p.connect(t)
	if s.Name != "Old Laptop" || s.Version != "9" {
		t.Errorf("%+v", s.Hello)
	}
	var out, errs bytes.Buffer
	wd := t.TempDir()
	r, err := s.Run(Op{Argv: []string{os.Args[0], "{}", "x"}, Dir: wd, TimeoutSec: 60, Script: []byte("hello"), ScriptName: "a b.ps1"}, &out, &errs)
	if err != nil || r.Exit != 7 {
		t.Fatal(r, err)
	}
	if !strings.Contains(out.String(), "script: hello .ps1") || !strings.Contains(out.String(), filepath.Base(wd)) || strings.TrimSpace(errs.String()) != "err" {
		t.Errorf("%q %q", out.String(), errs.String())
	}
	script, _, _ := strings.Cut(strings.TrimPrefix(out.String(), "out "), ",")
	if _, err := os.Stat(filepath.Dir(script)); !filepath.IsAbs(script) || err == nil {
		t.Errorf("the script was left behind: %q", script)
	}
	// The connection goes on after a command that does not exist.
	if _, err := s.Run(Op{Argv: []string{"no-such-command-here"}, TimeoutSec: 5}, io.Discard, io.Discard); err == nil {
		t.Error("no error for a missing command")
	}
	t.Setenv("JM_REMOTE_TEST", "flood")
	out.Reset()
	if r, err := s.Run(Op{Argv: []string{os.Args[0]}, TimeoutSec: 60}, &out, &errs); err != nil || r.Exit != 0 || out.Len() != 3_200_000 {
		t.Errorf("%+v %v, %d bytes", r, err, out.Len())
	}
	log := Log(p.dev, 10)
	if len(log) != 3 || !strings.Contains(log[0].Result, "exit 7") || !strings.Contains(log[0].What, sum([]byte("hello"))) {
		t.Errorf("%+v", log)
	}
}

// Whatever ends the right to run a command ends the command as well.
func TestARunningCommandStops(t *testing.T) {
	t.Setenv("JM_REMOTE_TEST", "sleep")
	for name, end := range map[string]func(*testing.T, *pair, *Session){
		"timeout":    nil,
		"revoked":    func(t *testing.T, p *pair, _ *Session) { must(t, Revoke(p.dev)) },
		"jm off":     func(t *testing.T, p *pair, _ *Session) { must(t, control.Save(p.dev, control.Default())) },
		"hung up":    func(t *testing.T, p *pair, s *Session) { s.Kill() },
		"device off": func(t *testing.T, p *pair, _ *Session) { p.stop() },
	} {
		t.Run(name, func(t *testing.T) {
			p := newPair(t)
			s := p.connect(t)
			limit := int64(100)
			if end == nil {
				limit = 1
			}
			start := time.Now()
			started := writerFunc(func(b []byte) (int, error) {
				if end != nil {
					go end(t, p, s)
				}
				return len(b), nil
			})
			if _, err := s.Run(Op{Argv: []string{os.Args[0]}, TimeoutSec: limit}, started, io.Discard); err == nil {
				t.Error("no error")
			}
			for len(Log(p.dev, 5)) == 0 && time.Since(start) < 20*time.Second {
				time.Sleep(20 * time.Millisecond)
			}
			if took := time.Since(start); took > 40*time.Second {
				t.Errorf("it took %s: only the time limit ended it", took)
			}
			if l := Log(p.dev, 5); len(l) != 1 || !strings.Contains(l[0].Result, "stopped") {
				t.Errorf("after %s the device's log says %+v", time.Since(start), l)
			}
		})
	}
}

// Taking the permission back must work while the service is reading it, which it always is.
func TestRevokeWhileItIsBeingRead(t *testing.T) {
	home := t.TempDir()
	setLink(t, home, bytes.Repeat([]byte{9}, 32))
	stop, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case <-stop:
				return
			default:
				Allowed(home)
			}
		}
	}()
	for i := range 200 {
		if _, err := Allow(home); err != nil {
			t.Fatal(i, err)
		}
		must(t, Revoke(home))
		if loadGrant(home).On {
			t.Fatal(i, "still on")
		}
	}
	close(stop)
	<-ended
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Error(err)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

func TestFiles(t *testing.T) {
	p := newPair(t)
	s := p.connect(t)
	at := t.TempDir()
	file := filepath.Join(at, "new", "a.txt")
	if sum, err := s.Seen(file); err != nil || sum != "" {
		t.Fatal(sum, err)
	}
	first, err := s.Put(file, "", []byte("one\r\ntwo\r\n"))
	if err != nil || first.ID == "" || read(file) != "one\r\ntwo\r\n" {
		t.Fatal(first, err)
	}
	if _, err := s.Put(file, "", []byte("x")); err == nil || !strings.Contains(err.Error(), "already is a file") {
		t.Error(err)
	}
	var b bytes.Buffer
	got, err := s.Get(file, &b)
	if err != nil {
		t.Fatal(err)
	}
	next, err := Edit(b.Bytes(), []byte("one\ntwo"), []byte("one\n1.5\ntwo"), false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Put(file, got.Sum, next)
	if err != nil || read(file) != "one\r\n1.5\r\ntwo\r\n" {
		t.Fatalf("%v %q", err, read(file))
	}
	// What was read before is not what is there now.
	if _, err := s.Put(file, got.Sum, []byte("y")); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Error(err)
	}
	if same, err := s.Put(file, second.Sum, next); err != nil || same.ID != "" {
		t.Error("writing the same again counts as a change", same, err)
	}
	// Somebody works on the file: neither a write nor an undo touches it.
	write(t, file, []byte("the owner's own"))
	if _, err := s.Do(Op{Do: DoUndo}); err == nil || read(file) != "the owner's own" {
		t.Error(err)
	}
	write(t, file, next)
	if r, err := s.Do(Op{Do: DoUndo}); err != nil || r.ID != second.ID || read(file) != "one\r\ntwo\r\n" {
		t.Error(r, err)
	}
	if _, err := s.Do(Op{Do: DoUndo, ID: first.ID}); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("the file that was not there before is still there")
	}
	for _, id := range []string{"", first.ID, "../../x"} {
		if _, err := s.Do(Op{Do: DoUndo, ID: id}); err == nil {
			t.Errorf("undid %q", id)
		}
	}

	big := bytes.Repeat([]byte("0123456789"), 300_000)
	if _, err := s.Put(filepath.Join(at, "big"), "", big); err != nil || read(filepath.Join(at, "big")) != string(big) {
		t.Error("big file", err)
	}
	if _, err := s.Put(filepath.Join(at, "empty"), "", nil); err != nil {
		t.Error(err)
	}
	r, err := s.Do(Op{Do: DoList, Path: at})
	if err != nil || len(r.Entries) != 3 || !r.Entries[2].Dir || r.Entries[0].Size != 3_000_000 {
		t.Errorf("%+v %v", r, err)
	}
	for _, bad := range []string{"", at, filepath.Join(at, "none")} {
		if _, err := s.Get(bad, io.Discard); err == nil {
			t.Errorf("read %q", bad)
		}
	}
	if _, err := s.Put(at, "", []byte("x")); err == nil {
		t.Error("wrote over a folder")
	}
	if left, _ := filepath.Glob(filepath.Join(at, ".jm-remote-*")); len(left) > 0 {
		t.Error("left", left)
	}
	if _, err := s.Do(Op{Do: "format-disk"}); err == nil || !strings.Contains(err.Error(), "update") {
		t.Error(err)
	}
}

func TestAProtectedFolderIsNotWritten(t *testing.T) {
	p := newPair(t)
	at := t.TempDir()
	var pol policy.Policy
	if err := json.Unmarshal([]byte(policy.Example()), &pol); err != nil {
		t.Fatal(err)
	}
	pol.Protect = []string{at}
	writeJSON(t, policy.Path(p.dev), pol)
	if _, err := policy.Load(p.dev); err != nil {
		t.Fatal(err)
	}
	s := p.connect(t)
	if _, err := s.Put(filepath.Join(at, "x"), "", []byte("x")); err == nil || !strings.Contains(err.Error(), "is protected") {
		t.Error(err)
	}
	write(t, policy.Path(p.dev), []byte("{"))
	if _, err := s.Put(filepath.Join(t.TempDir(), "x"), "", []byte("x")); err == nil {
		t.Error("wrote although the protected folders are unknown")
	}
}

// The sender's own idea of size and hash is not believed.
func TestADamagedFileIsNotWritten(t *testing.T) {
	p := newPair(t)
	s := p.connect(t)
	name := filepath.Join(t.TempDir(), "x")
	if err := s.ask(Op{Do: DoPut, Path: name, Size: 3, Sum: sum([]byte("abc"))}); err != nil {
		t.Fatal(err)
	}
	_, err := s.answer(func(byte, []byte) error { return s.c.Send(link.TChunk, []byte("abX")) })
	if err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Error(err)
	}
	if _, err := os.Stat(name); err == nil {
		t.Error("written all the same")
	}
}

func TestOnlyWhereItWasAllowed(t *testing.T) {
	p := newPair(t)
	p.connect(t).Close()
	if err := Revoke(p.dev); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	away(t, p)
	if _, err := Allow(p.dev); err != nil {
		t.Fatal(err)
	}
	p.connect(t).Close()

	// Pairing with another computer does not hand the permission on.
	other := bytes.Repeat([]byte{5}, 32)
	setLink(t, p.dev, other)
	p.w.Device.Key = other
	if _, ok, why := Allowed(p.dev); ok || !strings.Contains(why, "another pairing") {
		t.Error(ok, why)
	}
	time.Sleep(100 * time.Millisecond)
	away(t, p)

	write(t, GrantPath(p.dev), []byte("{"))
	if _, ok, _ := Allowed(p.dev); ok {
		t.Error("a damaged permission counts")
	}
	if _, err := Allow(t.TempDir()); err == nil {
		t.Error("allowed a computer that does not exist")
	}
}

// Taking the permission back between two requests of one connection counts at once.
func TestRevokedBetweenTwoRequests(t *testing.T) {
	p := newPair(t)
	s := p.connect(t)
	if _, err := s.Do(Op{Do: DoPing}); err != nil {
		t.Fatal(err)
	}
	must(t, Revoke(p.dev))
	name := filepath.Join(t.TempDir(), "x")
	if _, err := s.Put(name, "", []byte("x")); err == nil {
		t.Error("still allowed")
	}
	if _, err := os.Stat(name); err == nil {
		t.Error("written")
	}
}

// A computer at the right address without the right key gets nothing.
func TestAStrangerAtTheComputersAddress(t *testing.T) {
	p := newPair(t)
	p.w.Device.Key = bytes.Repeat([]byte{1}, 32)
	away(t, p)
}

// After a command the device looks for the next one every second, not at its idle pace.
func TestTheDeviceStaysCloseWhileThereIsWork(t *testing.T) {
	d := &Device{Home: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	var pauses []time.Duration
	d.Pause = func(_ context.Context, p time.Duration) {
		if pauses = append(pauses, p); len(pauses) == 1 {
			d.worked()
		} else {
			cancel()
		}
	}
	d.Serve(ctx)
	if len(pauses) != 2 || pauses[0] != 10*time.Second || pauses[1] != time.Second {
		t.Error(pauses)
	}
}

func TestTwoCommandsAtTheSameTime(t *testing.T) {
	p := newPair(t)
	a := p.connect(t)
	b := p.connect(t) // while the first is still open
	for _, s := range []*Session{b, a} {
		if _, err := s.Do(Op{Do: DoPing}); err != nil {
			t.Error(err)
		}
	}
}

func TestTheDeviceLearnsWhereTheComputerIs(t *testing.T) {
	d := &Device{Home: t.TempDir()}
	d.learn([]string{"8.8.8.8", "nonsense", "192.168.1.7", "169.254.3.4"})
	if got := strings.Join(loadHosts(d.Home), " "); got != "192.168.1.7 169.254.3.4" {
		t.Error(got)
	}
	d.learn(nil)
	d.learn([]string{"1.1.1.1"})
	if len(loadHosts(d.Home)) != 2 {
		t.Error("forgot")
	}
	if _, err := d.join(Op{Addr: "8.8.8.8:7717"}); err == nil {
		t.Error("would fetch a program from the internet")
	}
}

func TestWhichAddressesAreUsed(t *testing.T) {
	for ip, want := range map[string]bool{"192.168.1.2": true, "10.0.0.1": true, "169.254.1.1": true, "127.0.0.1": true,
		"100.64.0.1": true, "100.127.255.254": true, "100.63.255.255": false, "100.128.0.1": false, "8.8.8.8": false, "::1": false} {
		if near(net.ParseIP(ip)) != want {
			t.Errorf("%s: not %v", ip, want)
		}
	}
	up := net.FlagUp | net.FlagRunning
	got := Addresses([]net.Interface{{Name: "wifi", Flags: up}, {Name: "overlay", Flags: up}, {Name: "off"}, {Name: "public", Flags: up}},
		func(i net.Interface) ([]net.Addr, error) {
			ip := map[string]string{"wifi": "192.168.1.2/24", "overlay": "100.101.1.2/32", "off": "100.101.1.3/32", "public": "8.8.8.8/24"}[i.Name]
			a, n, err := net.ParseCIDR(ip)
			return []net.Addr{&net.IPNet{IP: a, Mask: n.Mask}}, err
		})
	if len(got) != 2 || got[0].Iface != "overlay" || got[1].Iface != "wifi" {
		t.Errorf("%+v", got)
	}
}

func TestAServiceWithAdministratorRightsDoesNotServe(t *testing.T) {
	if !elevatedGroups("Mandatory Label\\High Mandatory Level Label S-1-16-12288") || elevatedGroups("Label S-1-16-8192") {
		t.Error("integrity levels are misread")
	}
	p := newPair(t)
	p.stop()
	d := &Device{Home: p.dev, Port: p.d.Port, Pause: p.d.Pause, Elevated: func() bool { return true }}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); d.Serve(ctx) }()
	away(t, p)
	cancel()
	<-ended
}

func TestEdit(t *testing.T) {
	for _, c := range []struct {
		text, from, to string
		all            bool
		want           string // "" for an error
	}{
		{"a b a", "b", "c", false, "a c a"},
		{"a b a", "a", "c", false, ""},
		{"a b a", "a", "c", true, "c b c"},
		{"a", "x", "y", false, ""},
		{"a", "", "y", false, ""},
		{"a\nb\n", "a\r\nb", "x\r\ny", false, "x\ny\n"},
		{"a\r\nb\r\n", "a\nb", "x\ny", false, "x\r\ny\r\n"},
		{"a\r\nb\n", "b\n", "c\n", false, "a\r\nc\n"}, // mixed: taken as typed
		{"\xff\xfea\x00", "a", "b", false, ""},
	} {
		got, err := Edit([]byte(c.text), []byte(c.from), []byte(c.to), c.all)
		if (err != nil) != (c.want == "") || string(got) != c.want {
			t.Errorf("%q %q->%q: %q %v", c.text, c.from, c.to, got, err)
		}
	}
}

func TestPath(t *testing.T) {
	h := userHome()
	for in, want := range map[string]string{"a/b": filepath.Join(h, "a", "b"), "~": h, "~/x": filepath.Join(h, "x"), "": ""} {
		if got, err := path(in); got != want || (err != nil) != (want == "") {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	abs := filepath.Clean(t.TempDir())
	if got, err := path(abs); err != nil || got != abs {
		t.Error(got, err)
	}
}

func TestOldChangesArePruned(t *testing.T) {
	d := &Device{Home: t.TempDir()}
	for i := range keepUndo + 5 {
		write(t, filepath.Join(undoDir(d.Home), fmt.Sprintf("c%04d", i), "old"), []byte("x"))
	}
	d.prune()
	if ids := changes(d.Home); len(ids) != keepUndo || ids[0] != "c0005" {
		t.Error(len(ids), ids[0])
	}
}

func TestLogKeepsTheLatest(t *testing.T) {
	home := t.TempDir()
	for i := range 50 {
		record(home, Event{Do: "run", What: fmt.Sprint(i)})
	}
	if l := Log(home, 3); len(l) != 3 || l[0].What != "47" || l[2].What != "49" {
		t.Errorf("%+v", l)
	}
}
