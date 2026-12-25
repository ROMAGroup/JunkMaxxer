package deploy

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"junkmaxxer/internal/link"
	"junkmaxxer/internal/rules"
	"junkmaxxer/internal/store"
)

// DefaultPort is where a host listens.
const DefaultPort = 7717

// Device is the host's record of a device it has installed on: JM_HOME/devices/<ID>/device.json.
type Device struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Platform  string    `json:"platform"`
	CPUs      int       `json:"cpus"`
	Key       []byte    `json:"key"`
	Installed string    `json:"installed,omitempty"` // SHA-256
	Version   string    `json:"version,omitempty"`
	Setup     bool      `json:"setup"`
	Seen      time.Time `json:"seen"`
	LastError string    `json:"last_error,omitempty"`
}

func devicesDir(home string) string { return filepath.Join(home, "devices") }

// DeviceDir is the folder of one device.
func DeviceDir(home, id string) (string, error) {
	if !store.ValidName(id) {
		return "", fmt.Errorf("%q is not a device", id)
	}
	return filepath.Join(devicesDir(home), id), nil
}

// LoadDevice reads one record.
func LoadDevice(home, id string) (Device, error) {
	var d Device
	dir, err := DeviceDir(home, id)
	if err != nil {
		return d, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "device.json"))
	if err != nil {
		return d, err
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return d, err
	}
	if d.ID != id || len(d.Key) != 32 {
		return d, fmt.Errorf("the record of device %s is damaged", id)
	}
	return d, nil
}

