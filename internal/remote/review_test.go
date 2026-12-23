package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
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
