// Package share divides the machine's one RAM budget between all governed commands that run at the
// same time.
//
// Root cause it targets: jm exec sizes a command from the whole budget. That is right for one
// command. Two agents building at once each got the whole budget, so together they needed twice as
// much RAM as the machine may use, and the excess goes to swap: the thrash that governing is there
// to prevent. Here every command enters what it takes in JM_HOME/share/ledger.json before it starts.
// The next one starts with the jobs that still fit, or waits its turn, for a limited time.
//
// The decisions are rules.ShareJobs, ShareMB and LeaseLive, proved in proofs/JunkMaxxer/Share.lean
// for any number of commands in any order. The ledger counts what commands declare (jobs times MB
// per job); it does not measure or limit what they really use.
package share

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"junkmaxxer/internal/rules"
	"junkmaxxer/internal/store"
)

const (
	// EnvVar tells a governed command's own children that their RAM is already accounted for.
	EnvVar = "JM_SHARE"
	// DefaultWait is how long a command waits for room before it starts with its smallest count.
	DefaultWait = time.Minute
)

// How often a holder renews its entry, how long an entry of a dead holder counts, and how often a
// waiting command looks again. Variables only so that tests need not wait.
var (
	beatEvery = 5 * time.Second
	ttl       = 20 * time.Second
	lookEvery = 200 * time.Millisecond
)

// Entry is one command in the ledger, in order of arrival.
type Entry struct {
	Token   string    `json:"token"`
	PID     int       `json:"pid"`
	What    string    `json:"what"`
	Jobs    int       `json:"jobs"` // while waiting: how many it wants
	MB      int64     `json:"mb"`   // 0 while waiting
	Waiting bool      `json:"waiting,omitempty"`
	Since   time.Time `json:"since"`
	Beat    time.Time `json:"beat"`
}

// Ask is what a command needs.
type Ask struct {
	What     string
	Want     int   // jobs it would like
	Least    int   // the smallest count it accepts; Want when the count is not ours to change
	PerJobMB int64 // RAM per job
	BudgetMB int64 // RAM all commands together may take
	Wait     time.Duration
	// Note, if set, is told once when the command has to wait, and for what.
	Note func(string)
}

// Lease is what a command got. Release it when the command has ended.
type Lease struct {
	Jobs   int           // to run with now
	Waited time.Duration // for room
	Late   bool          // the wait ran out: it runs although it does not fit
	Nested bool          // it runs inside a governed command and uses that one's share

	home  string
	entry Entry
	stop  chan struct{}
	done  sync.WaitGroup
	once  sync.Once
}

func dir(home string) string  { return filepath.Join(home, "share") }
func path(home string) string { return filepath.Join(dir(home), "ledger.json") }

// Name is a short name of a command for the ledger. Arguments can hold secrets, so at most one
// plain word of them is kept.
func Name(argv []string) string {
	if len(argv) == 0 {
		return "?"
	}
	n := strings.TrimSuffix(filepath.Base(argv[0]), ".exe")
	if len(argv) > 1 && len(argv[1]) <= 12 && store.ValidName(argv[1]) {
		n += " " + argv[1]
	}
	return n
}