func (d Device) save(home string) error {
	dir, err := DeviceDir(home, d.ID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return store.WriteFileAtomic(filepath.Join(dir, "device.json"), b, 0o600)
}

// Touch notes that a device was heard from. The record is read again first: a deploy may have
// changed it.
func Touch(home, id string) {
	if d, err := LoadDevice(home, id); err == nil {
		d.Seen = time.Now().UTC().Truncate(time.Second)
		_ = d.save(home)
	}
}

// Devices lists the records, the most recently seen first.
func Devices(home string) []Device {
	var out []Device
	es, _ := os.ReadDir(devicesDir(home))
	for _, e := range es {
		if d, err := LoadDevice(home, e.Name()); err == nil {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seen.After(out[j].Seen) })
	return out
}

// Host serves binaries to devices that connect.
type Host struct {
	Home     string
	Name     string
	Version  string
	Code     string
	Payloads *Payloads
	Setup    SetupArgs
	NoSetup  bool
	Log      func(format string, args ...any)
	// Done is told about every device that was served to the end.
	Done func(Device, error)

	secret []byte
	cert   tls.Certificate
	crowd  *link.Crowd
	downs  chan struct{} // one for each page or download that is open
	web    *http.Server
	webL   *handoff
	stall  time.Duration // how long a download waits for a reader that has stopped
}

// Start prepares the pairing secret, the certificate and the web page.
func (h *Host) Start() error {
	var err error
	if h.secret, err = link.CodeSecret(h.Code); err != nil {
		return err
	}
	if h.cert, err = link.Certificate(); err != nil {
		return err
	}
	h.crowd, h.downs = link.NewCrowd(16), make(chan struct{}, maxDownloads)
	h.webL = &handoff{c: make(chan net.Conn), closed: make(chan struct{})}
	h.stall = link.Quiet
	h.web = &http.Server{Handler: h.pages(), ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	h.web.SetKeepAlivesEnabled(false) // an idle connection would hold the place of a download
	go func() { _ = h.web.Serve(h.webL) }()
	return nil
}

// Stop ends the web page; the caller closes its listeners.
func (h *Host) Stop() { _ = h.web.Close() }

// Serve accepts connections until l is closed. One port carries both the page that hands out the
// first binary and the authenticated link; the first byte tells them apart.
func (h *Host) Serve(l net.Listener) {
	for {
		c, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go h.greet(c, h.crowd.Enter(c))
	}
}

func (h *Host) greet(c net.Conn, known func()) {
	_ = c.SetReadDeadline(time.Now().Add(15 * time.Second))
	p := &peeked{Conn: c, r: bufio.NewReaderSize(c, maxRequest), stall: h.stall}
	first, err := p.r.Peek(1)
	if err != nil {
		known()
		c.Close()
		return
	}
	if first[0] != 0x16 { // not a TLS handshake
		// It stays a stranger, and takes no download's place, until it has asked for something.
		asked := p.asked()
		known()
		if !asked {
			c.Close()
			return
		}
		_ = c.SetReadDeadline(time.Time{})
		// A download that runs is not cut off for a newcomer. One whose reader has stopped ends
		// by itself (see Write).
		select {
		case h.downs <- struct{}{}:
			p.closed = func() { <-h.downs }
			h.webL.give(p)
		default:
			c.Close()
		}
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	lc, id, err := link.Accept(p, h.cert, h.key)
	known()
	if err != nil {
		h.Log("%s: %v", host(c.RemoteAddr()), err)
		return
	}
	defer lc.Close()
	d, err := h.session(lc, id)
	if err != nil {
		h.Log("%s: %v", name(d, c.RemoteAddr()), err)
		var again retryable
		if errors.As(err, &again) {
			return // the device connects again by itself
		}
		lc.Refuse("the other computer ran into a problem; its screen says which")
	}
	if h.Done != nil {
		h.Done(d, err)
	}
}

// retryable marks a broken connection.
type retryable struct{ error }

func (r retryable) Unwrap() error { return r.error }

func (h *Host) key(id string) []byte {
	if id == "" {
		return h.secret
	}
	d, err := LoadDevice(h.Home, id)
	if err != nil {
		return nil
	}
	return d.Key
}

func (h *Host) session(c *link.Conn, id string) (Device, error) {
	var d Device
	kind, b, err := recvHost(c)
	if err != nil {
		return d, retryable{err}
	}
	var st State
	if kind != link.TState || json.Unmarshal(b, &st) != nil || !store.ValidName(st.Device) || st.Device != strings.ToLower(st.Device) || id != "" && id != st.Device {
		c.Refuse("this is not how a JunkMaxxer device introduces itself")
		return d, errors.New("a device introduced itself wrongly")
	}
	d, err = LoadDevice(h.Home, st.Device)
	if err != nil {
		d = Device{ID: st.Device}
	}
	if err != nil || id == "" {
		// A code proves a person's consent, not which device this is: a key that was given out
		// earlier is never repeated to whoever names the device it belongs to.
		d.Key = make([]byte, 32)
		if _, err := rand.Read(d.Key); err != nil {
			return d, err
		}
	}
	d.Name, d.Platform, d.CPUs = oneLine(st.Name), oneLine(st.Platform), st.CPUs
	d.Seen, d.LastError = time.Now().UTC().Truncate(time.Second), ""
	fail := func(err error) (Device, error) {
		d.LastError = oneLine(err.Error())
		_ = d.save(h.Home)
		return d, err
	}
	h.Log("%s connected: %s, %d logical CPUs", d.Name, d.Platform, d.CPUs)

	stop := c.Alive() // a first build may take a minute; the device waits
	pl, err := h.Payloads.Get(st.Platform)
	stop()
	if err != nil {
		c.Refuse("there is no JunkMaxxer for " + d.Platform + " on the other computer")
		return fail(err)
	}
	if err := d.save(h.Home); err != nil { // before the key goes out, or it would be lost
		c.Refuse("the other computer could not save this pairing")
		return d, err
	}
	if err := c.SendJSON(link.TOffer, Offer{Host: h.Name, Key: d.Key, Manifest: pl.Manifest,
		AskRAM: !h.NoSetup && !st.NoSetup && !st.Policy && h.Setup.RAMGB <= 0 && st.RAMGB <= 0}); err != nil {
		return d, retryable{err}
	}
	kind, b, err = recvHost(c)
	if err != nil {
		return d, retryable{err}
	}
	var have Have
	if kind == link.TResult {
		return fail(resultErr(b))
	}
	if kind != link.THave || json.Unmarshal(b, &have) != nil {
		return fail(errors.New("the device answered out of order"))
	}
	if !have.Installed {
		if err := h.send(c, d.Name, pl, have.Missing); err != nil {
			return d, retryable{err}
		}
	}
	kind, b, err = recvHost(c)
	if err != nil {
		return d, retryable{err}
	}
	var res Result
	if kind != link.TResult || json.Unmarshal(b, &res) != nil {
		return fail(errors.New("the device answered out of order"))
	}
	if !res.OK {
		return fail(resultErr(b))
	}
	d.Installed, d.Version = pl.Manifest.SHA256, pl.Manifest.Version
	switch {
	case res.Changed:
		h.Log("%s: installed and checked", d.Name)
	default:
		h.Log("%s: already had exactly this version", d.Name)
	}
	if err := d.save(h.Home); err != nil {
		return d, err
	}

	setup := h.Setup
	if setup.RAMGB <= 0 {
		setup.RAMGB = max(st.RAMGB, res.RAMGB)
	}
	d.Setup = d.Setup || st.Policy
	var setupErr error
	switch {
	case st.Policy: // set up before: the service it may have should run the new build
		r, err := h.task(c, Task{Name: "service"})
		if err != nil {
			return d, retryable{err}
		}
		if !r.OK {
			setupErr = fmt.Errorf("installed, but its background service still runs the old version: %s", gist(r.Text))
			d.LastError = oneLine(setupErr.Error())
		}
	case h.NoSetup || st.NoSetup:
	case setup.RAMGB <= 0:
		h.Log("%s: not set up yet, because nobody said how much RAM it has. On that device: jm setup -ram-gb N -apply", d.Name)
	default:
		h.Log("%s: measuring it and starting the background service (a slow device takes a few minutes) ...", d.Name)
		r, err := h.task(c, Task{Name: "setup", Setup: setup})
		if err != nil {
			return d, retryable{err}
		}
		if err := keep(h.Home, d, "setup.txt", r.Text); err != nil {
			return d, err
		}
		if d.Setup = r.OK; !r.OK { // the report below still says something about the device
			setupErr = fmt.Errorf("installed, but its setup failed: %s", gist(r.Text))
			d.LastError = oneLine(setupErr.Error())
		}
	}
	if r, err := h.task(c, Task{Name: "report"}); err != nil {
		return d, retryable{err}
	} else if r.OK {
		if err := keep(h.Home, d, "report.txt", r.Text); err != nil {
			return d, err
		}
	}
	if err := d.save(h.Home); err != nil {
		return d, err
	}
	_ = c.Send(link.TBye)
	return d, setupErr
}

func keep(home string, d Device, file, text string) error {
	dir, err := DeviceDir(home, d.ID)
	if err != nil {
		return err
	}
	return store.WriteFileAtomic(filepath.Join(dir, file), []byte(clean(text)+"\n"), 0o600)
}

func (h *Host) task(c *link.Conn, t Task) (Result, error) {
	var r Result
	if err := c.SendJSON(link.TTask, t); err != nil {
		return r, err
	}
	kind, b, err := recvHost(c)
	if err == nil && (kind != link.TResult || json.Unmarshal(b, &r) != nil) {
		err = errors.New("the device answered out of order")
	}
	return r, err
}

// send streams the chunks without waiting for answers: the device already said what it needs.
func (h *Host) send(c *link.Conn, name string, pl Payload, missing []int64) error {
	f, err := os.Open(pl.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	m := pl.Manifest
	if int64(len(missing)) > rules.Chunks(m.Size, m.Chunk) {
		return errors.New("the device asked for more chunks than there are")
	}
	start, sent, buf := time.Now(), int64(0), make([]byte, m.Chunk)
	for _, i := range missing {
		n := rules.ChunkLen(m.Size, m.Chunk, i)
		if i < 0 || n == 0 {
			return fmt.Errorf("the device asked for chunk %d, which does not exist", i)
		}
		if _, err := f.ReadAt(buf[:n], i*m.Chunk); err != nil && err != io.EOF {
			return err
		}
		var idx [4]byte
		binary.BigEndian.PutUint32(idx[:], uint32(i))
		if err := c.Buffer(link.TChunk, idx[:], buf[:n]); err != nil {
			return err
		}
		sent += n
	}
	if err := c.Flush(); err != nil {
		return err
	}
	if sent > 0 {
		h.Log("%s: sent %.1f MB in %.1f s", name, float64(sent)/(1<<20), time.Since(start).Seconds())
	}
	return nil
}

func recvHost(c *link.Conn) (byte, []byte, error) {
	for {
		kind, b, err := c.Recv()
		if err != nil || kind != link.TNote {
			return kind, b, err
		}
	}
}

func resultErr(b []byte) error {
	var r Result
	_ = json.Unmarshal(b, &r)
	return errors.New(link.Clean(r.Text))
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' && r != '\n' && r != '\t' || r >= 0x7f && r < 0xa0 {
			return -1
		}
		return r
	}, s)
}

// gist is the reason in what a jm that failed printed: its last "jm: ..." line, else the end.
func gist(s string) string {
	if i := strings.LastIndex("\n"+s, "\njm: "); i >= 0 {
		return oneLine(s[i+len("jm: "):])
	}
	return oneLine(tail(s, 400))
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(link.Clean(s)), " ")
	if len(s) > 400 {
		s = strings.ToValidUTF8(s[:400], "")
	}
	return s
}

