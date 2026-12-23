package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"junkmaxxer/internal/daemon"
	"junkmaxxer/internal/rules"
	"junkmaxxer/internal/store"
)

// Installer puts a binary in place under JM_HOME/bin. cur is the one that is used, prev the one
// before it, staged a new one whose hash and self-test passed, trial the marker "cur is not
// confirmed yet". Which file moves next is rules.InstallNext and nothing else.
type Installer struct {
	Home string
	Ext  string // ".exe" or ""
	// Run starts a JunkMaxxer binary and returns what it printed.
	Run func(ctx context.Context, path string, args ...string) (string, error)
	Log func(format string, args ...any)
	// Before is called ahead of every single action; an error stops there, as a power cut would.
	Before func(action int64) error

	// verified is true only between a Stage of this process and its Install: a staged file found
	// on disk after a crash is not trusted.
	verified bool
}

// RunBinary is the real Installer.Run.
func RunBinary(ctx context.Context, path string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, path, args...)
	// The service started by "daemon install" may inherit the output pipe; do not wait for it.
	c.WaitDelay = 5 * time.Second
	out, err := c.CombinedOutput()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return strings.TrimSpace(string(out)), err
}

func (in *Installer) dir() string { return filepath.Join(in.Home, "bin") }

// Cur is where the installed binary lives.
func (in *Installer) Cur() string    { return filepath.Join(in.dir(), "jm"+in.Ext) }
func (in *Installer) prev() string   { return filepath.Join(in.dir(), "jm-prev"+in.Ext) }
func (in *Installer) staged() string { return filepath.Join(in.dir(), "jm-new"+in.Ext) }
func (in *Installer) trial() string  { return filepath.Join(in.dir(), "trial") }

// part is the file being received. It has the platform's extension because its self-test runs it.
func (in *Installer) part() string { return filepath.Join(in.dir(), "jm-part"+in.Ext) }

func here(p string) bool { _, err := os.Lstat(p); return err == nil }

func (in *Installer) next(fwd bool) int64 {
	return rules.InstallNext(fwd, here(in.Cur()), here(in.prev()), here(in.staged()), here(in.trial()))
}

// patiently repeats an action that a virus scanner or an indexer blocks for a moment, which on
// Windows is common for a program that has just been written. A failed attempt changes nothing.
func patiently(f func() error) error {
	err := f()
	for wait := 50 * time.Millisecond; err != nil && !errors.Is(err, os.ErrNotExist) && wait < 4*time.Second; wait *= 2 {
		time.Sleep(wait)
		err = f()
	}
	return err
}

// rename moves a file and asks the system to put the new names on disk before the next action,
// so that a power cut cannot keep a later rename and lose an earlier one. Not every system can do
// that for a folder; those keep renames in order themselves.
func rename(from, to string) error {
	err := patiently(func() error { return os.Rename(from, to) })
	if err == nil {
		if d, derr := os.Open(filepath.Dir(to)); derr == nil {
			_ = d.Sync()
			d.Close()
		}
	}
	return err
}

// drop makes a name free in one action. A running program cannot be deleted on Windows but can be
// renamed, so the file is renamed first and then deleted if the system allows it.
func (in *Installer) drop(p string) error {
	r, err := store.RandHex(4)
	if err != nil {
		return err
	}
	aside := filepath.Join(in.dir(), "old-"+r+in.Ext)
	if err := rename(p, aside); err != nil {
		return err
	}
	_ = os.Remove(aside)
	return nil
}

func (in *Installer) act(a int64) error {
	if in.Before != nil {
		if err := in.Before(a); err != nil {
			return err
		}
	}
	switch a {
	case rules.InstDropPrev:
		return in.drop(in.prev())
	case rules.InstMark:
		f, err := os.OpenFile(in.trial(), os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return err
		}
		return f.Close()
	case rules.InstCurToPrev:
		return rename(in.Cur(), in.prev())
	case rules.InstStagedIn:
		return rename(in.staged(), in.Cur())
	case rules.InstPrevToCur:
		return rename(in.prev(), in.Cur())
	case rules.InstUnmark:
		return patiently(func() error { return os.Remove(in.trial()) })
	case rules.InstCurAside:
		return in.drop(in.Cur())
	}
	return fmt.Errorf("unknown install action %d", a)
}

