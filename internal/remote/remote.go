// Package remote lets the computer that installed JunkMaxxer on a device work there: run commands,
// read, write and edit files, and update JunkMaxxer itself.
//
// The device never listens. Its background service calls the computer it is paired with, over the
// authenticated link of internal/link, and only while somebody at the device has allowed it. The
// computer listens only while a "jm remote" command is running there, so between commands neither
// end has an open port.
//
// An allowed computer can do what the device's signed-in user can do, no more (no administrator
// rights) and no less. What it does is written to a log on the device, and every file it changes
// is kept as it was, so a change can be undone.
package remote

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"junkmaxxer/internal/control"
	"junkmaxxer/internal/deploy"
	"junkmaxxer/internal/link"
	"junkmaxxer/internal/rules"
	"junkmaxxer/internal/store"
)

// Port is where the computer listens while it has something to do. It is not deploy's, so both can
// be used at once.
const Port = deploy.DefaultPort + 1

// Limits.
const (
	MaxFile    = 256 << 20 // a file sent either way
	MaxScript  = 512 << 10 // it travels inside one request
	maxEntries = 2000      // names in one listing
	chunk      = 64 << 10
	logCap     = 4 << 20
	keepUndo   = 200       // changes that can be undone
	keepBytes  = 512 << 20 // and what their old files may take together
)

// Things a computer can ask for.
const (
	DoPing = "ping"
	DoRun  = "run"
	DoGet  = "get"
	DoPut  = "put"
	DoStat = "stat" // the hash of a file, or that there is none
	DoList = "ls"
	DoUndo = "undo"
	DoLog  = "log"
	DoJoin = "join" // fetch the computer's version of JunkMaxxer
)

// Hello is what the device says first.
type Hello struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	OS      string `json:"os"`
	Home    string `json:"home"` // relative paths start here
}

// Op is one request.
type Op struct {
	Do string `json:"do"`
	// Hosts are the computer's own addresses now, so that the device finds it after they change.
	Hosts []string `json:"hosts,omitempty"`

	Argv       []string `json:"argv,omitempty"`
	Dir        string   `json:"dir,omitempty"`
	TimeoutSec int64    `json:"timeout_sec,omitempty"`
	Script     []byte   `json:"script,omitempty"` // written to a temporary file; {} in Argv becomes its path
	ScriptName string   `json:"script_name,omitempty"`

	Path string `json:"path,omitempty"`
	Size int64  `json:"size,omitempty"`
	Sum  string `json:"sum,omitempty"`  // SHA-256 of the new content
	Seen string `json:"seen,omitempty"` // SHA-256 of what is being replaced; "" for a new file

	ID   string `json:"id,omitempty"` // of the change to undo; "" for the latest
	N    int    `json:"n,omitempty"`
	Addr string `json:"addr,omitempty"`
}

// Reply ends a request.
type Reply struct {
	OK      bool    `json:"ok"`
	Error   string  `json:"error,omitempty"`
	Exit    int     `json:"exit,omitempty"`
	Seconds float64 `json:"seconds,omitempty"`
	Path    string  `json:"path,omitempty"`
	Size    int64   `json:"size,omitempty"`
	Sum     string  `json:"sum,omitempty"`
	ID      string  `json:"id,omitempty"`
	Entries []Entry `json:"entries,omitempty"`
	More    bool    `json:"more,omitempty"` // the list was cut
	Log     []Event `json:"log,omitempty"`
}

// Entry is one name in a folder.
type Entry struct {
	Name string    `json:"name"`
	Dir  bool      `json:"dir,omitempty"`
	Size int64     `json:"size,omitempty"`
	Time time.Time `json:"time"`
}

// Event is one line of the device's log.
type Event struct {
	Time   time.Time `json:"time"`
	Do     string    `json:"do"`
	What   string    `json:"what,omitempty"`
	Result string    `json:"result"`
}

// Grant is the permission, kept on the device in JM_HOME/remote.json.
type Grant struct {
	On    bool      `json:"on"`
	Pair  string    `json:"pair"` // which pairing it was given to
	Since time.Time `json:"since"`
}