func host(a net.Addr) string {
	h, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return a.String()
	}
	return h
}

func name(d Device, a net.Addr) string {
	if d.Name != "" {
		return d.Name
	}
	return host(a)
}

// peeked is a connection whose first byte has been looked at.
type peeked struct {
	net.Conn
	r      *bufio.Reader
	closed func() // set for a download: told once when it ends
	once   sync.Once
	stall  time.Duration
}

// maxRequest is room for the few header lines that a browser, curl or PowerShell sends.
const maxRequest = 16 << 10

// asked waits until a whole request has arrived and leaves it unread. A longer one is refused.
func (p *peeked) asked() bool {
	for n := 1; ; {
		if _, err := p.r.Peek(n); err != nil {
			return false
		}
		b, _ := p.r.Peek(p.r.Buffered())
		if bytes.Contains(b, []byte("\r\n\r\n")) || bytes.Contains(b, []byte("\n\n")) {
			return true
		}
		n = len(b) + 1
	}
}

// maxDownloads is how many pages and downloads may be open at once.
const maxDownloads = 16

// Write gives up on a reader that has stopped reading.
func (p *peeked) Write(b []byte) (int, error) {
	if p.closed != nil {
		_ = p.Conn.SetWriteDeadline(time.Now().Add(p.stall))
	}
	return p.Conn.Write(b)
}

