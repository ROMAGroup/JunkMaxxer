package deploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"junkmaxxer/internal/link"
)

// A pretend binary is a file that starts with "good" or "bad".
func fakeBin(kind string, seed int64, size int) []byte {
	b := make([]byte, size)
	rand.New(rand.NewSource(seed)).Read(b)
	copy(b, kind+" ")
	return b
}

func write(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o700); err != nil {
		t.Fatal(err)
	}
}

func read(path string) string { b, _ := os.ReadFile(path); return string(b) }

func manifest(t *testing.T, platform string, b []byte) Manifest {
	t.Helper()
	m, err := NewManifest(platform, "9", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func installer(home string) *Installer {
	in := &Installer{Home: home, Ext: ".x", Log: func(string, ...any) {}}
	in.Run = func(_ context.Context, path string, args ...string) (string, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		// "fussy" works where it is received and not where it is installed.
		if bytes.HasPrefix(b, []byte("good")) || bytes.HasPrefix(b, []byte("fussy")) && path != in.Cur() {
			return "jm 9", nil
		}
		return "illegal instruction", errors.New("exit status 1")
	}
	return in
}

var errPower = errors.New("power cut")

// Every starting state, cut off before every action, and cut off again before every action of the
// recovery: a device that had a working version has it, or the finished new one, afterwards.
func TestAPowerCutAtAnyMomentLeavesAWorkingVersion(t *testing.T) {
	old, older, fresh := fakeBin("good", 1, 100), fakeBin("good", 2, 100), fakeBin("good", 3, 100)
	for start := range 3 { // nothing, cur, cur and prev
		t.Run(fmt.Sprint(start), func(t *testing.T) {
			t.Parallel()
			for cut := range 9 {
				for cut2 := range 6 {
					home := t.TempDir()
					in := installer(home)
					if start > 0 {
						write(t, in.Cur(), old)
					}
					if start > 1 {
						write(t, in.prev(), older)
					}
					src := filepath.Join(home, "src")
					write(t, src, fresh)
					n := 0
					stopAt := cut
					in.Before = func(int64) error {
						if n++; n > stopAt {
							return errPower
						}
						// The invariant holds between any two actions, not only at the end.
						if start > 0 && !here(in.Cur()) && !here(in.prev()) {
							t.Fatal("no version at all on the device")
						}
						return nil
					}
					p, err := in.OpenPart(manifest(t, "p", fresh), src)
					if err != nil {
						t.Fatal(err)
					}
					part, err := p.Finish()
					if err != nil {
						t.Fatal(err)
					}
					if err := in.Stage(part); err != nil {
						t.Fatal(err)
					}
					finished := in.Install() == nil

					// Power is back, and goes again during the recovery, and comes back.
					again := installer(home)
					n, stopAt = 0, cut2
					again.Before = in.Before
					_, _ = again.Recover()
					again.Before = nil
					if _, err := again.Recover(); err != nil {
						t.Fatal(err)
					}
					got := read(again.Cur())
					switch {
					case finished && got != string(fresh):
						t.Fatalf("start %d cut %d,%d: finished but not in place", start, cut, cut2)
					case !finished && start > 0 && got != string(old):
						t.Fatalf("start %d cut %d,%d: the old version is not back", start, cut, cut2)
					case !finished && start == 0 && got != "" && got != string(fresh):
						t.Fatalf("start %d cut %d,%d: something unknown is installed", start, cut, cut2)
					case here(again.trial()):
						t.Fatalf("start %d cut %d,%d: still marked as unconfirmed", start, cut, cut2)
					}
					// And the next attempt goes through.
					if _, err := again.InstallFile(manifest(t, "p", fresh), src); err != nil {
						t.Fatalf("start %d cut %d,%d: next attempt: %v", start, cut, cut2, err)
					}
					if read(again.Cur()) != string(fresh) {
						t.Fatal("next attempt did not install")
					}
				}
			}
		})
	}
}

func TestABinaryThatDoesNotWorkIsNotKept(t *testing.T) {
	for _, kind := range []string{"bad", "fussy"} {
		for _, had := range []bool{true, false} {
			in := installer(t.TempDir())
			old := fakeBin("good", 1, 100)
			if had {
				write(t, in.Cur(), old)
			}
			src := filepath.Join(in.Home, "src")
			b := fakeBin(kind, 2, 100)
			write(t, src, b)
			_, err := in.InstallFile(manifest(t, "p", b), src)
			if err == nil {
				t.Fatalf("%s: installed", kind)
			}
			if had && read(in.Cur()) != string(old) {
				t.Errorf("%s: the old version is gone: %v", kind, err)
			}
			if !had && here(in.Cur()) {
				t.Errorf("%s: a version that does not work is still installed: %v", kind, err)
			}
		}
	}
}

func TestDamagedFileOnAStick(t *testing.T) {
	in := installer(t.TempDir())
	b := fakeBin("good", 1, ChunkSize*3)
	src := filepath.Join(in.Home, "src")
	write(t, src, b)
	m := manifest(t, "p", b)
	b[ChunkSize+5] ^= 1
	write(t, src, b)
	if _, err := in.InstallFile(m, src); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Fatal(err)
	}
	if here(in.Cur()) {
		t.Fatal("installed")
	}
}

func TestManifestsThatDoNotAddUp(t *testing.T) {
	ok := manifest(t, "p", fakeBin("good", 1, 200000))
	for name, change := range map[string]func(*Manifest){
		"empty":          func(m *Manifest) { m.Size = 0 },
		"negative":       func(m *Manifest) { m.Size = -1 },
		"huge":           func(m *Manifest) { m.Size = MaxPayload + 1 },
		"tiny chunks":    func(m *Manifest) { m.Chunk = 1 },
		"no chunks":      func(m *Manifest) { m.Chunk = 0 },
		"fewer hashes":   func(m *Manifest) { m.Chunks = m.Chunks[32:] },
		"another size":   func(m *Manifest) { m.Size += ChunkSize },
		"no hash":        func(m *Manifest) { m.SHA256 = "" },
		"not hex":        func(m *Manifest) { m.SHA256 = strings.Repeat("z", 64) },
		"oversize chunk": func(m *Manifest) { m.Chunk = 1 << 30 },
	} {
		m := ok
		change(&m)
		if m.Valid() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOnlyOneInstallAtATime(t *testing.T) {
	defer func(a, b time.Duration) { lockBeat, lockStale = a, b }(lockBeat, lockStale)
	lockBeat, lockStale = 20*time.Millisecond, 400*time.Millisecond
	in := installer(t.TempDir())
	unlock, err := in.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.Lock(); err == nil {
		t.Fatal("two at once")
	}
	unlock()
	write(t, filepath.Join(in.dir(), "lock"), []byte("left by a crash"))
	unlock, err = in.Lock()
	if err != nil {
		t.Fatalf("a dead install blocks the next one: %v", err)
	}
	unlock()
	if here(filepath.Join(in.dir(), "lock")) {
		t.Error("lock left behind")
	}
}

// bench is a host and a device, both on this computer, talking over 127.0.0.1.
type bench struct {
	t      *testing.T
	host   *Host
	target *Target
	addr   string
	body   []byte
	ran    []string
	setup  error
	logs   []string
	ended  chan error
	mu     sync.Mutex
}

func newBench(t *testing.T, body []byte) *bench {
	t.Helper()
	b := &bench{t: t, body: body, ended: make(chan error, 32)}
	home, device := t.TempDir(), t.TempDir()
	log := func(f string, a ...any) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.logs = append(b.logs, fmt.Sprintf(f, a...))
	}
	write(t, filepath.Join(home, "payloads", BinaryName("linux-arm64")), body)
	code, err := link.NewCode()
	if err != nil {
		t.Fatal(err)
	}
	b.host = &Host{Home: home, Name: "fast", Version: "9", Code: code, Setup: SetupArgs{RAMGB: 2}, Log: log,
		Payloads: &Payloads{Dir: filepath.Join(home, "payloads"), Host: "x-y", Version: "9"},
		Done:     func(_ Device, err error) { b.ended <- err }}
	if err := b.host.Start(); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close(); b.host.Stop() })
	go b.host.Serve(l)
	b.addr = l.Addr().String()
	b.target = &Target{In: installer(device), Addr: b.addr, Code: code, Platform: "linux-arm64", Name: "slow", CPUs: 1, Log: log,
		Sleep: func(time.Duration) {}, Limit: 5, Task: func(k Task) (string, error) {
			b.ran = append(b.ran, k.Name)
			if k.Name == "setup" {
				return "setup says", b.setup
			}
			return "report says", nil
		}}
	return b
}

