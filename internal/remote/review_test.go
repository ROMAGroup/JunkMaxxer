package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/link"
	"junkmaxxer/internal/policy"
)

func TestOldComputerLosesItsConnection(t *testing.T) {
	p := newPair(t)
	s := p.connect(t)
	setLink(t, p.dev, bytes.Repeat([]byte{5}, 32)) // jm join OTHER CODE -allow-remote
	if _, err := Allow(p.dev); err != nil {
		t.Fatal(err)
	}
	if ok, why := p.d.may(pairOf(bytes.Repeat([]byte{9}, 32))); ok || !strings.Contains(why, "another computer") {
		t.Errorf("%v %q", ok, why)
	}
	if ok, why := p.d.may(pairOf(bytes.Repeat([]byte{5}, 32))); !ok {
		t.Errorf("the new one may not: %s", why)
	}
	f := filepath.Join(t.TempDir(), "x")
	if _, err := s.Put(f, "", []byte("x")); err == nil || read(f) != "" {
		t.Error("the computer paired before still writes files")
	}
}

func TestElevatedUnknown(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("elsewhere the user ID says it")
	}
	t.Setenv("SystemRoot", t.TempDir())
	if !Elevated() {
		t.Error("rights unknown, but treated as not elevated")
	}
}

func protect(t *testing.T, p *pair, at string) {
	t.Helper()
	var pol policy.Policy
	must(t, json.Unmarshal([]byte(policy.Example()), &pol))
	pol.Protect = []string{at}
	writeJSON(t, policy.Path(p.dev), pol)
}

func TestUndoInProtected(t *testing.T) {
	p := newPair(t)
	at := t.TempDir()
	s := p.connect(t)
	f := filepath.Join(at, "x")
	write(t, f, []byte("old"))
	if _, err := s.Put(f, sum([]byte("old")), []byte("new")); err != nil {
		t.Fatal(err)
	}
	protect(t, p, at)
	if _, err := s.Do(Op{Do: DoUndo}); err == nil || read(f) != "new" {
		t.Error("undo wrote into a protected folder")
	}
}

func TestProtectedSpellings(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows has these spellings")
	}
	p := newPair(t)
	at := filepath.Join(t.TempDir(), "keepfolder")
	must(t, os.MkdirAll(at, 0o700))
	protect(t, p, at)
	s := p.connect(t)
	for i, n := range []string{`\\.\` + at, `\\?\` + at, strings.ToUpper(at), `\\localhost\` + strings.Replace(at, ":", "$", 1), `\\127.0.0.1\` + strings.Replace(at, ":", "$", 1)} {
		_, _ = s.Put(n+`\sub\x`+strconv.Itoa(i), "", []byte("x"))
		if _, err := os.Stat(filepath.Join(at, "sub")); err == nil {
			t.Fatalf("wrote into the protected folder as %s", n)
		}
	}
	if _, err := s.Put(filepath.Join(t.TempDir(), "sub", "x"), "", []byte("x")); err != nil {
		t.Errorf("an ordinary folder is refused too: %v", err)
	}
}

func TestLogIsNotBlinded(t *testing.T) {
	p := newPair(t)
	s := p.connect(t)
	must(t, s.c.Send(link.TTask, []byte(`{"do":"get","path":"`+strings.Repeat("<", 200<<10)+`"}`)))
	_, _ = s.answer(nil)
	s.Kill()
	s = p.connect(t)
	if _, err := s.Put(filepath.Join(t.TempDir(), "x"), "", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if l := Log(p.dev, 10); len(l) != 2 || l[1].Do != DoPut {
		t.Errorf("the write is not in the log: %d lines", len(l))
	}
}

func TestLongRepliesFitIntoOneFrame(t *testing.T) {
	p := newPair(t)
	s := p.connect(t)
	for i := range 200 {
		record(p.dev, Event{Do: "run", What: strconv.Itoa(i) + strings.Repeat(`"`, 8000)})
	}
	r, err := s.Do(Op{Do: DoLog, N: 200})
	if err != nil || len(r.Log) < 20 || !strings.HasPrefix(r.Log[len(r.Log)-1].What, "199") {
		t.Errorf("%d lines, %v; want the newest that fit", len(r.Log), err)
	}
	if n := fitting(50, func(int) any { return strings.Repeat("x", 64<<10) }); n < 10 || n > 16 {
		t.Errorf("%d values of 64 KB fit into a frame of %d KB", n, link.MaxFrame>>10)
	}
}

func TestHomeIsClean(t *testing.T) {
	t.Setenv("USERPROFILE", "C:\\x\x1b]0;pwned\a")
	t.Setenv("HOME", "/x\x1b]0;pwned\a")
	if s := newPair(t).connect(t); link.Clean(s.Home) != s.Home || s.Home == "" {
		t.Errorf("%q", s.Home)
	}
}

