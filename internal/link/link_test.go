package link

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func listen(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

type accepted struct {
	c   *Conn
	id  string
	err error
}

func serve(t *testing.T, l net.Listener, secret func(string) []byte) chan accepted {
	t.Helper()
	cert, err := Certificate()
	if err != nil {
		t.Fatal(err)
	}
	out := make(chan accepted, 8)
	go func() {
		for {
			raw, err := l.Accept()
			if err != nil {
				return
			}
			c, id, err := Accept(raw, cert, secret)
			if c != nil {
				t.Cleanup(func() { c.Close() })
			}
			out <- accepted{c, id, err}
		}
	}()
	return out
}

func TestCodeSurvivesHowPeopleTypeIt(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		code, err := NewCode()
		if err != nil || seen[code] {
			t.Fatalf("code %q repeated or failed: %v", code, err)
		}
		seen[code] = true
		want, err := CodeSecret(code)
		if err != nil {
			t.Fatal(err)
		}
		if strings.ContainsAny(code, "IO1") {
			t.Fatalf("%s has a letter that is misread", code)
		}
		typed := strings.NewReplacer("0", "o", "L", "1", "-", " ").Replace(strings.ToLower(code))
		if got, err := CodeSecret(" " + typed + "\n"); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%q typed as %q: %v", code, typed, err)
		}
	}
	for _, bad := range []string{"", "ABCD", "ABCD-EFGH-JKMN-PQR", "ABCD-EFGH-JKMN-PQRS-T", "ABCD-EFGH-JKMN-PQR!"} {
		if _, err := CodeSecret(bad); err == nil {
			t.Errorf("%q was taken for a code", bad)
		}
	}
}

func TestBothEndsProveTheSecret(t *testing.T) {
	l := listen(t)
	good := bytes.Repeat([]byte{7}, 32)
	got := serve(t, l, func(id string) []byte {
		if id == "dev" {
			return good
		}
		return nil
	})
	c, err := Dial(l.Addr().String(), time.Second, "dev", good)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	h := <-got
	if h.err != nil || h.id != "dev" {
		t.Fatalf("%+v", h)
	}
	big := bytes.Repeat([]byte("x"), MaxFrame-4)
	go func() { _ = c.Send(TChunk, []byte("abcd"), big) }()
	if k, b, err := h.c.Recv(); err != nil || k != TChunk || len(b) != MaxFrame {
		t.Fatalf("%c %d %v", k, len(b), err)
	}
	if err := c.Send(TChunk, make([]byte, MaxFrame+1)); err == nil {
		t.Error("an oversized frame was sent")
	}

	for _, bad := range []struct {
		id     string
		secret []byte
	}{{"dev", bytes.Repeat([]byte{8}, 32)}, {"nobody", good}, {"nobody", nil}, {"", good}} {
		_, err := Dial(l.Addr().String(), time.Second, bad.id, bad.secret)
		var r Refused
		if !errors.As(err, &r) || r.Reason != Wrong {
			t.Errorf("%q: %v", bad.id, err)
		}
		if h := <-got; h.err == nil || h.c != nil {
			t.Errorf("%q was let in", bad.id)
		}
	}
}

func rawClient(t *testing.T, addr string) *Conn {
	t.Helper()
	c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return wrap(c)
}

// Somebody between the two ends can terminate TLS on both sides and pass every frame on
// unchanged. The proofs are bound to the connection, so neither end accepts.
func TestAManInTheMiddleIsRefused(t *testing.T) {
	secret := bytes.Repeat([]byte{7}, 32)
	host := listen(t)
	got := serve(t, host, func(string) []byte { return secret })
	middle := listen(t)
	cert, err := Certificate()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		raw, err := middle.Accept()
		if err != nil {
			return
		}
		victim := wrap(tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{cert}}))
		real, err := tls.Dial("tcp", host.Addr().String(), &tls.Config{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		up := wrap(real)
		defer up.Close()
		defer victim.Close()
		k, b, _ := victim.Recv()
		_ = up.Send(k, b)
		k, b, err = up.Recv()
		if err != nil {
			// The host said no; try to bluff with the victim's own proof.
			k = TWelcome
			b = []byte(`{"proto":1,"mac":"AAAA"}`)
		}
		_ = victim.Send(k, b)
	}()
	if _, err := Dial(middle.Addr().String(), time.Second, "", secret); !errors.Is(err, ErrNotTrusted) {
		t.Errorf("the device trusted the middle: %v", err)
	}
	if h := <-got; h.err == nil {
		t.Error("the host trusted the middle")
	}
}