func (b *bench) device() Device {
	b.t.Helper()
	ds := Devices(b.host.Home)
	if len(ds) != 1 {
		b.t.Fatalf("%d devices, logs:\n%s", len(ds), strings.Join(b.logs, "\n"))
	}
	return ds[0]
}

func (b *bench) join() {
	b.t.Helper()
	if err := b.target.Join(); err != nil {
		b.t.Fatalf("%v\n%s", err, strings.Join(b.logs, "\n"))
	}
	if read(b.target.In.Cur()) != string(b.body) {
		b.t.Fatal("what is installed is not what was sent")
	}
}

func TestJoinInstallsSetsUpAndReports(t *testing.T) {
	b := newBench(t, fakeBin("good", 1, 5*ChunkSize+123))
	b.join()
	if err := <-b.ended; err != nil {
		t.Fatal(err)
	}
	d := b.device()
	dir, _ := DeviceDir(b.host.Home, d.ID)
	if !d.Setup || d.Installed != manifest(t, "p", b.body).SHA256 || read(filepath.Join(dir, "report.txt")) != "report says\n" || strings.Join(b.ran, " ") != "setup report" {
		t.Errorf("%+v %v", d, b.ran)
	}

	// Later, without a code: an update, with the key from the first time.
	b.body = fakeBin("good", 2, 3*ChunkSize)
	write(t, filepath.Join(b.host.Home, "payloads", BinaryName("linux-arm64")), b.body)
	b.host.Payloads = &Payloads{Dir: b.host.Payloads.Dir, Host: "x-y", Version: "10"}
	b.target.Code, b.target.Policy, b.ran = "", true, nil
	b.join()
	if d2 := b.device(); d2.Version != "10" || !bytes.Equal(d.Key, d2.Key) || strings.Join(b.ran, " ") != "service report" {
		t.Errorf("%+v %v", d2, b.ran)
	}
	// Once more: nothing to send.
	b.logs = nil
	b.join()
	if s := strings.Join(b.logs, "\n"); strings.Contains(s, "sent") || !strings.Contains(s, "already") {
		t.Error(s)
	}
	// A new code gives a new key, so naming a device does not hand out its old one.
	b.target.Code = b.host.Code
	b.join()
	if bytes.Equal(b.device().Key, d.Key) {
		t.Error("the old key was given out again")
	}
	// Without any code after the host forgot the device: says what to do.
	if err := os.RemoveAll(devicesDir(b.host.Home)); err != nil {
		t.Fatal(err)
	}
	b.target.Code = ""
	if err := b.target.Join(); err == nil || !strings.Contains(err.Error(), "pair again") {
		t.Error(err)
	}
}