func TestStrangersDoNotShutOutTheDevice(t *testing.T) {
	p := newPair(t)
	p.stop()
	at := net.JoinHostPort("127.0.0.1", strconv.Itoa(p.w.Port))
	w := p.w
	got := make(chan error, 1)
	go func() {
		s, err := w.Connect(context.Background())
		if s != nil {
			s.Kill()
		}
		got <- err
	}()
	for n, end := 0, time.Now().Add(10*time.Second); n < 16 && time.Now().Before(end); {
		if c, err := net.Dial("tcp", at); err == nil {
			defer c.Close()
			n++
		} else {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if c, err := link.Dial(at, 10*time.Second, "dev1", bytes.Repeat([]byte{9}, 32)); err == nil {
		defer c.Close()
		_ = c.SendJSON(link.TState, Hello{Name: "x"})
	}
	if err := <-got; err != nil {
		t.Error("16 silent strangers shut the paired device out:", err)
	}
}

// The file is looked at once more when all of it has arrived, because that can take a while.
func TestAChangeWhileAFileArrivesIsNotLost(t *testing.T) {
	d := &Device{Home: t.TempDir()}
	f := filepath.Join(t.TempDir(), "x")
	write(t, f, []byte("changed meanwhile"))
	write(t, f+".new", []byte("new"))
	if _, err := d.replace(f, f+".new", sum([]byte("as it was read")), sum([]byte("new"))); err == nil || read(f) != "changed meanwhile" {
		t.Errorf("%v, now %q", err, read(f))
	}
}

func TestUndoTakesNoPathForAnID(t *testing.T) {
	d := &Device{Home: t.TempDir()}
	f := filepath.Join(t.TempDir(), "x")
	write(t, f, []byte("new"))
	writeJSON(t, filepath.Join(dir(d.Home), "evil", "change.json"), change{Path: f, New: sum([]byte("new"))})
	if _, err := d.undo("../evil"); err == nil || read(f) != "new" {
		t.Errorf("%v, now %q", err, read(f))
	}
}

// Between two requests, or during a long one, nobody asks: only the watcher notices.
func TestAnIdleConnectionEndsWithThePairing(t *testing.T) {
	p := newPair(t)
	s := p.connect(t)
	setLink(t, p.dev, bytes.Repeat([]byte{5}, 32))
	if _, err := Allow(p.dev); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { defer close(ended); _, _, _ = recv(s.c) }()
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Error("the connection of the computer paired before stays open")
	}
}

func TestAShareIsNoWayIntoAProtectedFolder(t *testing.T) {
	p := newPair(t)
	protect(t, p, t.TempDir())
	for _, n := range []string{`\\localhost\ADMIN$\Temp\x`, `\\.\C:\x`, `\\?\GLOBALROOT\x`} {
		if p.d.guarded(n) == nil {
			t.Errorf("%s allowed", n)
		}
	}
}

func TestALongListFitsIntoOneFrame(t *testing.T) {
	d, at := &Device{Home: t.TempDir()}, t.TempDir()
	for i := range 900 { // & takes six bytes in JSON
		write(t, filepath.Join(at, strconv.Itoa(i)+strings.Repeat("&", 230)), nil)
	}
	r, err := d.list(Op{Path: at})
	b, _ := json.Marshal(r)
	if err != nil || !r.More || len(r.Entries) < 100 || len(b) > link.MaxFrame {
		t.Errorf("%d entries, more %v, %d bytes, %v", len(r.Entries), r.More, len(b), err)
	}
}

func TestAnIDFromTheDeviceIsChecked(t *testing.T) {
	p := newPair(t)
	p.stop()
	at := net.JoinHostPort("127.0.0.1", strconv.Itoa(p.w.Port))
	go func() {
		for range 200 {
			c, err := link.Dial(at, time.Second, "dev1", bytes.Repeat([]byte{9}, 32))
			if err != nil {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			defer c.Close()
			_ = c.SendJSON(link.TState, Hello{Name: "x"})
			_, _, _ = recv(c)
			_ = c.SendJSON(link.TResult, Reply{OK: true, ID: "1; shutdown"})
			_, _, _ = recv(c)
			return
		}
	}()
	s := p.connect(t)
	defer s.Kill()
	if r, err := s.Do(Op{Do: DoUndo}); err == nil {
		t.Errorf("%q would be printed inside a command to type", r.ID)
	}
}

func TestADriveLetterIsNoWayIntoAProtectedFolder(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows has drive letters")
	}
	p, at := newPair(t), t.TempDir()
	protect(t, p, at)
	old := realDrive
	defer func() { realDrive = old }()
	asked := ""
	realDrive = func(vol string) error { asked += vol; return errors.New("a folder") }
	if p.d.guarded(`q:\x`) == nil || !strings.EqualFold(asked, "q:") {
		t.Errorf("another letter: allowed, or not looked at (%q)", asked)
	}
	asked = ""
	if err := p.d.guarded(filepath.Join(t.TempDir(), "x")); err != nil || asked != "" {
		t.Errorf("the protected folder's own drive: %v, asked about %q", err, asked)
	}
	link := filepath.Join(t.TempDir(), "link")
	if os.Symlink(`\\localhost\ADMIN$`, link) == nil && p.d.guarded(filepath.Join(link, "x")) == nil {
		t.Error("a link to a share: allowed")
	}
	var pol policy.Policy
	must(t, json.Unmarshal([]byte(policy.Example()), &pol))
	pol.Protect = []string{at, t.TempDir()}
	writeJSON(t, policy.Path(p.dev), pol)
	n := 0
	realDrive = func(string) error { n++; return nil }
	if err := p.d.guarded(`q:\x`); err != nil || n != 1 {
		t.Errorf("two protected folders: %v, asked %d times", err, n)
	}
	realDrive = func(string) error { return nil }
	if err := p.d.guarded(`q:\x`); err != nil {
		t.Errorf("a second real drive is refused: %v", err)
	}
}

func TestIsSubst(t *testing.T) {
	list := "Q:\\: => C:\\keep\r\nR:\\: => UNC\\host\\share\r\n"
	for vol, want := range map[string]bool{"Q:": true, "q:": true, "R:": true, "C:": false, "D:": false} {
		if isSubst(list, vol) != want {
			t.Errorf("%s: want %v", vol, want)
		}
	}
	if isSubst("", "Q:") {
		t.Error("nothing is mapped")
	}
}

// With the system's own tools. Making a drive letter changes the desktop of whoever is signed in,
// so that half runs only on a machine that is there for tests.
func TestRealDrive(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows has drive letters")
	}
	if err := realDrive(filepath.VolumeName(os.Getenv("SystemRoot"))); err != nil {
		t.Errorf("the system drive: %v", err)
	}
	if os.Getenv("CI") != "" {
		at, vol := t.TempDir(), ""
		for c := 'Z'; c > 'F' && vol == ""; c-- {
			if _, err := os.Stat(string(c) + `:\`); err != nil && exec.Command("subst", string(c)+":", at).Run() == nil {
				vol = string(c) + ":"
			}
		}
		if vol == "" {
			t.Fatal("no drive letter could be made")
		}
		defer func() { _ = exec.Command("subst", vol, "/D").Run() }()
		if realDrive(vol) == nil {
			t.Errorf("%s stands for a folder and is taken for a drive", vol)
		}
		p := newPair(t)
		protect(t, p, filepath.Dir(at)) // the letter begins inside it
		if p.d.guarded(vol+`\x`) == nil {
			t.Error("a way into the protected folder")
		}
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(vol+`\`, link); err != nil {
			t.Log("no links here:", err)
		} else if p.d.guarded(filepath.Join(link, "x")) == nil {
			t.Error("a way into the protected folder through a link")
		}
	}
	t.Setenv("SystemRoot", t.TempDir())
	if realDrive("C:") == nil {
		t.Error("without the tools it cannot be told, and was allowed")
	}
}

func TestWhatTheToolsSayAboutADrive(t *testing.T) {
	old := systemTool
	defer func() { systemTool = old }()
	failed := exec.Command(os.Args[0], "-no-such-flag").Run() // a program that ran and said no
	var exit *exec.ExitError
	if !errors.As(failed, &exit) {
		t.Fatal(failed)
	}
	missing := errors.New("not there")
	for name, c := range map[string]struct {
		list     string
		subst    error
		use      error
		ordinary bool
	}{
		"an ordinary drive":  {"", nil, failed, true},
		"another is a subst": {"R:\\: => C:\\keep\r\n", nil, failed, true},
		"a folder":           {"Q:\\: => C:\\keep\r\n", nil, failed, false},
		"a share":            {"", nil, nil, false},
		"no subst":           {"", missing, failed, false},
		"no net":             {"", nil, missing, false},
	} {
		systemTool = func(_ context.Context, tool string, args ...string) ([]byte, error) {
			if tool == "subst.exe" {
				return []byte(c.list), c.subst
			}
			if strings.Join(args, " ") != "use Q:" {
				t.Errorf("%s %q", tool, args)
			}
			return nil, c.use
		}
		if err := realDrive("Q:"); (err == nil) != c.ordinary {
			t.Errorf("%s: %v", name, err)
		}
	}
}