// GrantPath is the file that holds the permission.
func GrantPath(home string) string { return filepath.Join(home, "remote.json") }

func dir(home string) string { return filepath.Join(home, "remote") }

func pairOf(key []byte) string {
	h := hmac.New(sha256.New, key)
	h.Write([]byte("junkmaxxer remote grant"))
	return hex.EncodeToString(h.Sum(nil)[:8])
}

func loadGrant(home string) Grant {
	var g Grant
	if b, err := os.ReadFile(GrantPath(home)); err != nil || json.Unmarshal(b, &g) != nil {
		return Grant{} // unreadable is not a permission
	}
	return g
}

// ErrUnpaired means that there is no computer to allow.
var ErrUnpaired = errors.New("this device is not paired with a computer yet; on the computer run `jm deploy -lan`, and here `jm join ADDRESS CODE -allow-remote`")

// Allow gives the paired computer the permission.
func Allow(home string) (deploy.Link, error) {
	l := deploy.LoadLink(home)
	if l.Device == "" {
		return l, ErrUnpaired
	}
	b, err := json.Marshal(Grant{On: true, Pair: pairOf(l.Key), Since: time.Now().UTC().Truncate(time.Second)})
	if err != nil {
		return l, err
	}
	return l, store.WriteFileAtomic(GrantPath(home), append(b, '\n'), 0o600)
}

// Revoke takes it back; a command that is running is stopped within seconds.
func Revoke(home string) error {
	// The service reads this file all the time, so a delete can meet it open. Saying "off" in it
	// comes first: that must not be lost if the delete never gets through.
	if _, err := os.Stat(GrantPath(home)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	werr := store.WriteFileAtomic(GrantPath(home), []byte("{}\n"), 0o600)
	err := store.Patiently(func() error { return os.Remove(GrantPath(home)) })
	if err == nil || errors.Is(err, os.ErrNotExist) || werr == nil {
		return nil
	}
	return fmt.Errorf("the permission could NOT be taken back; use jm off, or delete %s: %w", GrantPath(home), err)
}

// Allowed reads the switches as they are at this moment. why says what is missing.
func Allowed(home string) (l deploy.Link, ok bool, why string) {
	c, err := control.Load(home)
	l, g := deploy.LoadLink(home), loadGrant(home)
	same := l.Device != "" && hmac.Equal([]byte(g.Pair), []byte(pairOf(l.Key)))
	switch {
	case !g.On:
		why = "nobody has allowed it on this device (jm remote allow)"
	case !same:
		why = "it was allowed for another pairing (jm remote allow, to allow this one)"
	case err != nil || !c.Enabled:
		why = "JunkMaxxer is switched off here (jm on)"
	}
	return l, rules.RemoteMay(err == nil && c.Enabled, g.On, same), why
}

func record(home string, e Event) {
	e.Time = time.Now().UTC().Truncate(time.Second)
	// Both can hold what the other end sent. A line that is too long would hide those after it.
	e.What, e.Result = clip(e.What, 8000), clip(e.Result, 2000)
	b, err := json.Marshal(e)
	if err != nil || os.MkdirAll(dir(home), 0o700) != nil {
		return
	}
	p := filepath.Join(dir(home), "log.jsonl")
	if st, err := os.Stat(p); err == nil && st.Size() > logCap {
		_ = os.Rename(p, p+".1")
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(b, '\n'))
	f.Close()
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + " ..."
}

// Log returns the last n lines of what was done here, oldest first.
func Log(home string, n int) []Event {
	f, err := os.Open(filepath.Join(dir(home), "log.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			if out = append(out, e); len(out) > 2*max(n, 1) {
				out = append(out[:0], out[len(out)-n:]...)
			}
		}
	}
	return out[max(0, len(out)-n):]
}

