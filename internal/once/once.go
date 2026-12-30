// Package once runs a check one time for everybody who asks for it.
//
// Root cause it targets: agents repeat checks. The same tests run again after a commit, in a second
// worktree with the same files, or by a second agent at the same moment, and on a weak machine each
// repeat costs minutes of CPU and the RAM of a whole build. No measurement of this machine can make
// a run as fast as not running.
//
// Take makes a fingerprint of what the outcome can depend on: the project's files, the command, the
// environment and the toolchains. Begin then answers from the last pass with the same fingerprint,
// or waits for the same check that somebody runs at this moment, or says "run it". Only passes are
// kept, and only if the fingerprint is the same after the run. The decisions are rules.OnceNext and
// OnceKeep; proofs/JunkMaxxer/Once.lean proves that an answer from the record is the one a run
// would give, for every check whose outcome depends only on what the fingerprint covers.
//
// What it cannot see: the network, a database, the clock, files outside the project. ONCE.md says
// so to the user, and every answer says that nothing was run. JunkMaxxer's own judging (jm check,
// jm grade, the lab) never uses this package.
package once

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"junkmaxxer/internal/rules"
	"junkmaxxer/internal/store"
)

const (
	// DefaultMaxAge is how long a pass counts. What the fingerprint cannot see changes with time.
	DefaultMaxAge = 12 * time.Hour
	// LongestAge is the most a caller can ask for, and how long records are kept.
	LongestAge = 7 * 24 * time.Hour
	keepFiles  = 500
	tailBytes  = 16 << 10
)

// Variables only so that the tests need not wait.
var (
	beatEvery = 5 * time.Second
	ttl       = store.LockStaleAge + 3*beatEvery // as in internal/share
	lookEvery = 200 * time.Millisecond
)

// Result is one finished run.
type Result struct {
	Token   string    `json:"token"` // of the run
	Exit    int       `json:"exit"`
	WallSec float64   `json:"wall_sec"`
	At      time.Time `json:"at"` // when it ended
	Tail    []string  `json:"tail,omitempty"`
	LogPath string    `json:"log_path,omitempty"`
}

type runner struct {
	Token string    `json:"token"`
	PID   int       `json:"pid"`
	Beat  time.Time `json:"beat"`
}

// entry is what is known about one fingerprint.
type entry struct {
	Runner *runner `json:"runner,omitempty"`
	Pass   *Result `json:"pass,omitempty"`
	Last   *Result `json:"last,omitempty"` // for those who waited for it, whatever came of it
	Failed bool    `json:"failed,omitempty"`
	Shaky  bool    `json:"shaky,omitempty"`
}

func (e entry) running(now time.Time) bool {
	return e.Runner != nil && rules.LeaseLive(e.Runner.Beat.UnixMilli(), ttl.Milliseconds(), now.UnixMilli()) && e.Runner.Beat.Sub(now) < ttl
}

// Book is the folder with the records.
type Book struct{ dir string }

// Dir is where that is, for Look.Notes.
func (b Book) Dir() string { return b.dir }

func Open(home string) Book { return Book{filepath.Join(home, "once")} }

func (b Book) path(key string) string { return filepath.Join(b.dir, key+".json") }

func readJSON(path string, v any) error {
	var raw []byte
	err := store.Patiently(func() (err error) { raw, err = os.ReadFile(path); return err })
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if json.Unmarshal(raw, v) != nil {
		return nil // damaged: the same as not there, so the check runs
	}
	return nil
}

func (b Book) read(key string) (e entry, err error) {
	err = readJSON(b.path(key), &e)
	return e, err
}

// change edits one file of the book as one atomic step.
func change[T any](b Book, name string, fn func(*T)) error {
	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return err
	}
	l, err := store.Lock(filepath.Join(b.dir, name+".lock"))
	if err != nil {
		return err
	}
	defer l.Unlock()
	var v T
	if err := readJSON(b.path(name), &v); err != nil {
		return err
	}
	fn(&v)
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := l.StillHeld(); err != nil {
		return err
	}
	return store.WriteFileAtomic(b.path(name), append(raw, '\n'), 0o600)
}

// Ask is what a caller wants.
type Ask struct {
	Print  Print
	MaxAge time.Duration
	Fresh  bool
	Note   func(string) // told once when it has to wait
	// Again looks at the project once more. It is asked after a wait: the files can have changed
	// meanwhile, and then somebody else's result is not about them.
	Again func() (Print, error)
}

// Turn is what Begin answers: either Got, a result to pass on, or the duty to run the check and to
// call Finish.
type Turn struct {
	Got    *Result
	Shared bool          // Got comes from a run that was going on when this one asked
	Waited time.Duration // for that run
	Shaky  bool          // these inputs have both passed and failed
	Why    string        // when it has to run: why there was nothing to take

	b     Book
	print Print
	token string
	stop  chan struct{}
	done  sync.WaitGroup
	once  sync.Once
}