func TestAWrongCodeInstallsNothing(t *testing.T) {
	b := newBench(t, fakeBin("good", 1, 1000))
	b.target.Code, _ = link.NewCode()
	var r link.Refused
	if err := b.target.Join(); !errors.As(err, &r) {
		t.Fatal(err)
	}
	if here(b.target.In.Cur()) || len(Devices(b.host.Home)) != 0 {
		t.Error("something happened anyway")
	}
	b.target.Code = ""
	if err := b.target.Join(); err == nil || !strings.Contains(err.Error(), "needs the code") {
		t.Error(err)
	}
}

// proxy passes bytes on and pulls the cable after a random number of them.
// With reset, what the device has not read yet is thrown away too; how much that is depends on how
// busy this machine is.
func proxy(t *testing.T, to string, reset bool, cut func(n int) int64) (string, *atomic.Int64) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var down atomic.Int64
	go func() {
		for n := 0; ; n++ {
			c, err := l.Accept()
			if err != nil {
				return
			}
			h, err := net.Dial("tcp4", to)
			if err != nil {
				c.Close()
				return
			}
			go func() { _, _ = io.Copy(h, c); h.Close() }()
			go func() {
				k, _ := io.CopyN(c, h, cut(n))
				down.Add(k)
				if reset {
					_ = c.(*net.TCPConn).SetLinger(0)
				} else {
					_ = c.(*net.TCPConn).CloseWrite()
					h.Close()
					_, _ = io.Copy(io.Discard, c)
				}
				c.Close()
				h.Close()
			}()
		}
	}()
	return l.Addr().String(), &down
}

