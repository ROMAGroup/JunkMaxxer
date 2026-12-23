// Package link is the authenticated connection between two JunkMaxxer devices: TLS 1.3 with a
// throwaway certificate, tied to a secret both ends already share (a pairing code typed by a
// person, or the key that an earlier pairing left behind).
//
// The certificate proves nothing by itself. Each end proves that it knows the secret with an HMAC
// over a value only the two ends of this very TLS connection share (the exporter of RFC 9266), so
// somebody in the middle, who necessarily holds two different connections, cannot pass one end's
// proof on to the other. The code carries 80 random bits, which leaves nothing to guess offline.
package link

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"strings"
	"sync"
	"time"
)

// Version is the protocol version. Unknown JSON fields are ignored, so a field can be added
// without raising it; raise it only when an older end would misunderstand.
const Version = 1

// Frame types.
const (
	THello   = 'h' // target to host: who I am, and my proof
	TWelcome = 'w' // host to target: the host's proof
	TRefuse  = 'r' // either way, then closed: a sentence for the person
	TState   = 's' // target to host: what is here already
	TOffer   = 'o' // host to target: the manifest
	THave    = 'a' // target to host: which chunks it still needs
	TChunk   = 'c' // host to target: index and bytes
	TNote    = 'n' // either way: a progress line, or empty to say "still here"
	TResult  = 'd' // target to host: the install, or a task, ended
	TTask    = 't' // host to target: one entry of the closed task table
	TBye     = 'b' // host to target: finished
	TOutput  = 'p' // target to host, only in internal/remote: what a command printed
)

// MaxFrame bounds what one frame makes the other end allocate.
const MaxFrame = 1 << 20

// Quiet is how long a silent peer is waited for. Both ends send a TNote more often than that.
const Quiet = 60 * time.Second

// Wrong is the refusal for a secret that did not match: trying again cannot help.
const Wrong = "the pairing code does not match"

// Refused is an error the other end sent in words.
type Refused struct{ Reason string }

func (r Refused) Error() string { return "the other device refused: " + r.Reason }

// ErrNotTrusted is returned when the other end could not prove that it knows the secret.
var ErrNotTrusted = errors.New("the device that answered does not know the pairing code; it may not be the computer you think it is, so nothing was accepted from it")

// No I, O or 1: they are misread.
var alphabet = base32.NewEncoding("ABCDEFGHJKMNPQRSTUVWXYZ234567890").WithPadding(base32.NoPadding)

// NewCode returns a pairing code of 80 random bits, in groups that are easy to read out and type.
func NewCode() (string, error) {
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	s := alphabet.EncodeToString(b)
	return s[:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:], nil
}

// CodeSecret turns a typed code into the shared secret; case, spaces and dashes do not
// matter, and the letters the code never uses are read as the digit or letter they resemble.
func CodeSecret(code string) ([]byte, error) {
	s := strings.NewReplacer("-", "", " ", "", "O", "0", "I", "L", "1", "L").Replace(strings.ToUpper(strings.TrimSpace(code)))
	if b, err := alphabet.DecodeString(s); err != nil || len(s) != 16 || len(b) != 10 {
		return nil, errors.New("that is not a pairing code: it looks like XXXX-XXXX-XXXX-XXXX, as the other computer shows it")
	}
	h := sha256.Sum256([]byte("junkmaxxer pairing code\x00" + s))
	return h[:], nil
}

// Conn is a framed connection.
type Conn struct {
	c  *tls.Conn
	r  *bufio.Reader
	mu sync.Mutex // writes
	w  *bufio.Writer
}

func wrap(c *tls.Conn) *Conn {
	return &Conn{c: c, r: bufio.NewReaderSize(c, 32<<10), w: bufio.NewWriterSize(c, 32<<10)}
}

func (c *Conn) Close() error     { return c.c.Close() }
func (c *Conn) Remote() net.Addr { return c.c.RemoteAddr() }
func (c *Conn) Local() net.Addr  { return c.c.LocalAddr() }

// Buffer writes a frame that may stay in the buffer until the next Send or Flush.
func (c *Conn) Buffer(t byte, parts ...[]byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.put(t, parts...)
}

func (c *Conn) put(t byte, parts ...[]byte) error {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	if n > MaxFrame {
		return fmt.Errorf("frame of %d bytes is too large", n)
	}
	if err := c.c.SetWriteDeadline(time.Now().Add(Quiet)); err != nil {
		return err
	}
	var h [5]byte
	h[0] = t
	binary.BigEndian.PutUint32(h[1:], uint32(n))
	if _, err := c.w.Write(h[:]); err != nil {
		return err
	}
	for _, p := range parts {
		if _, err := c.w.Write(p); err != nil {
			return err
		}
	}
	return nil
}

// Flush sends what Buffer collected.
func (c *Conn) Flush() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.w.Flush()
}

// Send writes a frame and flushes it.
func (c *Conn) Send(t byte, parts ...[]byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.put(t, parts...); err != nil {
		return err
	}
	return c.w.Flush()
}

// SendJSON sends v as a frame.
func (c *Conn) SendJSON(t byte, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.Send(t, b)
}

// Refuse tells the other end why, in words, and closes.
func (c *Conn) Refuse(reason string) {
	_ = c.Send(TRefuse, []byte(reason))
	_ = c.Close()
}