func load(home string) ([]Entry, error) {
	var b []byte
	err := store.Patiently(func() (err error) { // a reader can collide with a writer's rename
		b, err = os.ReadFile(path(home))
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var es []Entry
	if json.Unmarshal(b, &es) != nil {
		return nil, nil // damaged: holders write themselves in again with their next beat
	}
	return es, nil
}

func live(es []Entry, now time.Time) []Entry {
	var out []Entry
	for _, e := range es {
		// A beat far in the future is a clock that was set back, not a holder.
		if rules.LeaseLive(e.Beat.UnixMilli(), ttl.Milliseconds(), now.UnixMilli()) && e.Beat.Sub(now) < ttl {
			out = append(out, e)
		}
	}
	return out
}

// List is the commands that run or wait now.
func List(home string) ([]Entry, error) {
	es, err := load(home)
	return live(es, time.Now()), err
}

// change edits the ledger as one atomic step. Entries of dead holders are gone before fn sees it.
func change(home string, fn func(es []Entry, now time.Time) []Entry) error {
	if err := os.MkdirAll(dir(home), 0o700); err != nil {
		return err
	}
	l, err := store.Lock(filepath.Join(dir(home), "lock"))
	if err != nil {
		return err
	}
	defer l.Unlock()
	es, err := load(home)
	if err != nil {
		return err
	}
	now := time.Now()
	b, err := json.Marshal(fn(live(es, now), now))
	if err != nil {
		return err
	}
	if err := l.StillHeld(); err != nil {
		return err
	}
	return store.WriteFileAtomic(path(home), b, 0o600)
}

func find(es []Entry, token string) int {
	for i := range es {
		if es[i].Token == token {
			return i
		}
	}
	return -1
}

// decide is what the entry with this token may do now: the jobs it starts with (0: wait), the MB that
// the others hold, and who is before it: everything running, and what was waiting already.
func decide(es []Entry, token string, a Ask, start time.Time) (n, held int64, ahead []Entry) {
	me := find(es, token)
	if me < 0 {
		return 0, 0, nil // lost from a damaged ledger; the next write puts it back in line
	}
	first := true
	for k, e := range es {
		if k == me {
			continue
		}
		held += e.MB
		first = first && (k > me || !e.Waiting)
		if k < me || !e.Waiting {
			ahead = append(ahead, e)
		}
	}
	patient := time.Since(start) < a.Wait
	return rules.ShareJobs(held, a.BudgetMB, a.PerJobMB, int64(a.Want), int64(a.Least), first, patient), held, ahead
}

// Acquire enters a command into the ledger and returns once it may start. An error means that ctx
// ended, or that the ledger cannot be used; in the second case the caller runs as if it were alone,
// because bookkeeping must not stop work.
func Acquire(ctx context.Context, home string, a Ask) (*Lease, error) {
	if a.Want < 1 || a.BudgetMB <= 0 {
		return nil, errors.New("nothing to share: no jobs or no RAM budget")
	}
	a.Least = min(max(a.Least, 1), a.Want)
	if n, ok := inherited(home); ok {
		return &Lease{Jobs: max(min(a.Want, n), a.Least), Nested: true}, nil
	}
	token, err := store.RandHex(8)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	me := Entry{Token: token, PID: os.Getpid(), What: a.What, Jobs: a.Want, Waiting: true, Since: start.UTC()}
	l := &Lease{home: home, stop: make(chan struct{})}
	waited, written := false, time.Time{}
	for {
		// Looking needs no lock. Only a change does: getting in line, starting, or a waiting
		// entry's own beat. So a long line of waiting commands costs next to nothing.
		var ahead []Entry
		var n int64
		if !written.IsZero() {
			es, err := List(home)
			if err != nil {
				return nil, err
			}
			n, _, ahead = decide(es, token, a, start)
		}
		if n > 0 || time.Since(written) >= beatEvery {
			err := change(home, func(es []Entry, now time.Time) []Entry {
				i := find(es, token)
				if i < 0 {
					i, es = len(es), append(es, me)
				}
				var held int64
				if n, held, ahead = decide(es, token, a, start); n > 0 {
					me.Waiting, me.Jobs, me.MB = false, int(n), rules.ShareMB(a.BudgetMB, a.PerJobMB, n)
					l.Late = !rules.Admit(held, me.MB, a.BudgetMB)
				}
				me.Beat = now.UTC()
				es[i] = me
				return es
			})
			if err != nil {
				return nil, err
			}
			written = time.Now()
		}
		if !me.Waiting {
			break
		}
		if !waited && a.Note != nil {
			a.Note(fmt.Sprintf("waiting for RAM: %s. Starts when there is room, or after %s with %d job(s)", describe(ahead, a.BudgetMB), a.Wait, a.Least))
		}
		waited = true
		select {
		case <-ctx.Done():
			_ = drop(home, token)
			return nil, ctx.Err()
		case <-time.After(lookEvery):
		}
	}
	l.entry, l.Jobs = me, me.Jobs
	if waited {
		l.Waited = time.Since(start)
	}
	l.done.Add(1)
	go l.beat()
	return l, nil
}

func drop(home, token string) error {
	return change(home, func(es []Entry, _ time.Time) []Entry {
		if i := find(es, token); i >= 0 {
			es = append(es[:i], es[i+1:]...)
		}
		return es
	})
}

func describe(es []Entry, budget int64) string {
	var held int64
	var who []string
	for _, e := range es {
		held += e.MB
		s := fmt.Sprintf("%s (pid %d, %d MB)", e.What, e.PID, e.MB)
		if e.Waiting {
			s = fmt.Sprintf("%s (pid %d, waiting)", e.What, e.PID)
		}
		who = append(who, s)
	}
	return fmt.Sprintf("%d of %d MB are taken by %s", held, budget, strings.Join(who, ", "))
}

// inherited reports the share of the governed command this process runs inside, while it lasts.
// Waiting for that command to end would be waiting for ourselves.
func inherited(home string) (int, bool) {
	token, jobs, ok := strings.Cut(os.Getenv(EnvVar), ":")
	n, err := strconv.Atoi(jobs)
	if !ok || err != nil || n < 1 {
		return 0, false
	}
	es, err := List(home)
	return n, err == nil && find(es, token) >= 0
}

func (l *Lease) beat() {
	defer l.done.Done()
	tk := time.NewTicker(beatEvery)
	defer tk.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-tk.C:
			// A failed beat is made up for by the next one. An entry that is missing (the computer
			// slept, the file was damaged) is written in again: the command does run.
			_ = change(l.home, func(es []Entry, now time.Time) []Entry {
				l.entry.Beat = now.UTC()
				if i := find(es, l.entry.Token); i >= 0 {
					es[i] = l.entry
					return es
				}
				return append(es, l.entry)
			})
		}
	}
}

// Env is what the command's environment needs, so that governed commands inside it use its share.
func (l *Lease) Env() []string {
	if l == nil || l.Nested {
		return nil
	}
	return []string{fmt.Sprintf("%s=%s:%d", EnvVar, l.entry.Token, l.Jobs)}
}

// Release gives the share back. It may be called on nil and more than once.
func (l *Lease) Release() {
	if l == nil || l.Nested {
		return
	}
	l.once.Do(func() {
		close(l.stop)
		l.done.Wait()
		_ = drop(l.home, l.entry.Token)
	})
}