func TestACableThatKeepsFallingOut(t *testing.T) {
	for name, reset := range map[string]bool{"cut": false, "reset": true} {
		t.Run(name, func(t *testing.T) {
			size := 60*ChunkSize + 77
			b := newBench(t, fakeBin("good", 1, size))
			r, cuts := rand.New(rand.NewSource(5)), 0
			addr, down := proxy(t, b.addr, reset, func(n int) int64 { cuts = n; return 300_000 + r.Int63n(700_000) })
			b.target.Addr = addr
			b.join()
			if got := strings.Count(strings.Join(b.ran, " "), "setup"); got != 1 {
				t.Errorf("setup ran %d times", got)
			}
			// Everything that arrived whole is kept: a cut costs the chunk it hit and a new greeting.
			// (After a reset the system drops what was not read yet, so there the cost depends on load.)
			d := down.Load()
			t.Logf("%d bytes for %d, %d cuts", d, size, cuts)
			if most := int64(size) + int64(cuts+1)*(ChunkSize+20_000); !reset && (d > most || cuts < 3) {
				t.Errorf("%d bytes went over the cable for a file of %d in %d cuts, at most %d were needed", d, size, cuts, most)
			}
		})
	}
}

func TestACableThatIsCutWhileTasksRun(t *testing.T) {
	b := newBench(t, fakeBin("good", 1, 1000))
	var kill func()
	addr, _ := proxy(t, b.addr, true, func(n int) int64 { return 1 << 40 })
	b.target.Addr = addr
	inner := b.target.Task
	cuts := 0
	b.target.Task = func(k Task) (string, error) {
		out, err := inner(k)
		if cuts++; cuts == 1 {
			kill()
		}
		return out, err
	}
	// The cable goes by closing the host's end of every connection.
	var mu sync.Mutex
	var conns []net.Conn
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go b.host.Serve(tap{l, func(c net.Conn) { mu.Lock(); conns = append(conns, c); mu.Unlock() }})
	b.target.Addr = l.Addr().String()
	kill = func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			c.Close()
		}
	}
	b.join()
	if s := strings.Join(b.ran, " "); s != "setup report" {
		t.Errorf("ran %q", s)
	}
	if d := b.device(); !d.Setup {
		t.Errorf("%+v", d)
	}
}

type tap struct {
	net.Listener
	f func(net.Conn)
}

func (t tap) Accept() (net.Conn, error) {
	c, err := t.Listener.Accept()
	if err == nil {
		t.f(c)
	}
	return c, err
}

func TestNothingAnswers(t *testing.T) {
	b := newBench(t, fakeBin("good", 1, 1000))
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b.target.Addr = l.Addr().String()
	l.Close()
	b.target.Limit = 1
	if err := b.target.Join(); err == nil || !strings.Contains(err.Error(), "firewall") {
		t.Error(err)
	}
}

func TestDamageOnTheWayIsNeverInstalled(t *testing.T) {
	b := newBench(t, fakeBin("good", 1, 4*ChunkSize))
	if _, err := b.host.Payloads.Get("linux-arm64"); err != nil {
		t.Fatal(err)
	}
	// The manifest is made; now the file behind it changes.
	bad := bytes.Clone(b.body)
	bad[2*ChunkSize+1] ^= 1
	write(t, filepath.Join(b.host.Home, "payloads", BinaryName("linux-arm64")), bad)
	if err := b.target.Join(); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Error(err)
	}
	if here(b.target.In.Cur()) {
		t.Error("installed")
	}
	// The three good chunks are kept.
	p, err := b.target.In.OpenPart(manifest(t, "p", b.body))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if m := p.Missing(); len(m) != 1 && len(m) != 2 {
		t.Errorf("missing %v", m)
	}
}

