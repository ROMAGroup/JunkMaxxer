package deploy

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"junkmaxxer/internal/link"
	"junkmaxxer/internal/rules"
	"junkmaxxer/internal/store"
)

// State is what a device tells the host about itself, after both have proved who they are.
type State struct {
	Device    string  `json:"device"` // random, made on the first join
	Name      string  `json:"name"`
	Platform  string  `json:"platform"`
	CPUs      int     `json:"cpus"`
	Installed string  `json:"installed,omitempty"` // SHA-256 of the binary in use
	Policy    bool    `json:"policy"`              // already set up
	RAMGB     float64 `json:"ram_gb,omitempty"`    // as typed by the person at the device
	NoSetup   bool    `json:"no_setup,omitempty"`  // that person does not want it set up now
}

// Offer is the host's answer: what to install, and the key that replaces the code from now on.
type Offer struct {
	Host     string   `json:"host"`
	Key      []byte   `json:"key"`
	Manifest Manifest `json:"manifest"`
	AskRAM   bool     `json:"ask_ram,omitempty"` // the setup needs it and nobody has said it yet
}

// Have says which chunks are still needed.
type Have struct {
	Installed bool    `json:"installed,omitempty"`
	Missing   []int64 `json:"missing,omitempty"`
}

// Task asks the device to do one of the things in its own table. A host cannot send a command.
type Task struct {
	Name  string    `json:"name"`
	Setup SetupArgs `json:"setup"`
}

// SetupArgs are the choices for "jm setup" on the device.
type SetupArgs struct {
	RAMGB     float64 `json:"ram_gb,omitempty"`
	ScratchGB int64   `json:"scratch_gb,omitempty"`
	Pressure  bool    `json:"pressure,omitempty"` // also measure how much RAM is usable
	NoService bool    `json:"no_service,omitempty"`
}

// Args is the command line. Every value is a number or a switch, so nothing can be smuggled in.
func (a SetupArgs) Args() []string {
	out := []string{"setup", fmt.Sprintf("-ram-gb=%g", a.RAMGB)}
	if a.ScratchGB > 0 {
		out = append(out, fmt.Sprintf("-scratch-gb=%d", a.ScratchGB))
	}
	if !a.Pressure {
		out = append(out, "-no-pressure")
	}
	if a.NoService {
		out = append(out, "-no-service")
	}
	return append(out, "-apply")
}

// Result ends the install and every task.
type Result struct {
	OK      bool    `json:"ok"`
	Changed bool    `json:"changed,omitempty"`
	RAMGB   float64 `json:"ram_gb,omitempty"` // the answer to Offer.AskRAM
	Text    string  `json:"text,omitempty"`
}

// Link is what a device remembers of its host.
type Link struct {
	Device string `json:"device"`
	// Platform is kept because an old processor needs a build that the binary itself cannot name.
	Platform string `json:"platform,omitempty"`
	Addr     string `json:"addr,omitempty"`
	Host     string `json:"host,omitempty"`
	Key      []byte `json:"key,omitempty"`
}

func linkPath(home string) string { return filepath.Join(home, "link.json") }

// LoadLink reads it; a missing or damaged file is an unpaired device.
func LoadLink(home string) Link {
	var l Link
	if b, err := os.ReadFile(linkPath(home)); err == nil {
		_ = json.Unmarshal(b, &l)
	}
	if !store.ValidName(l.Device) || len(l.Key) != 32 {
		return Link{}
	}
	return l
}

func (l Link) save(home string) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	return store.WriteFileAtomic(linkPath(home), b, 0o600)
}

// Target is the receiving device.
type Target struct {
	In       *Installer
	Addr     string
	Code     string // "" to use the key of an earlier join
	Platform string
	Name     string
	CPUs     int
	RAMGB    float64
	Policy   bool
	NoSetup  bool
	AskRAM   func() float64 // asks the person here, when the host needs it for the setup; 0 is "not now"
	Self     string
	// Task runs one task and returns what it printed.
	Task func(Task) (string, error)
	Log  func(format string, args ...any)
	// Sleep waits between tries, and Limit tries in a row that bring nothing end it.
	Sleep func(time.Duration)
	Limit int64

	link  Link
	tasks map[string]Result // done in this run, so a broken cable does not run them twice
	sawIt bool              // this run installed, or found it installed
	asked bool              // the person here has answered AskRAM
	fresh bool              // this run changed the binary
}

