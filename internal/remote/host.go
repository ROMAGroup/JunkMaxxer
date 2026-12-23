package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"junkmaxxer/internal/deploy"
	"junkmaxxer/internal/link"
	"junkmaxxer/internal/store"
)

// Find returns the device a person means: by name, whatever the case, or by the start of its ID.
func Find(home, want string) (deploy.Device, error) {
	var hits []deploy.Device
	var names []string
	for _, d := range deploy.Devices(home) {
		names = append(names, fmt.Sprintf("%s (%s)", d.Name, d.ID))
		if strings.EqualFold(d.Name, want) || d.ID == want {
			hits = append(hits, d)
		}
	}
	switch {
	case len(names) == 0:
		return deploy.Device{}, errors.New("no device is paired with this computer yet; jm deploy -lan starts that")
	case len(hits) == 0:
		return deploy.Device{}, fmt.Errorf("no device is called %q; there is %s", want, strings.Join(names, ", "))
	case len(hits) > 1:
		return deploy.Device{}, fmt.Errorf("%d devices are called %q; use the ID that jm devices shows", len(hits), want)
	}
	return hits[0], nil
}

// Session is the computer's end of a connection.
type Session struct {
	Hello
	c     *link.Conn
	hosts []string
	alive func()
}

// Caller waits for a device.
type Caller struct {
	Device deploy.Device
	Find   func() []deploy.Reachable
	Port   int           // 0 is Port
	Wait   time.Duration // for the device to call
}

// ErrAway means that the device did not call.
var ErrAway = errors.New("the device did not call")

// Connect listens until the device calls, and stops listening then.
func (w Caller) Connect(ctx context.Context) (*Session, error) {
	cert, err := link.Certificate()
	if err != nil {
		return nil, err
	}
	port := w.Port
	if port == 0 {
		port = Port
	}
	ctx, cancel := context.WithTimeout(ctx, w.Wait)
	defer cancel()
	got, strangers := make(chan *link.Conn), link.NewCrowd(16)
	open := map[string]net.Listener{}
	defer func() {
		for _, l := range open {
			l.Close()
		}
	}()
	serve := func(l net.Listener) {
		for {
			raw, err := l.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			known := strangers.Enter(raw)
			go func() {
				defer known()
				c, _, err := link.Accept(raw, cert, func(id string) []byte {
					if id == w.Device.ID {
						return w.Device.Key
					}
					return nil
				})
				if err != nil {
					return
				}
				select {
				case got <- c:
				case <-ctx.Done():
					c.Close()
				}
			}()
		}
	}
	var hosts []string
	var lerr error
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for {
		// Again and again: another "jm remote" may hold the port until its device has called.
		hosts = hosts[:0]
		for _, r := range w.Find() {
			k := r.IP.String()
			hosts = append(hosts, k)
			if open[k] == nil {
				l, err := net.Listen("tcp4", net.JoinHostPort(k, strconv.Itoa(port)))
				if err != nil {
					lerr = err
					continue
				}
				open[k] = l
				go serve(l)
			}
		}
		select {
		case c := <-got:
			s := &Session{c: c, hosts: hosts}
			kind, b, err := recv(c)
			if err != nil || kind != link.TState || json.Unmarshal(b, &s.Hello) != nil {
				c.Close()
				return nil, fmt.Errorf("the device introduced itself wrongly: %v", err)
			}
			s.Name, s.Version, s.OS = link.Clean(s.Name), link.Clean(s.Version), link.Clean(s.OS)
			s.Home = link.Clean(s.Home)
			s.alive = c.Alive()
			return s, nil
		case <-ctx.Done():
			switch {
			case len(hosts) == 0:
				return nil, errors.New("this computer has no network address that a device could call")
			case len(open) == 0:
				return nil, fmt.Errorf("cannot listen: %w", lerr)
			}
			return nil, ErrAway
		case <-t.C:
		}
	}
}

func recv(c *link.Conn) (byte, []byte, error) {
	for {
		kind, b, err := c.Recv()
		if err != nil || kind != link.TNote {
			return kind, b, err
		}
	}
}

// Close says goodbye.
func (s *Session) Close() {
	s.alive()
	_ = s.c.Send(link.TBye)
	_ = s.c.Close()
}

// Kill drops the connection; the device stops what it is doing for it.
func (s *Session) Kill() { _ = s.c.Close() }

