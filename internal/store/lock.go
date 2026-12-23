package store

import (
	"errors"
	"io/fs"
	"os"
	"time"
)

const (
	// LockStaleAge is the age at which a lock file counts as left behind by a crashed process.
	LockStaleAge  = 30 * time.Second
	lockWaitLimit = 10 * time.Second
)

// Locked is a held lock file.
type Locked struct{ path, token string }

// Lock takes an exclusive lock file holding a random token that identifies this holder. It is for
// work that takes milliseconds.
//
// A lock older than LockStaleAge came from a crashed process and is taken over. Takeover renames
// the stale file to a unique name first, so only one of several waiting processes wins it. If the
// renamed file turns out to be fresh (another process replaced the stale lock in between), it is
// put back. Every write should then check StillHeld, so a holder whose lock was taken while it was
// stalled refuses to write instead of overwriting newer state.
func Lock(path string) (*Locked, error) {
	token, err := RandHex(8)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(lockWaitLimit)
	var denied time.Time // since when, without a break, there is no lock and none can be made
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, werr := f.WriteString(token)
			if cerr := f.Close(); werr == nil {
				werr = cerr
			}
			if werr != nil {
				_ = os.Remove(path)
				return nil, werr
			}
			return &Locked{path, token}, nil
		}
		// "Permission denied" is also what Windows answers while the previous holder's file is
		// being deleted, so it is tried again like a lock that is held.
		if !errors.Is(err, fs.ErrExist) && !errors.Is(err, fs.ErrPermission) {
			return nil, err
		}
		if fi, serr := os.Stat(path); serr == nil && time.Since(fi.ModTime()) > LockStaleAge {
			stolen := path + ".stale-" + token
			if os.Rename(path, stolen) == nil {
				if fi2, err := os.Stat(stolen); err == nil && time.Since(fi2.ModTime()) <= LockStaleAge {
					_ = os.Rename(stolen, path) // took a live lock by mistake: give it back
				} else {
					_ = os.Remove(stolen)
				}
				continue
			}
		}
		if _, serr := os.Stat(path); !errors.Is(err, fs.ErrPermission) || !errors.Is(serr, fs.ErrNotExist) {
			denied = time.Time{}
		} else if denied.IsZero() {
			denied = time.Now()
		} else if time.Since(denied) > 2*time.Second {
			return nil, err // this folder cannot be written
		}
		if time.Now().After(deadline) {
			if errors.Is(err, fs.ErrPermission) {
				return nil, err
			}
			return nil, errors.New("locked by another process")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// StillHeld confirms the lock file still carries this holder's token.
func (l *Locked) StillHeld() error {
	if l != nil {
		if raw, err := os.ReadFile(l.path); err == nil && string(raw) == l.token {
			return nil
		}
	}
	return errors.New("lost the lock (this process stalled and another took over); nothing was written, retry")
}

// Unlock removes the lock file, unless it is no longer this holder's.
func (l *Locked) Unlock() {
	if l.StillHeld() == nil {
		_ = Patiently(func() error { return os.Remove(l.path) })
	}
}