// Begin decides what the caller does. An error means that the book cannot be used, or that ctx
// ended; bookkeeping must not stop work, so in the first case the caller just runs the check.
func (b Book) Begin(ctx context.Context, a Ask) (*Turn, error) {
	token, err := store.RandHex(8)
	if err != nil {
		return nil, err
	}
	t := &Turn{b: b, print: a.Print, token: token, stop: make(chan struct{})}
	start := time.Now()
	waitFor, waited, stale := "", false, false // stale: it waited since it last looked
	// moved looks at the project again after a wait, before an answer is taken or a run begins. Once
	// for each wait: where something writes files all the time, the check must still start.
	moved := func() (bool, error) {
		if !stale || a.Again == nil {
			return false, nil
		}
		stale = false
		now, err := a.Again()
		if err != nil || now.Key == a.Print.Key {
			return false, err
		}
		a.Print, t.print, waitFor = now, now, ""
		return true, nil
	}
	for {
		e, err := b.read(a.Print.Key)
		if err != nil {
			return nil, err
		}
		over := waitFor != "" && (e.Runner == nil || e.Runner.Token != waitFor || !e.running(time.Now()))
		if over {
			if e.Last != nil && e.Last.Token == waitFor {
				if other, err := moved(); err != nil {
					return nil, err
				} else if other {
					continue
				}
				t.Got, t.Shared, t.Waited = e.Last, true, time.Since(start)
				_ = b.count(func(s *Stats) { s.Shared++; s.SavedSec += t.Got.WallSec })
				return t, nil
			}
			waitFor = "" // it ended without a result that others can use
		}
		do := decide(e, a)
		if do == rules.OnceRun { // look again under the lock: only one may start
			if other, err := moved(); err != nil {
				return nil, err
			} else if other {
				continue
			}
			err := change(b, a.Print.Key, func(e *entry) {
				if do = decide(*e, a); do == rules.OnceRun {
					t.Shaky = e.Shaky
					e.Runner = &runner{token, os.Getpid(), time.Now().UTC()}
				}
			})
			if err != nil {
				return nil, err
			}
			if do == rules.OnceRun {
				t.Why = b.why(a, t.Shaky)
				t.done.Add(1)
				go t.beat()
				return t, nil
			}
			continue
		}
		if do == rules.OnceReuse {
			if other, err := moved(); err != nil {
				return nil, err
			} else if other {
				continue
			}
			t.Got, t.Waited = e.Pass, waitedFor(waited, start)
			_ = b.count(func(s *Stats) { s.Reused++; s.SavedSec += t.Got.WallSec })
			return t, nil
		}
		if !waited && a.Note != nil {
			a.Note("the same check runs right now (pid " + strconv.Itoa(e.Runner.PID) + "); waiting for its result instead of starting a second one")
		}
		waitFor, waited, stale = e.Runner.Token, true, true
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lookEvery):
		}
	}
}

func waitedFor(waited bool, start time.Time) time.Duration {
	if !waited {
		return 0
	}
	return time.Since(start)
}

func decide(e entry, a Ask) int64 {
	now := time.Now()
	var age time.Duration
	pass := e.Pass != nil
	if pass {
		if age = now.Sub(e.Pass.At); age < 0 { // the clock was set back: its age is unknown
			pass = false
		}
	}
	return rules.OnceNext(pass, e.Shaky, a.Fresh, e.running(now), max(0, age.Milliseconds()), min(a.MaxAge, LongestAge).Milliseconds())
}

// Print is the fingerprint that the run is for: the one asked with, or a newer one after a wait.
func (t *Turn) Print() Print { return t.print }

func (t *Turn) beat() {
	defer t.done.Done()
	tk := time.NewTicker(beatEvery)
	defer tk.Stop()
	for {
		select {
		case <-t.stop:
			return
		case <-tk.C:
			_ = change(t.b, t.print.Key, func(e *entry) {
				if e.Runner == nil || e.Runner.Token == t.token { // a fresh run beside this one keeps its own
					e.Runner = &runner{t.token, os.Getpid(), time.Now().UTC()}
				}
			})
		}
	}
}