// sendBytes streams r in chunks and returns what was sent.
func sendBytes(c *link.Conn, r io.Reader) (n int64, sum string, err error) {
	h, buf := sha256.New(), make([]byte, chunk)
	for {
		k, rerr := io.ReadFull(r, buf)
		if k > 0 {
			h.Write(buf[:k])
			n += int64(k)
			if err := c.Buffer(link.TChunk, buf[:k]); err != nil {
				return n, "", err
			}
		}
		if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
			return n, hex.EncodeToString(h.Sum(nil)), c.Flush()
		}
		if rerr != nil {
			return n, "", rerr
		}
	}
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// Edit replaces old by new in a text file's content. Without all, old must be there exactly once.
// Line ends are matched as the file has them, whichever kind the caller typed.
func Edit(text, from, to []byte, all bool) ([]byte, error) {
	if len(from) == 0 {
		return nil, errors.New("the text to replace is empty")
	}
	if bytes.HasPrefix(text, []byte{0xff, 0xfe}) || bytes.HasPrefix(text, []byte{0xfe, 0xff}) || bytes.IndexByte(text, 0) >= 0 {
		return nil, errors.New("this is not a UTF-8 text file; fetch it, change it, and put it back instead")
	}
	lf := func(b []byte) []byte { return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")) }
	crlf := func(b []byte) []byte { return bytes.ReplaceAll(lf(b), []byte("\n"), []byte("\r\n")) }
	switch n, c := bytes.Count(text, []byte("\n")), bytes.Count(text, []byte("\r\n")); {
	case n > 0 && c == n:
		from, to = crlf(from), crlf(to)
	case c == 0:
		from, to = lf(from), lf(to)
	}
	n := bytes.Count(text, from)
	switch {
	case n == 0:
		return nil, errors.New("the text to replace is not in the file")
	case n > 1 && !all:
		return nil, fmt.Errorf("the text to replace is there %d times; give more of its surroundings, or -all", n)
	}
	return bytes.ReplaceAll(text, from, to), nil
}

// overlay is the range that private networks laid over the internet (Tailscale and others) give
// their members. With such a network on both, the two need not be in the same place.
var overlay = net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

// near reports whether an address can be the paired computer: a private or a cable's own address,
// one of an overlay network, or this computer itself. A public address is never called.
func near(ip net.IP) bool {
	return ip.To4() != nil && (ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLoopback() || overlay.Contains(ip))
}

// Addresses are the ones this computer listens on for a device. Unlike a deploy, which hands its
// first file to anybody who asks, this includes overlay networks: nothing is said here before the
// other end has proved itself.
func Addresses(ifaces []net.Interface, addrs func(net.Interface) ([]net.Addr, error)) []deploy.Reachable {
	var out []deploy.Reachable // overlay first: the device remembers only a few
	for _, i := range ifaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		as, err := addrs(i)
		if err != nil {
			continue
		}
		for _, a := range as {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && overlay.Contains(n.IP) {
				out = append(out, deploy.Reachable{IP: n.IP.To4(), Iface: i.Name})
			}
		}
	}
	return append(out, deploy.Addresses(ifaces, addrs, true)...)
}

// Elevated reports whether this process has administrator rights. Remote work is refused then: the
// permission is for what the user can do, and a service started from an administrator's terminal
// would silently turn it into more. Where the answer cannot be had, it says yes.
func Elevated() bool {
	if uid := os.Geteuid(); uid >= 0 {
		return uid == 0
	}
	// The system's own: a Unix-like whoami that comes first on PATH does not know the question.
	tool := filepath.Join(os.Getenv("SystemRoot"), "System32", "whoami.exe")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, tool, "/groups").Output()
	return err != nil || !strings.Contains(string(out), "S-1-16-") || elevatedGroups(string(out))
}

// The high and the system integrity level, by their numbers: the names are translated.
func elevatedGroups(s string) bool {
	return strings.Contains(s, "S-1-16-12288") || strings.Contains(s, "S-1-16-16384")
}

// ErrElevated says what to do instead.
var ErrElevated = errors.New("this terminal has administrator rights, or it cannot be told whether it has, and remote work must not get them; close it, open a normal one and repeat the command")