func TestFailuresReachBothScreens(t *testing.T) {
	b := newBench(t, fakeBin("bad", 1, 30*ChunkSize))
	if err := b.target.Join(); err == nil || !strings.Contains(err.Error(), "does not run on this device") {
		t.Errorf("device: %v", err)
	}
	if err := <-b.ended; err == nil || !strings.Contains(err.Error(), "does not run on this device") {
		t.Errorf("host: %v", err)
	}
	if d := b.device(); d.LastError == "" || d.Installed != "" {
		t.Errorf("%+v", d)
	}

	b = newBench(t, fakeBin("good", 1, 1000))
	b.setup = errors.New("disk full")
	if err := b.target.Join(); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("device: %v", err)
	}
	if err := <-b.ended; err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("host: %v", err)
	}
	if d := b.device(); d.Setup || d.Installed == "" || strings.Join(b.ran, " ") != "setup report" {
		t.Errorf("%+v %v", d, b.ran)
	}

	b = newBench(t, fakeBin("good", 1, 1000))
	b.target.Platform = "plan9-mips"
	if err := b.target.Join(); err == nil || !strings.Contains(err.Error(), "no JunkMaxxer for plan9-mips") {
		t.Errorf("device: %v", err)
	}
	if err := <-b.ended; err == nil { // it still writes this device's record
		t.Error("host: no error")
	}
}

func TestAServiceThatStaysOldIsReported(t *testing.T) {
	b := newBench(t, fakeBin("good", 1, 100))
	b.target.Policy = true
	inner := b.target.Task
	b.target.Task = func(k Task) (string, error) {
		if out, err := inner(k); k.Name != "service" {
			return out, err
		}
		return "", errors.New("jm: the service did not stop")
	}
	b.join()
	if d := b.device(); d.Installed == "" || !d.Setup || !strings.Contains(d.LastError, "old version: ") || !strings.Contains(d.LastError, "did not stop") {
		t.Errorf("%+v", d)
	}
}

func TestWhoDecidesAboutSetup(t *testing.T) {
	for _, c := range []struct {
		name                  string
		host, device          float64
		hostNo, devNo, policy bool
		ran                   string
		setup                 bool
	}{
		{"host", 2, 0, false, false, false, "setup report", true},
		{"device", 0, 2, false, false, false, "setup report", true},
		{"nobody", 0, 0, false, false, false, "report", false},
		{"host says no", 2, 2, true, false, false, "report", false},
		{"device says no", 2, 0, false, true, false, "report", false},
		{"already set up", 2, 0, false, false, true, "service report", true},
	} {
		b := newBench(t, fakeBin("good", 1, 100))
		b.host.Setup.RAMGB, b.host.NoSetup = c.host, c.hostNo
		b.target.RAMGB, b.target.NoSetup, b.target.Policy = c.device, c.devNo, c.policy
		b.join()
		if got := strings.Join(b.ran, " "); got != c.ran || b.device().Setup != c.setup {
			t.Errorf("%s: ran %q, setup %v", c.name, got, b.device().Setup)
		}
	}
}

func TestTheDeviceIsAskedOnlyWhenItMatters(t *testing.T) {
	for _, c := range []struct {
		host   float64
		no     bool
		answer float64
		asked  int
		ran    string
	}{{2, false, 4, 0, "setup report"}, {0, true, 4, 0, "report"}, {0, false, 4, 1, "setup report"}, {0, false, 0, 1, "report"}} {
		b := newBench(t, fakeBin("good", 1, 40*ChunkSize))
		b.host.Setup.RAMGB, b.host.NoSetup = c.host, c.no
		asked := 0
		b.target.AskRAM = func() float64 { asked++; return c.answer }
		// The cable goes once after the question; it is not asked again.
		b.target.Addr, _ = proxy(t, b.addr, true, func(n int) int64 {
			if n == 0 {
				return 600_000
			}
			return 1 << 40
		})
		b.join()
		if got := strings.Join(b.ran, " "); asked != c.asked || got != c.ran {
			t.Errorf("%+v: asked %d times, ran %q", c, asked, got)
		}
	}
}