// Local is this computer's address as the device sees it.
func (s *Session) Local() string {
	h, _, _ := net.SplitHostPort(s.c.Local().String())
	return h
}

func (s *Session) ask(op Op) error {
	op.Hosts = s.hosts
	b, err := json.Marshal(op)
	if err != nil {
		return err
	}
	return s.c.Send(link.TTask, b)
}

// answer reads up to the reply; other frames go to each.
func (s *Session) answer(each func(kind byte, b []byte) error) (Reply, error) {
	for {
		var r Reply
		kind, b, err := recv(s.c)
		if err != nil {
			return r, fmt.Errorf("the connection to the device ended: %w", err)
		}
		if kind == link.TResult {
			if err := json.Unmarshal(b, &r); err != nil {
				return r, err
			}
			// These are printed, and an ID even inside a command to type.
			if r.Path = link.Clean(r.Path); r.ID != "" && !store.ValidName(r.ID) {
				return r, errors.New("the device answered with an ID that is none")
			}
			if !r.OK {
				return r, errors.New(link.Clean(r.Error))
			}
			return r, nil
		}
		if each == nil {
			return r, errors.New("the device answered out of order")
		}
		if err := each(kind, b); err != nil {
			return r, err
		}
	}
}

// Do sends a request that has a plain answer.
func (s *Session) Do(op Op) (Reply, error) {
	if err := s.ask(op); err != nil {
		return Reply{}, err
	}
	return s.answer(nil)
}

// Run runs a command there. Its output arrives while it runs.
func (s *Session) Run(op Op, stdout, stderr io.Writer) (Reply, error) {
	op.Do = DoRun
	if len(op.Script) > MaxScript {
		return Reply{}, fmt.Errorf("the script has %d KB; the limit is %d (put it there as a file first)", len(op.Script)>>10, MaxScript>>10)
	}
	if err := s.ask(op); err != nil {
		return Reply{}, err
	}
	return s.answer(func(kind byte, b []byte) error {
		if kind != link.TOutput || len(b) < 1 {
			return errors.New("the device answered out of order")
		}
		w := stdout
		if b[0] == 2 {
			w = stderr
		}
		_, err := w.Write(b[1:])
		return err
	})
}

// Get reads a file into w. The caller must not use what it got if there is an error.
func (s *Session) Get(name string, w io.Writer) (Reply, error) {
	if err := s.ask(Op{Do: DoGet, Path: name}); err != nil {
		return Reply{}, err
	}
	h := &counter{w: w, h: sha256.New()}
	r, err := s.answer(func(kind byte, b []byte) error {
		if kind != link.TChunk || h.n+int64(len(b)) > MaxFile+chunk {
			return errors.New("the device answered out of order")
		}
		_, err := h.Write(b)
		return err
	})
	if err == nil && (h.n != r.Size || hex.EncodeToString(h.h.Sum(nil)) != r.Sum) {
		err = errors.New("the file arrived damaged")
	}
	return r, err
}

// Put writes a file. seen is the SHA-256 of what is there now, "" if nothing should be.
func (s *Session) Put(name, seen string, data []byte) (Reply, error) {
	if len(data) > MaxFile {
		return Reply{}, fmt.Errorf("the file has %d MB; the limit is %d", len(data)>>20, MaxFile>>20)
	}
	if err := s.ask(Op{Do: DoPut, Path: name, Size: int64(len(data)), Sum: sum(data), Seen: seen}); err != nil {
		return Reply{}, err
	}
	ready := false
	return s.answer(func(kind byte, _ []byte) error {
		if kind != link.THave || ready {
			return errors.New("the device answered out of order")
		}
		ready = true
		_, _, err := sendBytes(s.c, bytes.NewReader(data))
		return err
	})
}

// Seen returns the hash of a file there, "" if there is none.
func (s *Session) Seen(name string) (string, error) {
	r, err := s.Do(Op{Do: DoStat, Path: name})
	return r.Sum, err
}

type counter struct {
	w io.Writer
	h hash.Hash
	n int64
}

func (c *counter) Write(b []byte) (int, error) {
	c.h.Write(b)
	c.n += int64(len(b))
	return c.w.Write(b)
}

// Offer lets the device fetch this computer's version of JunkMaxxer from addr.
func (s *Session) Offer(addr string) error {
	_, err := s.Do(Op{Do: DoJoin, Addr: addr})
	return err
}