// The proof of one end must not work as the proof of the other.
func TestAReflectedProofIsRefused(t *testing.T) {
	l := listen(t)
	cert, err := Certificate()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		raw, err := l.Accept()
		if err != nil {
			return
		}
		c := wrap(tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{cert}}))
		_, b, _ := c.Recv()
		_ = c.Send(TWelcome, b)
		_, _, _ = c.Recv()
		c.Close()
	}()
	if _, err := Dial(l.Addr().String(), time.Second, "", []byte("secret")); !errors.Is(err, ErrNotTrusted) {
		t.Fatal(err)
	}
}

func TestStrangersAndHugeFrames(t *testing.T) {
	l := listen(t)
	got := serve(t, l, func(string) []byte { return []byte("k") })
	c := rawClient(t, l.Addr().String())
	var h [5]byte
	h[0] = THello
	binary.BigEndian.PutUint32(h[1:], MaxFrame+1)
	if _, err := c.c.Write(h[:]); err != nil {
		t.Fatal(err)
	}
	if a := <-got; a.err == nil || !strings.Contains(a.err.Error(), "announced") {
		t.Errorf("huge frame: %v", a.err)
	}
	c = rawClient(t, l.Addr().String())
	_ = c.Send(TState, []byte("{}"))
	if a := <-got; a.err == nil {
		t.Error("a stranger got in")
	}
	c = rawClient(t, l.Addr().String())
	_ = c.SendJSON(THello, hello{Proto: 99})
	if a := <-got; a.err == nil {
		t.Error("protocol 99 got in")
	}
	if _, _, err := c.Recv(); err == nil || !strings.Contains(err.Error(), "protocol 1") {
		t.Errorf("the refusal does not explain itself: %v", err)
	}
	// TLS 1.2 has weaker exporter guarantees and is not offered.
	if _, err := tls.Dial("tcp", l.Addr().String(), &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12}); err == nil {
		t.Error("TLS 1.2 was accepted")
	}
}

func TestCleanKeepsTheTerminalSafe(t *testing.T) {
	if got := Clean("a\x1b]0;evil\x07b\u009bc\nd"); got != "a]0;evilbc\nd" {
		t.Errorf("%q", got)
	}
	if got := Clean(strings.Repeat("é", 5000)); len(got) > 4010 {
		t.Error(len(got))
	}
}

func TestAStrangerWhoTricklesIsCutOff(t *testing.T) {
	was := acceptWait
	acceptWait = 200 * time.Millisecond
	defer func() { acceptWait = was }()
	cert, err := Certificate()
	if err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	defer a.Close()
	start := time.Now()
	if _, _, err := Accept(b, cert, func(string) []byte { return nil }); err == nil || time.Since(start) > 10*time.Second {
		t.Errorf("%v after %s", err, time.Since(start))
	}
}

func TestACrowdSendsTheOldestAway(t *testing.T) {
	w := NewCrowd(2)
	var near, far []net.Conn
	var known []func()
	add := func() {
		a, b := net.Pipe()
		near, far = append(near, a), append(far, b)
		known = append(known, w.Enter(a))
	}
	gone := func(i int) bool {
		_ = far[i].SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		_, err := far[i].Read(make([]byte, 1))
		return errors.Is(err, io.EOF)
	}
	add()
	add()
	known[0]() // proved itself: no stranger any more
	add()
	add()
	if gone(0) || !gone(1) || gone(2) || gone(3) {
		t.Errorf("gone: %v %v %v %v; want only the second", gone(0), gone(1), gone(2), gone(3))
	}
}
