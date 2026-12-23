package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var nameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

// ValidName reports whether s is safe to use as a directory or file name.
func ValidName(s string) bool {
	return nameRe.MatchString(s)
}

// TasksDir holds chunked task state: journals, scratch space and outputs.
func TasksDir(home string) string {
	return filepath.Join(home, "tasks")
}

// CoordDir holds the agent task queue and message board.
func CoordDir(home string) string {
	return filepath.Join(home, "coord")
}

// Home is the directory holding exams, run state, receipts, the policy and the signing key.
// It must never overlap an agent workspace. Set JM_HOME to choose it explicitly, which is the
// recommended setting; the default is the standard per-user config directory.
//
// The result is always absolute. A relative JM_HOME would make every overlap check compare a
// relative path with absolute ones, which can't be compared, so the checks would pass wrongly.
func Home() (string, error) {
	if h := os.Getenv("JM_HOME"); h != "" {
		abs, err := filepath.Abs(h)
		if err != nil {
			return "", fmt.Errorf("JM_HOME %q: %w", h, err)
		}
		return abs, nil
	}
	if d, err := os.UserConfigDir(); err == nil {
		return filepath.Join(d, "junkmaxxer"), nil
	}
	return filepath.Join(os.TempDir(), "junkmaxxer"), nil
}

func ExamDir(home, id string) (string, error) {
	return child(home, "exams", id)
}

func RunDir(home, runID string) (string, error) {
	return child(home, "runs", runID)
}

func child(home, kind, name string) (string, error) {
	if !nameRe.MatchString(name) {
		return "", fmt.Errorf("invalid %s name %q", kind, name)
	}
	return filepath.Join(home, kind, name), nil
}

// Overlaps reports whether one path is the same as, or inside, the other.
//
// It is the safety check behind every "never write or delete here" rule, so it errs toward saying
// yes. Both paths are made absolute and resolved through symlinks and junctions first, so a link
// that points into a protected folder counts as that folder. Letter case is ignored on every
// system: some filesystems are case-insensitive, and wrongly reporting an overlap only refuses an
// action, while wrongly missing one could delete protected data. A path that can't be made
// absolute counts as overlapping.
func Overlaps(a, b string) bool {
	ra, errA := Resolve(a)
	rb, errB := Resolve(b)
	if errA != nil || errB != nil {
		return true
	}
	ra, rb = strings.ToLower(ra), strings.ToLower(rb)
	return within(ra, rb) || within(rb, ra)
}

// Inside reports whether child is parent or lies inside it, with the same resolution and
// case-folding as Overlaps. Unresolvable paths count as not inside: callers use Inside to allow
// something, so the safe answer is no.
func Inside(parent, child string) bool {
	rp, errP := Resolve(parent)
	rc, errC := Resolve(child)
	if errP != nil || errC != nil {
		return false
	}
	return within(strings.ToLower(rp), strings.ToLower(rc))
}

// Resolve makes p absolute and resolves symlinks in the longest part of it that exists. The rest
// (not created yet) is appended unchanged.
func Resolve(p string) (string, error) {
	// Windows extended-length spellings (\\?\C:\x, \\?\UNC\host\share) name the same file as the
	// plain form but compare as a different volume. Fold them to the plain form. The IsAbs test
	// keeps this from touching anything on systems where such a prefix isn't a path syntax.
	if rest, ok := strings.CutPrefix(p, `\\?\UNC\`); ok && filepath.IsAbs(`\\`+rest) {
		p = `\\` + rest
	} else if rest, ok := strings.CutPrefix(p, `\\?\`); ok && filepath.IsAbs(rest) {
		p = rest
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	rest := ""
	for cur := abs; ; {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(real, rest), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil // nothing on this path exists yet
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// Patiently repeats a rename or a delete for about a second. On Windows either fails while another
// process, or another part of this one, has the file open to read it, which for JunkMaxxer's own
// small files lasts a moment.
func Patiently(f func() error) error {
	err := f()
	for wait := 5 * time.Millisecond; err != nil && !errors.Is(err, fs.ErrNotExist) && wait < time.Second; wait *= 2 {
		time.Sleep(wait)
		err = f()
	}
	return err
}

// WriteFileAtomic writes data to a temp file beside path and renames it into place, so a crash
// mid-write leaves the old file or the new one, never a truncated one.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Chmod(perm)
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = Patiently(func() error { return os.Rename(tmp, path) })
	}
	if werr != nil {
		os.Remove(tmp)
	}
	return werr
}

func within(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func NewRunID() (string, error) {
	r, err := RandHex(4)
	if err != nil {
		return "", err
	}
	return time.Now().UTC().Format("20060102-150405") + "-" + r, nil
}

func RandHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Key returns the receipt signing key, creating it on first use.
func Key(home string) ([]byte, error) {
	p := filepath.Join(home, "key")
	b, err := os.ReadFile(p)
	if err == nil {
		if len(b) < 32 {
			return nil, fmt.Errorf("signing key %s is damaged (%d bytes, want 32): receipts signed with it could be forged; restore it from backup, or delete it to start a new key (old receipts will no longer verify)", p, len(b))
		}
		return b, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	b = make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	return b, WriteFileAtomic(p, b, 0o600)
}
