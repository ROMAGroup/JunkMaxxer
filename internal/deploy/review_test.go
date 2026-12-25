package deploy

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStrangersDoNotKeepTheCompilerBusy(t *testing.T) {
	b := newBench(t, []byte("x"))
	var n atomic.Int32
	b.host.Payloads.Source = t.TempDir()
	b.host.Payloads.Go = func(string, []string, ...string) error { n.Add(1); return net.ErrClosed }
	ask := func(p string) int32 {
		t.Helper()
		was := n.Load()
		for range 3 {
			r, err := http.Get("http://" + b.addr + "/bin/" + p)
			if err != nil {
				t.Fatal(err)
			}
			r.Body.Close()
			if r.StatusCode != http.StatusNotFound {
				t.Errorf("%s: %s", p, r.Status)
			}
		}
		return n.Load() - was
	}
	if k := ask("linux-nonsense"); k != 0 {
		t.Errorf("%d compiler runs for a platform that does not exist", k)
	}
	if k := ask("openbsd-riscv64"); k != 1 {
		t.Errorf("%d compiler runs for one that cannot be built", k)
	}
}

func TestTheScriptsPlatformsAreServed(t *testing.T) {
	for _, p := range Platforms {
		if !strings.HasPrefix(p, "windows-") && !scripted(p) {
			t.Errorf("%s would not be found", p)
		}
	}
	for _, f := range strings.Fields(unameSh) { // arch=...
		if a, ok := strings.CutPrefix(f, "arch="); ok && a != "386soft;" && !scripted("linux-"+strings.TrimRight(a, ";")) {
			t.Errorf("the script can ask for linux-%s, which is not served", a)
		}
	}
}

func TestSilentStrangersDoNotShutOutADownload(t *testing.T) {
	b := newBench(t, []byte("payload"))
	for range 40 {
		c, err := net.Dial("tcp", b.addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	c := http.Client{Timeout: 20 * time.Second}
	r, err := c.Get("http://" + b.addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
}

func TestRemovalTakesThePermissionBack(t *testing.T) {
	in := Installer{Home: t.TempDir()}
	grant := filepath.Join(in.Home, "remote.json")
	if err := os.WriteFile(grant, []byte(`{"on":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = in.Remove()
	if _, err := os.Stat(grant); err == nil {
		t.Error("remote work stays allowed after an uninstall")
	}
}

func TestSilentStrangersDoNotCutADownload(t *testing.T) {
	b := newBench(t, make([]byte, 48<<20))
	r, err := http.Get("http://" + b.addr + "/bin/linux-arm64")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	_, _ = io.CopyN(io.Discard, r.Body, 1<<20)
	for range 20 {
		c, err := net.Dial("tcp", b.addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		t.Error(err)
	}
}

func TestDownloadsThatStallAreBounded(t *testing.T) {
	b := newBench(t, make([]byte, 48<<20))
	served := 0
	for range maxDownloads + 4 {
		c, err := net.Dial("tcp", b.addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_, _ = io.WriteString(c, "GET /bin/linux-arm64 HTTP/1.1\r\nHost: x\r\n\r\n")
		_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
		if n, _ := c.Read(make([]byte, 16)); n > 0 { // and then it reads no more
			served++
		}
	}
	if served != maxDownloads {
		t.Errorf("%d downloads at once, want %d", served, maxDownloads)
	}
}

func TestAFinishedDownloadMakesRoom(t *testing.T) {
	b := newBench(t, []byte("payload"))
	c := http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	for i := range 3 * maxDownloads {
		var err error
		for range 20 { // the place is free a moment after the client is done
			var r *http.Response
			if r, err = c.Get("http://" + b.addr + "/bin/linux-arm64"); err == nil {
				r.Body.Close()
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("download %d: %v", i+1, err)
		}
	}
}

// soon is a download that a person starts now: it may be turned away for a moment, not for long.
func soon(t *testing.T, addr string, within time.Duration) {
	t.Helper()
	c := http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	var err error
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		var r *http.Response
		if r, err = c.Get("http://" + addr + "/bin/linux-arm64"); err == nil {
			r.Body.Close()
			return
		}
	}
	t.Errorf("no download within %v: %v", within, err)
}

func TestHalfARequestTakesNoDownloadsPlace(t *testing.T) {
	for name, send := range map[string]string{
		"one byte":         "G",
		"no end":           "GET / HTTP/1.1\r\nHost: x\r\n",
		"done, then quiet": "GET / HTTP/1.1\r\nHost: x\r\nConnection: keep-alive\r\n\r\n",
		"a body announced": "GET / HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\n",
		"a body in chunks": "POST / HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, []byte("payload"))
			for range maxDownloads {
				c, err := net.Dial("tcp", b.addr)
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				_, _ = io.WriteString(c, send)
			}
			time.Sleep(300 * time.Millisecond) // until all of them have been looked at
			soon(t, b.addr, 5*time.Second)
		})
	}
}

func TestARequestThatNeverEndsIsRefused(t *testing.T) {
	b := newBench(t, []byte("payload"))
	c, err := net.Dial("tcp", b.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = io.WriteString(c, "GET / HTTP/1.1\r\nX: "+strings.Repeat("x", maxRequest))
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
		t.Errorf("still open: %v", err)
	}
}

func TestAStalledDownloadEndsByItself(t *testing.T) {
	b := newBench(t, make([]byte, 48<<20))
	b.host.stall = 500 * time.Millisecond
	for range maxDownloads {
		c, err := net.Dial("tcp", b.addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_, _ = io.WriteString(c, "GET /bin/linux-arm64 HTTP/1.1\r\nHost: x\r\n\r\n")
		_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
		if _, err := c.Read(make([]byte, 16)); err != nil {
			t.Fatal(err)
		}
	}
	soon(t, b.addr, 30*time.Second) // all places were taken, and nobody closed one
}

func TestHalfARequestCountsAsAStranger(t *testing.T) {
	b := newBench(t, []byte("payload"))
	var first net.Conn
	for range 17 { // one more than there is room for: the oldest goes
		c, err := net.Dial("tcp", b.addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_, _ = io.WriteString(c, "G")
		if first == nil {
			first = c
		}
		time.Sleep(20 * time.Millisecond) // its byte is seen before the next one comes
	}
	_ = first.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := first.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
		t.Errorf("the oldest stays open: %v", err)
	}
}