func TestGist(t *testing.T) {
	for in, want := range map[string]string{
		"plan\n1. x\n\njm: no room\nexit status 1": "no room exit status 1", "jm: a": "a", "x jm: a": "x jm: a", "": "",
	} {
		if got := gist(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// A host that proved itself still cannot make the device do things out of order.
func TestAHostThatBreaksTheOrder(t *testing.T) {
	code, _ := link.NewCode()
	secret, _ := link.CodeSecret(code)
	body := fakeBin("good", 1, 100)
	for name, act := range map[string]func(c *link.Conn){
		"task first":  func(c *link.Conn) { _ = c.SendJSON(link.TTask, Task{Name: "report"}) },
		"bye first":   func(c *link.Conn) { _ = c.Send(link.TBye) },
		"chunk first": func(c *link.Conn) { _ = c.Send(link.TChunk, []byte{0, 0, 0, 0}, body) },
		"short key": func(c *link.Conn) {
			_ = c.SendJSON(link.TOffer, Offer{Key: []byte("k"), Manifest: manifest(t, "p", body)})
		},
		"bad manifest": func(c *link.Conn) { _ = c.SendJSON(link.TOffer, Offer{Key: make([]byte, 32)}) },
		"task for a chunk": func(c *link.Conn) {
			_ = c.SendJSON(link.TOffer, Offer{Key: make([]byte, 32), Manifest: manifest(t, "p", body)})
			_ = c.SendJSON(link.TTask, Task{Name: "report"})
		},
	} {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		cert, err := link.Certificate()
		if err != nil {
			t.Fatal(err)
		}
		tries := 0
		go func() {
			for {
				raw, err := l.Accept()
				if err != nil {
					return
				}
				tries++
				c, _, err := link.Accept(raw, cert, func(string) []byte { return secret })
				if err != nil {
					continue
				}
				_, _, _ = c.Recv()
				act(c)
				for err == nil {
					_, _, err = c.Recv()
				}
				c.Close()
			}
		}()
		tg := &Target{In: installer(t.TempDir()), Addr: l.Addr().String(), Code: code, Limit: 3, Log: func(string, ...any) {}, Sleep: func(time.Duration) {},
			Task: func(Task) (string, error) { t.Errorf("%s: a task ran", name); return "", nil }}
		err = tg.Join()
		l.Close()
		var f fatal
		if !errors.As(err, &f) || tries != 1 || here(tg.In.Cur()) {
			t.Errorf("%s: %v after %d tries", name, err, tries)
		}
	}
}

func TestTheTaskTableIsClosed(t *testing.T) {
	in := installer(t.TempDir())
	var got []string
	in.Run = func(_ context.Context, _ string, args ...string) (string, error) { got = args; return "", nil }
	for _, k := range []Task{{Name: "sh"}, {Name: "report -x"}, {Name: ""}, {Name: "setup"}, {Name: "setup", Setup: SetupArgs{RAMGB: -1}}, {Name: "setup", Setup: SetupArgs{RAMGB: 1e9}}, {Name: "setup", Setup: SetupArgs{RAMGB: 1, ScratchGB: -1}}} {
		if _, err := in.Do(k); err == nil || got != nil {
			t.Errorf("%+v ran %v", k, got)
		}
	}
	if _, err := in.Do(Task{Name: "setup", Setup: SetupArgs{RAMGB: 0.5, ScratchGB: 3, NoService: true}}); err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(got, " "); s != "setup -ram-gb=0.5 -scratch-gb=3 -no-pressure -no-service -apply" {
		t.Error(s)
	}
}

func TestTheFirstDownload(t *testing.T) {
	b := newBench(t, fakeBin("good", 1, 3*ChunkSize+9))
	write(t, filepath.Join(b.host.Home, "payloads", BinaryName(Bootstrap)), []byte("good win"))
	write(t, filepath.Join(b.host.Home, "payloads", BinaryName(Bootstrap32)), []byte("good win32"))
	get := func(path string) (int, string) {
		r, err := http.Get("http://" + b.addr + path)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		s, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(s)
	}
	if c, s := get("/win"); c != 200 || s != "good win" {
		t.Error(c, s)
	}
	if c, s := get("/win32"); c != 200 || s != "good win32" {
		t.Error(c, s)
	}
	if c, s := get("/bin/linux-arm64"); c != 200 || s != string(b.body) {
		t.Error(c, len(s))
	}
	for _, p := range []string{"/bin/..%2f..%2fkey", "/bin/", "/bin/linux-arm64%2f..", "/x", "/key"} {
		if c, _ := get(p); c != 404 {
			t.Errorf("%s: %d", p, c)
		}
	}
	for _, p := range []string{"/", "/sh"} {
		c, s := get(p)
		if c != 200 || !strings.Contains(s, b.addr) || strings.Contains(s, "@ADDR@") {
			t.Errorf("%s: %d", p, c)
		}
		if strings.Contains(s, b.host.Code) {
			t.Errorf("%s gives the pairing code away", p)
		}
	}
}

func TestWhichAddressesAreUsed(t *testing.T) {
	up := net.FlagUp | net.FlagRunning
	ifs := []net.Interface{{Name: "cable", Flags: up}, {Name: "wifi", Flags: up}, {Name: "lo", Flags: up | net.FlagLoopback}, {Name: "off", Flags: net.FlagUp}, {Name: "public", Flags: up}}
	ips := map[string]string{"cable": "169.254.3.4/16", "wifi": "192.168.1.5/24", "lo": "127.0.0.1/8", "off": "169.254.9.9/16", "public": "8.8.8.8/24"}
	addrs := func(i net.Interface) ([]net.Addr, error) {
		ip, n, _ := net.ParseCIDR(ips[i.Name])
		_, v6, _ := net.ParseCIDR("fe80::1/64")
		return []net.Addr{&net.IPNet{IP: ip, Mask: n.Mask}, v6}, nil
	}
	names := func(lan bool) (s string) {
		for _, r := range Addresses(ifs, addrs, lan) {
			s += fmt.Sprint(r.Iface, r.Direct, " ")
		}
		return
	}
	if s := names(false); s != "cabletrue " {
		t.Error(s)
	}
	if s := names(true); s != "cabletrue wififalse " {
		t.Error(s)
	}
}

func TestListenFollowsTheCable(t *testing.T) {
	b := newBench(t, fakeBin("good", 1, 100))
	l, err := net.Listen("tcp4", "127.0.0.1:0") // a free port
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	var in atomic.Bool
	events := make(chan bool, 9)
	stop, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		b.host.Listen(func() []Reachable {
			if in.Load() {
				return []Reachable{{IP: net.IPv4(127, 0, 0, 1), Iface: "x"}}
			}
			return nil
		}, port, 10*time.Millisecond, stop, func(_ Reachable, up bool, err error) {
			if err != nil {
				t.Error(err)
			}
			events <- up
		})
	}()
	in.Store(true)
	if !<-events {
		t.Fatal("not up")
	}
	b.target.Addr = fmt.Sprintf("127.0.0.1:%d", port)
	b.join()
	in.Store(false)
	if <-events {
		t.Fatal("not down")
	}
	in.Store(true)
	if !<-events {
		t.Fatal("not up again")
	}
	close(stop)
	<-ended
	if c, err := net.Dial("tcp4", b.target.Addr); err == nil {
		c.Close()
		t.Error("still listening after the end")
	}
}

func TestPayloadsAreBuiltForOldProcessorsAndNeverStale(t *testing.T) {
	dir := t.TempDir()
	var env []string
	fail := false
	p := func() *Payloads {
		return &Payloads{Dir: dir, Source: "src", Self: filepath.Join(dir, "self"), Host: "linux-amd64", Version: "9",
			Go: func(_ string, e []string, args ...string) error {
				if env = e; fail {
					return errors.New("does not compile")
				}
				for i, a := range args {
					if a == "-o" {
						return os.WriteFile(args[i+1], []byte("built"), 0o700)
					}
				}
				return errors.New("no -o")
			}}
	}
	last := func(k string) (v string) {
		for _, e := range env {
			if s, ok := strings.CutPrefix(e, k+"="); ok {
				v = s
			}
		}
		return
	}
	if _, err := p().Get("linux-386soft"); err != nil {
		t.Fatal(err)
	}
	if last("GO386") != "softfloat" || last("GOARCH") != "386" || last("CGO_ENABLED") != "0" {
		t.Error(env)
	}
	if _, err := p().Get("windows-amd64"); err != nil {
		t.Fatal(err)
	}
	if last("GOAMD64") != "v1" || last("GO386") != "sse2" || last("GOFLAGS") != "" {
		t.Error(env)
	}
	fail = true
	if _, err := p().Get("windows-amd64"); err == nil {
		t.Error("an old binary was passed off as the current source")
	}
	q := p()
	q.Source = ""
	if _, err := q.Get("windows-amd64"); err != nil {
		t.Errorf("without source the earlier binary is all there is: %v", err)
	}
	for _, bad := range []string{"", "linux", "../x-y", "linux-", "linux-a/b", "LINUX-amd64"} {
		if _, err := q.Get(bad); err == nil {
			t.Errorf("%q", bad)
		}
	}
}