func (p *peeked) Close() error {
	if p.closed != nil {
		p.once.Do(p.closed)
	}
	return p.Conn.Close()
}

func (p *peeked) Read(b []byte) (int, error) { return p.r.Read(b) }

// handoff is a listener fed by greet.
type handoff struct {
	c      chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (h *handoff) give(c net.Conn) {
	select {
	case h.c <- c:
	case <-h.closed:
		c.Close()
	}
}
func (h *handoff) Accept() (net.Conn, error) {
	select {
	case c := <-h.c:
		return c, nil
	case <-h.closed:
		return nil, net.ErrClosed
	}
}
func (h *handoff) Close() error   { h.once.Do(func() { close(h.closed) }); return nil }
func (h *handoff) Addr() net.Addr { return &net.TCPAddr{} }

// Listen keeps one listener on every address that find returns, as cables are plugged in and out,
// until stop is closed. changed is told about each address that came or went.
func (h *Host) Listen(find func() []Reachable, port int, every time.Duration, stop <-chan struct{}, changed func(r Reachable, up bool, err error)) {
	open, failed := map[string]net.Listener{}, map[string]bool{}
	defer func() {
		for _, l := range open {
			l.Close()
		}
	}()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		now := map[string]bool{}
		for _, r := range find() {
			k := r.IP.String()
			now[k] = true
			if open[k] != nil {
				continue
			}
			l, err := net.Listen("tcp4", net.JoinHostPort(k, fmt.Sprint(port)))
			if err != nil {
				if !failed[k] { // a new address is often unusable for its first second or two
					failed[k] = true
					changed(r, false, err)
				}
				continue
			}
			delete(failed, k)
			open[k] = l
			go h.Serve(l)
			changed(r, true, nil)
		}
		for k, l := range open {
			if !now[k] {
				l.Close()
				delete(open, k)
				changed(Reachable{IP: net.ParseIP(k)}, false, nil)
			}
		}
		for k := range failed {
			if !now[k] {
				delete(failed, k)
			}
		}
		select {
		case <-stop:
			return
		case <-t.C:
		}
	}
}

// Reachable is one address a device can use.
type Reachable struct {
	IP     net.IP
	Iface  string
	Direct bool // link-local: a cable straight into the other computer
}

// Addresses picks the addresses to listen on from the ones this computer has right now. Without
// lan, only link-local ones: two computers joined by a cable give themselves such addresses, and
// nobody else can reach them. Public addresses are never used.
func Addresses(ifaces []net.Interface, addrs func(net.Interface) ([]net.Addr, error), lan bool) []Reachable {
	var out []Reachable
	for _, i := range ifaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagRunning == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		as, err := addrs(i)
		if err != nil {
			continue
		}
		for _, a := range as {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil {
				continue
			}
			if n.IP.IsLinkLocalUnicast() || lan && n.IP.IsPrivate() {
				out = append(out, Reachable{n.IP.To4(), i.Name, n.IP.IsLinkLocalUnicast()})
			}
		}
	}
	return out
}