// fatal is an error that connecting again cannot cure.
type fatal struct{ error }

func (f fatal) Unwrap() error { return f.error }

// Join connects, receives, installs, and does the host's tasks, for as long as that takes and
// across as many broken connections as it takes, but gives up when nothing gets through.
func (t *Target) Join() error {
	unlock, err := t.In.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	if did, err := t.In.Recover(); err != nil {
		return err
	} else if did {
		t.Log("an earlier install was interrupted; the version from before it is back in place")
	}
	t.link = LoadLink(t.In.Home)
	var id string
	secret := t.link.Key
	if t.Code != "" {
		if secret, err = link.CodeSecret(t.Code); err != nil {
			return err
		}
	} else if id = t.link.Device; id == "" {
		return errors.New("this device has not been paired yet, so it needs the code that the other computer shows: jm join ADDRESS CODE")
	}
	if t.link.Device == "" {
		if t.link.Device, err = store.NewRunID(); err != nil {
			return err
		}
	}
	t.tasks = map[string]Result{}
	t.sawIt, t.fresh, t.asked = false, false, false
	fails := int64(0)
	for {
		progressed, err := t.session(id, secret)
		if err == nil {
			return nil
		}
		var f fatal
		var refused link.Refused
		if id != "" && errors.As(err, &refused) && refused.Reason == link.Wrong {
			return errors.New("the other computer no longer knows this device; pair again with the code that \"jm deploy\" shows: jm join ADDRESS CODE")
		}
		if errors.As(err, &f) || errors.As(err, &refused) || errors.Is(err, link.ErrNotTrusted) {
			return err
		}
		if fails = rules.Retry(fails, progressed, t.Limit); fails >= t.Limit {
			if t.sawIt {
				t.Log("JunkMaxxer is installed; only the last steps did not reach the other computer")
			}
			return fmt.Errorf("no connection to %s after %d tries: %w\n%s", t.Addr, t.Limit, err, noConnection)
		}
		t.Log("connection lost or not there yet (%v); trying again, what has arrived is kept", err)
		t.Sleep(time.Duration(1+fails) * time.Second)
	}
}

const noConnection = `Check, in this order:
  1. "jm deploy" is still running on the other computer and shows this same address and code
  2. the cable is in, or both computers are on the same network
  3. the other computer allowed jm through its firewall (Windows asks the first time)`

func (t *Target) session(id string, secret []byte) (progressed bool, err error) {
	state := int64(rules.SessConnected)
	step := func(ev int64) error {
		if state = rules.SessionNext(state, ev); state == rules.SessClosed {
			return fatal{errors.New("the other computer did not follow the protocol, so nothing more was accepted from it")}
		}
		return nil
	}
	c, err := link.Dial(t.Addr, 10*time.Second, id, secret)
	if err != nil {
		return false, err
	}
	defer c.Close()
	if err := step(rules.EvProof); err != nil {
		return false, err
	}
	installed := FileSHA256(t.In.Cur())
	if err := c.SendJSON(link.TState, State{Device: t.link.Device, Name: t.Name, Platform: t.Platform, CPUs: t.CPUs,
		Installed: installed, Policy: t.Policy, RAMGB: t.RAMGB, NoSetup: t.NoSetup}); err != nil {
		return false, err
	}
	kind, b, err := t.recv(c)
	if err != nil {
		return false, err
	}
	var o Offer
	if kind != link.TOffer || json.Unmarshal(b, &o) != nil || len(o.Key) != 32 {
		return false, step(-1)
	}
	if err := o.Manifest.Valid(); err != nil {
		return false, fatal{err}
	}
	if err := step(rules.EvManifest); err != nil {
		return false, err
	}
	t.link.Key, t.link.Addr, t.link.Host, t.link.Platform = o.Key, t.Addr, link.Clean(o.Host), t.Platform
	if err := t.link.save(t.In.Home); err != nil {
		return false, fatal{err}
	}

	if o.AskRAM && t.AskRAM != nil && !t.asked { // before the transfer, while somebody is looking
		stop := c.Alive()
		t.RAMGB = t.AskRAM()
		stop()
		t.asked = true
	}

	// The check matters after a power cut in a first install: the file is there and unproven.
	if installed == o.Manifest.SHA256 && t.In.works(t.In.Cur()) == nil {
		if err := step(rules.EvComplete); err != nil {
			return false, err
		}
		if err := c.SendJSON(link.THave, Have{Installed: true}); err != nil {
			return false, err
		}
		if !t.sawIt {
			t.Log("this device already has exactly this version")
		}
	} else {
		got, err := t.receive(c, o.Manifest, step)
		if err != nil {
			return got, err
		}
		progressed = true
		stop := c.Alive()
		err = t.In.Install()
		stop()
		if err != nil {
			return true, giveUp(c, err)
		}
		t.fresh = true
		t.Log("installed: %s", t.In.Cur())
	}
	t.sawIt = true
	if err := step(rules.EvInstalled); err != nil {
		return progressed, err
	}
	if err := c.SendJSON(link.TResult, Result{OK: true, Changed: t.fresh, RAMGB: t.RAMGB}); err != nil {
		return progressed, err
	}
	for {
		kind, b, err := t.recv(c)
		if err != nil {
			return progressed, err
		}
		if kind == link.TBye {
			if r, ok := t.tasks["setup"]; ok && !r.OK {
				return true, fatal{fmt.Errorf("JunkMaxxer is installed, but its setup failed:\n%s", r.Text)}
			}
			return true, nil
		}
		var task Task
		if kind != link.TTask || json.Unmarshal(b, &task) != nil {
			return progressed, step(-1)
		}
		res, done := t.tasks[task.Name]
		if !done {
			stop := c.Alive()
			out, err := t.Task(task)
			stop()
			res = Result{OK: err == nil, Text: tail(out, 200<<10)}
			if err != nil {
				res.Text = strings.TrimSpace(tail(out, 4000) + "\n" + err.Error())
			}
			t.tasks[task.Name] = res
			progressed = true
		}
		if err := c.SendJSON(link.TResult, res); err != nil {
			return progressed, err
		}
	}
}