// Finish records what came of the run. after is the fingerprint taken when it had ended, or nil if
// there is no result to speak of (it could not start, or it was stopped). It reports whether the
// run went on record as a pass, and whether these inputs have now given both answers.
func (t *Turn) Finish(r Result, after *Print) (kept, shaky bool, err error) {
	if t == nil || t.Got != nil {
		return false, false, nil
	}
	t.once.Do(func() {
		close(t.stop)
		t.done.Wait()
		r.Token, r.At, r.Tail = t.token, time.Now().UTC(), clip(r.Tail)
		same := after != nil && after.Key == t.print.Key
		passed := r.Exit == 0
		kept = rules.OnceKeep(passed, same)
		err = change(t.b, t.print.Key, func(e *entry) {
			if e.Runner != nil && e.Runner.Token == t.token {
				e.Runner = nil
			}
			if !same {
				return // nobody can tell which files this result is about
			}
			e.Last = &r
			e.Shaky = e.Shaky || passed && e.Failed || !passed && e.Pass != nil
			e.Failed = e.Failed || !passed
			if kept = kept && !e.Shaky; kept {
				e.Pass = &r
			}
			shaky = e.Shaky
		})
		if err != nil {
			kept = false
			return
		}
		if kept {
			err = change(t.b, "last-"+t.print.What, func(l *lastPass) { *l = lastPass{t.print, r.At} })
		}
		if cerr := t.b.count(func(s *Stats) { s.Ran++ }); err == nil {
			err = cerr
		}
		t.b.prune()
	})
	return kept, shaky, err
}

// clip keeps the end of the output, and not more than a record should hold.
func clip(tail []string) []string {
	n := 0
	for i := len(tail) - 1; i >= 0; i-- {
		if n += len(tail[i]) + 1; n > tailBytes {
			return slices.Clone(tail[i+1:])
		}
	}
	return tail
}

// lastPass is the newest pass of a command in a project, to say what is different now.
type lastPass struct {
	Print Print     `json:"print"`
	At    time.Time `json:"at"`
}

// why says in a few words why the check has to run.
func (b Book) why(a Ask, shaky bool) string {
	switch {
	case a.Fresh:
		return "a fresh run was asked for"
	case shaky:
		return "it has both passed and failed on these very files, so its result is never reused"
	}
	var l lastPass
	if readJSON(b.path("last-"+a.Print.What), &l) != nil || l.At.IsZero() {
		return "no pass of this command is on record for this project"
	}
	var diff []string
	if l.Print.Files != a.Print.Files {
		diff = append(diff, "files")
	}
	if l.Print.Tools != a.Print.Tools {
		diff = append(diff, "a tool's version or place")
	}
	var names []string
	for k, v := range a.Print.Env {
		if l.Print.Env[k] != v {
			names = append(names, k)
		}
	}
	for k := range l.Print.Env {
		if _, ok := a.Print.Env[k]; !ok {
			names = append(names, k)
		}
	}
	if slices.Sort(names); len(names) > 4 {
		names = append(names[:4], "...")
	}
	if len(names) > 0 {
		diff = append(diff, "environment ("+strings.Join(names, ", ")+")")
	}
	if len(diff) == 0 {
		return "the last pass is too old, or it failed since"
	}
	return "different since the last pass: " + strings.Join(diff, ", ")
}

// Stats is what this saved so far.
type Stats struct {
	Ran      int       `json:"ran"`
	Reused   int       `json:"reused"`
	Shared   int       `json:"shared"`
	SavedSec float64   `json:"saved_sec"` // how long the runs took whose results were used again
	Since    time.Time `json:"since"`
}

func (b Book) count(fn func(*Stats)) error {
	return change(b, "stats", func(s *Stats) {
		if s.Since.IsZero() {
			s.Since = time.Now().UTC().Truncate(time.Second)
		}
		fn(s)
	})
}

func (b Book) Stats() (s Stats, err error) {
	err = readJSON(b.path("stats"), &s)
	return s, err
}

// Clear forgets all results; the statistics stay. Checks that run now are not disturbed.
func (b Book) Clear() (n int, err error) {
	es, err := b.records()
	for _, f := range es {
		if e, rerr := b.read(strings.TrimSuffix(f.name, ".json")); rerr == nil && e.running(time.Now()) {
			continue
		}
		if rerr := store.Patiently(func() error { return os.Remove(filepath.Join(b.dir, f.name)) }); rerr == nil {
			if !strings.Contains(f.name, "-") { // "last-" and "seen-" are notes, not results
				n++
			}
		} else if !errors.Is(rerr, fs.ErrNotExist) {
			err = errors.Join(err, rerr)
		}
	}
	return n, err
}

type record struct {
	name string
	at   time.Time
}

func (b Book) records() ([]record, error) {
	es, err := os.ReadDir(b.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []record
	for _, e := range es {
		if n := e.Name(); strings.HasSuffix(n, ".json") && n != "stats.json" {
			if st, err := e.Info(); err == nil {
				out = append(out, record{n, st.ModTime()})
			}
		}
	}
	slices.SortFunc(out, func(x, y record) int { return y.at.Compare(x.at) }) // newest first
	return out, err
}

// prune drops records that are too old or too many. A running check renews its file, so it is new.
func (b Book) prune() {
	es, _ := b.records()
	for i, e := range es {
		if i >= keepFiles || time.Since(e.at) > LongestAge {
			_ = os.Remove(filepath.Join(b.dir, e.name))
		}
	}
}