// Recover undoes whatever an earlier, interrupted install left unconfirmed. It runs before
// anything else touches the folder. Lean: Install.recovery_ends bounds it at four actions.
func (in *Installer) Recover() (did bool, err error) {
	if !here(in.dir()) {
		return false, nil
	}
	for range 5 {
		a := in.next(false)
		if a == rules.InstDone {
			break
		}
		if err := in.act(a); err != nil {
			return did, fmt.Errorf("undo an interrupted install: %w", err)
		}
		did = true
	}
	// Leftovers of programs that were still running when they were replaced.
	if old, err := filepath.Glob(filepath.Join(in.dir(), "old-????????"+in.Ext)); err == nil {
		for _, f := range old {
			_ = os.Remove(f)
		}
	}
	return did, nil
}

// Stage takes a complete file whose hash is right, tests that it runs on this very device, and
// only then gives it the name that the install steps look at.
func (in *Installer) Stage(file string) error {
	if err := os.Chmod(file, 0o700); err != nil {
		return err
	}
	if err := in.works(file); err != nil {
		return fmt.Errorf("the new binary does not run on this device: %w", err)
	}
	if err := rename(file, in.staged()); err != nil {
		return err
	}
	in.verified = true
	return nil
}

func (in *Installer) works(bin string) error {
	// Two minutes: the first start of a new program on a slow disk, with a virus scanner reading
	// it, is slow by itself.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := in.Run(ctx, bin, "version")
	if err != nil {
		return fmt.Errorf("%w %s", err, out)
	}
	if !strings.HasPrefix(out, "jm ") {
		return fmt.Errorf("it answered %q", out)
	}
	return nil
}

// service gives the background service the binary that is now in use.
func (in *Installer) service() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := in.Run(ctx, in.Cur(), "daemon", "install", "-apply")
	if err != nil {
		return fmt.Errorf("the background service did not start: %w\n%s", err, out)
	}
	return nil
}

// Install puts the staged binary in place, checks it, and goes back to the old one if it does not
// work. A service that was running is restarted on the new binary, as part of the check.
func (in *Installer) Install() error {
	if !in.verified || !here(in.staged()) {
		return errors.New("nothing is staged and checked")
	}
	in.verified = false
	_, served := daemon.Running(in.Home, time.Now())
	had := here(in.Cur())
	var err error
	placed := false
	for range 6 {
		a := in.next(true)
		if a == rules.InstCheckWorks {
			placed = true
			break
		}
		if a == rules.InstDone {
			break
		}
		if err = in.act(a); err != nil {
			err = fmt.Errorf("put the new binary in place: %w", err)
			break
		}
	}
	if err == nil && !placed {
		err = errors.New("the new binary did not get into place")
	}
	if err == nil {
		err = in.works(in.Cur())
	}
	restarted := false
	if err == nil && served {
		restarted = true
		err = in.service()
	}
	if err == nil {
		// Confirming is the same single action as in the proof: the marker goes away.
		return in.act(rules.InstUnmark)
	}
	if !had && placed {
		// Undoing keeps an unconfirmed only version, since it could be the one from before. Here
		// it is known to be the new one, and leaving it would make the next attempt skip it.
		_ = in.act(rules.InstCurAside)
	}
	if _, rerr := in.Recover(); rerr != nil {
		return fmt.Errorf("%w; and going back failed: %v", err, rerr)
	}
	if !had {
		return fmt.Errorf("%w; there was no earlier version to go back to", err)
	}
	if restarted {
		if serr := in.service(); serr != nil {
			return fmt.Errorf("%w; the earlier version is back in place, but %v", err, serr)
		}
	}
	return fmt.Errorf("%w; the earlier version is back in place", err)
}

// PlanRemove lists the files an uninstall deletes: the ones an install created, by name.
func (in *Installer) PlanRemove() []string {
	var out []string
	for _, p := range []string{in.Cur(), in.prev(), in.staged(), in.trial(), in.part(), linkPath(in.Home),
		filepath.Join(in.Home, "remote.json")} { // internal/remote: the permission goes with the pairing
		if here(p) {
			out = append(out, p)
		}
	}
	old, _ := filepath.Glob(filepath.Join(in.dir(), "old-????????"+in.Ext))
	return append(out, old...)
}

// Remove deletes those files. One that is still running (this very program, on Windows) cannot be
// deleted; it is returned.
func (in *Installer) Remove() (left []string) {
	for _, p := range in.PlanRemove() {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			left = append(left, p)
		}
	}
	_ = os.Remove(in.dir()) // only if it is empty
	return left
}

var (
	lockBeat  = 3 * time.Second
	lockStale = 20 * time.Second
)