// receive takes the missing chunks, checks the whole and stages it.
func (t *Target) receive(c *link.Conn, m Manifest, step func(int64) error) (progressed bool, err error) {
	stop := c.Alive() // hashing what is here may take a while on a very slow disk
	p, err := t.In.OpenPart(m, t.Self)
	stop()
	if err != nil {
		return false, giveUp(c, err)
	}
	need := p.Missing()
	if len(need) > 0 {
		t.Log("receiving %.1f MB for %s ...", float64(int64(len(need))*m.Chunk)/(1<<20), m.Platform)
	}
	if err := c.SendJSON(link.THave, Have{Missing: need}); err != nil {
		p.Close()
		return false, err
	}
	for p.missed > 0 {
		kind, b, err := t.recv(c)
		if err != nil {
			p.Close()
			return progressed, err
		}
		if kind != link.TChunk || len(b) < 4 {
			p.Close()
			return progressed, step(-1)
		}
		if err := step(rules.EvChunk); err != nil {
			p.Close()
			return progressed, err
		}
		before := p.missed
		if err := p.Put(int64(binary.BigEndian.Uint32(b)), b[4:]); err != nil {
			p.Close()
			var perr *os.PathError
			if errors.As(err, &perr) { // the disk, not the cable
				err = giveUp(c, err)
			}
			return progressed, err
		}
		progressed = progressed || p.missed < before
	}
	stop = c.Alive()
	defer stop()
	file, err := p.Finish()
	if err == nil {
		if err = step(rules.EvComplete); err == nil {
			t.Log("everything arrived and is intact; testing it on this device ...")
			err = t.In.Stage(file)
		}
	}
	if err != nil {
		return true, giveUp(c, err)
	}
	return true, nil
}

// giveUp tells the host what went wrong here and waits until it has hung up: closing first, with
// chunks still arriving, would make the system throw the message away.
func giveUp(c *link.Conn, err error) error {
	if c.SendJSON(link.TResult, Result{Text: err.Error()}) == nil {
		for end := time.Now().Add(link.Quiet); time.Now().Before(end); {
			if _, _, rerr := c.Recv(); rerr != nil {
				break
			}
		}
	}
	return fatal{err}
}

// recv returns the next frame that is not a note, printing notes that say something.
func (t *Target) recv(c *link.Conn) (byte, []byte, error) {
	for {
		kind, b, err := c.Recv()
		if err != nil || kind != link.TNote {
			return kind, b, err
		}
		if len(b) > 0 {
			t.Log("%s", link.Clean(string(b)))
		}
	}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "...\n" + strings.ToValidUTF8(s[len(s)-n:], "")
}