// Recv reads the next frame. A refusal comes back as a Refused error.
func (c *Conn) Recv() (byte, []byte, error) {
	if err := c.c.SetReadDeadline(time.Now().Add(Quiet)); err != nil {
		return 0, nil, err
	}
	var h [5]byte
	if _, err := io.ReadFull(c.r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > MaxFrame {
		return 0, nil, fmt.Errorf("the other end announced a frame of %d bytes", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(c.r, b); err != nil {
		return 0, nil, err
	}
	if h[0] == TRefuse {
		return h[0], nil, Refused{Clean(string(b))}
	}
	return h[0], b, nil
}

// Alive sends an empty note every few seconds until the returned function is called, so a long
// step on a slow device is not taken for a dead connection.
func (c *Conn) Alive() (stop func()) {
	done, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		t := time.NewTicker(Quiet / 6)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if c.Send(TNote) != nil {
					return
				}
			}
		}
	}()
	return func() { close(done); <-ended }
}

// Clean makes text from the other end safe to print: one line's worth of length, and no control
// characters that could move the cursor or retitle the terminal.
func Clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < ' ' || r >= 0x7f && r < 0xa0 {
			return -1
		}
		return r
	}, s)
	if len(s) > 4000 {
		s = strings.ToValidUTF8(s[:4000], "") + " ..."
	}
	return s
}

// hello is the first message each way. ID names the pairing whose key is used; it is empty when
// the secret is a code.
type hello struct {
	Proto int    `json:"proto"`
	ID    string `json:"id,omitempty"`
	MAC   []byte `json:"mac"`
}

func proof(c *tls.Conn, secret []byte, who string) ([]byte, error) {
	st := c.ConnectionState()
	if st.Version != tls.VersionTLS13 {
		return nil, errors.New("not a TLS 1.3 connection")
	}
	// The label and the empty context are the ones RFC 9266 registers for this purpose.
	bind, err := st.ExportKeyingMaterial("EXPORTER-Channel-Binding", nil, 32)
	if err != nil {
		return nil, err
	}
	m := hmac.New(sha256.New, secret)
	fmt.Fprintf(m, "junkmaxxer link %d %s\x00", Version, who)
	m.Write(bind)
	return m.Sum(nil), nil
}

// Dial connects to a host and proves both ends to each other. id is empty for a pairing code.
func Dial(addr string, timeout time.Duration, id string, secret []byte) (*Conn, error) {
	d := net.Dialer{Timeout: timeout}
	raw, err := d.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	// The certificate is a throwaway; the proofs below authenticate the connection instead.
	t := tls.Client(raw, &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true}) //nolint:gosec
	_ = t.SetDeadline(time.Now().Add(Quiet))
	if err := t.Handshake(); err != nil {
		raw.Close()
		return nil, err
	}
	c := wrap(t)
	mac, err := proof(t, secret, "target")
	if err == nil {
		err = c.SendJSON(THello, hello{Version, id, mac})
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	kind, b, err := c.Recv()
	if err != nil {
		c.Close()
		return nil, err
	}
	want, err := proof(t, secret, "host")
	var h hello
	if err != nil || kind != TWelcome || json.Unmarshal(b, &h) != nil || !hmac.Equal(h.MAC, want) {
		c.Close()
		return nil, ErrNotTrusted
	}
	return c, nil
}

// Crowd bounds how many connections of strangers are open. A new one is never turned away, or a few
// silent ones could keep the right device out: the oldest stranger goes instead.
type Crowd struct {
	mu   sync.Mutex
	max  int
	open []net.Conn
}

// NewCrowd allows for n strangers.
func NewCrowd(n int) *Crowd { return &Crowd{max: n} }

// Enter counts c as a stranger until known is called, because it proved itself or ended.
func (w *Crowd) Enter(c net.Conn) (known func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.open) >= w.max {
		w.open[0].Close()
		w.open = w.open[1:]
	}
	w.open = append(w.open, c)
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		for i := range w.open {
			if w.open[i] == c {
				w.open = append(w.open[:i:i], w.open[i+1:]...)
				return
			}
		}
	}
}

// acceptWait is how long the other end may take, all in all, to prove itself.
var acceptWait = Quiet / 2

// Accept is the host's end of Dial. secret returns the secret for a pairing ("" for the code), or
// nil if there is none. Nothing about this computer is sent before the other end is proved.
func Accept(raw net.Conn, cert tls.Certificate, secret func(id string) []byte) (*Conn, string, error) {
	late := time.AfterFunc(acceptWait, func() { raw.Close() })
	defer late.Stop()
	t := tls.Server(raw, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, SessionTicketsDisabled: true})
	_ = t.SetDeadline(time.Now().Add(Quiet / 2))
	if err := t.Handshake(); err != nil {
		raw.Close()
		return nil, "", err
	}
	c := wrap(t)
	kind, b, err := c.Recv()
	if err != nil {
		c.Close()
		return nil, "", err
	}
	var h hello
	if kind != THello || json.Unmarshal(b, &h) != nil {
		c.Close()
		return nil, "", errors.New("not a JunkMaxxer device")
	}
	if h.Proto != Version {
		c.Refuse(fmt.Sprintf("it speaks protocol %d and this device speaks %d; fetch jm from it again", Version, h.Proto))
		return nil, "", fmt.Errorf("a device with protocol %d", h.Proto)
	}
	key := secret(h.ID)
	want, err := proof(t, key, "target")
	if err != nil || len(key) == 0 || !hmac.Equal(h.MAC, want) {
		c.Refuse(Wrong)
		return nil, "", errors.New("a device tried a wrong pairing code")
	}
	mac, err := proof(t, key, "host")
	if err == nil {
		err = c.SendJSON(TWelcome, hello{Version, "", mac})
	}
	if err != nil {
		c.Close()
		return nil, "", err
	}
	return c, h.ID, nil
}

// Certificate makes a throwaway certificate.
func Certificate() (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	// Validity is not checked (a slow old device often has a wrong clock); it only has to parse.
	now := time.Now()
	t := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}