// Lock keeps two installs out of each other's way. The holder touches the file every few seconds;
// one that has not been touched for a while belongs to a process that is gone.
func (in *Installer) Lock() (unlock func(), err error) {
	if err := os.MkdirAll(in.dir(), 0o700); err != nil {
		return nil, err
	}
	p := filepath.Join(in.dir(), "lock")
	token, err := store.RandHex(8)
	if err != nil {
		return nil, err
	}
	for {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = f.WriteString(token)
			f.Close()
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		// Judge age by watching the file, not by comparing its time with this device's clock:
		// an old machine's clock may jump when it gets a network.
		before, err := os.Stat(p)
		if err != nil {
			continue
		}
		if in.Log != nil {
			in.Log("another install was started here; checking whether it is still alive (%d s) ...", int(lockStale.Seconds()))
		}
		time.Sleep(lockStale)
		after, err := os.Stat(p)
		if err != nil {
			continue
		}
		if !after.ModTime().Equal(before.ModTime()) {
			return nil, errors.New("another install is running on this device")
		}
		stolen := p + "-" + token
		if os.Rename(p, stolen) == nil {
			os.Remove(stolen)
		}
	}
	stop, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		t := time.NewTicker(lockBeat)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				now := time.Now()
				_ = os.Chtimes(p, now, now)
			}
		}
	}()
	return func() {
		close(stop)
		<-ended
		if b, err := os.ReadFile(p); err == nil && string(b) == token {
			os.Remove(p)
		}
	}, nil
}

// Part is a payload on its way in, kept across broken connections and restarts.
type Part struct {
	m      Manifest
	f      *os.File
	path   string
	have   []bool
	missed int64
}

// OpenPart opens (or continues) the file for a manifest. What is already there is found by its
// hashes, so no record of progress has to be kept or trusted. seeds are files that may hold the
// same bytes already, such as the very program that is running.
func (in *Installer) OpenPart(m Manifest, seeds ...string) (*Part, error) {
	if err := m.Valid(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(in.dir(), 0o700); err != nil {
		return nil, err
	}
	for _, s := range seeds {
		if FileSHA256(in.part()) == m.SHA256 {
			break
		}
		if FileSHA256(s) == m.SHA256 {
			if err := copyTo(s, in.part()); err != nil {
				return nil, err
			}
		}
	}
	f, err := os.OpenFile(in.part(), os.O_CREATE|os.O_RDWR, 0o700)
	if err != nil {
		return nil, err
	}
	p := &Part{m: m, f: f, path: in.part(), have: make([]bool, rules.Chunks(m.Size, m.Chunk))}
	if err := f.Truncate(m.Size); err != nil { // also finds out now whether the size is possible
		f.Close()
		return nil, err
	}
	buf := make([]byte, m.Chunk)
	for i := range p.have {
		n := rules.ChunkLen(m.Size, m.Chunk, int64(i))
		if _, err := f.ReadAt(buf[:n], int64(i)*m.Chunk); err != nil && err != io.EOF {
			f.Close()
			return nil, err
		}
		if p.have[i] = m.matches(int64(i), buf[:n]); !p.have[i] {
			p.missed++
		}
	}
	return p, nil
}

// Missing lists the chunks still needed.
func (p *Part) Missing() []int64 {
	out := make([]int64, 0, p.missed)
	for i, h := range p.have {
		if !h {
			out = append(out, int64(i))
		}
	}
	return out
}

// Put stores one chunk, if it is one the manifest promised.
func (p *Part) Put(i int64, data []byte) error {
	if !rules.ChunkOK(p.m.Size, p.m.Chunk, i, int64(len(data)), p.m.matches(i, data)) {
		return fmt.Errorf("chunk %d arrived damaged", i)
	}
	if p.have[i] {
		return nil
	}
	if _, err := p.f.WriteAt(data, i*p.m.Chunk); err != nil {
		return err
	}
	p.have[i] = true
	p.missed--
	return nil
}

// Close closes the file and keeps it for the next attempt.
func (p *Part) Close() error { return p.f.Close() }

// Finish writes everything through to the disk, reads it back, and returns the path of the
// complete file.
func (p *Part) Finish() (string, error) {
	if p.missed > 0 {
		p.f.Close()
		return "", fmt.Errorf("%d chunks are missing", p.missed)
	}
	err := p.f.Sync()
	if cerr := p.f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if FileSHA256(p.path) != p.m.SHA256 {
		os.Remove(p.path)
		return "", errors.New("the finished file does not have the promised hash; this device's disk or memory may be faulty")
	}
	return p.path, nil
}

func copyTo(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

func copyBuffer(w io.Writer, r io.Reader) (int64, error) {
	return io.CopyBuffer(struct{ io.Writer }{w}, r, make([]byte, ChunkSize))
}
