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
// for any number of commands in any order. A governed command that starts governed commands itself
// has a ledger of its own for them, whose budget is what it claimed: the same rule, one level down.
//
// The ledger counts what commands declare (jobs times MB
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
	// Longer than a lock left behind by a killed process keeps the holders from renewing.
	ttl       = store.LockStaleAge + 3*beatEvery
	lookEvery = 200 * time.Millisecond
	sweepAge  = time.Hour // far longer than a live one goes without a beat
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
	Nested bool          // it runs inside a governed command and uses a part of that one's share

	in    ledger
	perMB int64 // RAM per job
	entry Entry
	stop  chan struct{}
	done  sync.WaitGroup
	once  sync.Once
}

// ledger is one budget with those who take from it: the machine's ("" is its name), or that of a
// running command, named by its token.
type ledger struct{ dir, name string }

func machine(home string) ledger { return ledger{filepath.Join(home, "share"), ""} }

func (l ledger) path() string {
	if l.name == "" {
		return filepath.Join(l.dir, "ledger.json")
	}
	return filepath.Join(l.dir, "in-"+l.name+".json")
}

func (l ledger) lock() string {
	if l.name == "" {
		return filepath.Join(l.dir, "lock")
	}
	return filepath.Join(l.dir, "in-"+l.name+".lock")
}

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

func load(led ledger) ([]Entry, error) {
	var b []byte
	err := store.Patiently(func() (err error) { // a reader can collide with a writer's rename
		b, err = os.ReadFile(led.path())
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
func List(home string) ([]Entry, error) { return machine(home).list() }

func (led ledger) list() ([]Entry, error) {
	es, err := load(led)
	return live(es, time.Now()), err
}

// change edits the ledger as one atomic step. Entries of dead holders are gone before fn sees it.
func change(led ledger, fn func(es []Entry, now time.Time) []Entry) error {
	if err := os.MkdirAll(led.dir, 0o700); err != nil {
		return err
	}
	l, err := store.Lock(led.lock())
	if err != nil {
		return err
	}
	defer l.Unlock()
	es, err := load(led)
	if err != nil {
		return err
	}
	now := time.Now()
	es = fn(live(es, now), now)
	b, err := json.Marshal(es)
	if err != nil {
		return err
	}
	if err := l.StillHeld(); err != nil {
		return err
	}
	if len(es) == 0 && led.name != "" { // the command it belongs to may have ended before
		if err := store.Patiently(func() error { return os.Remove(led.path()) }); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return store.WriteFileAtomic(led.path(), b, 0o600)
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
	led := machine(home)
	in, nested := inherited(home)
	if nested {
		led, a.BudgetMB = ledger{led.dir, in.token}, in.mb
		if a.Least < a.Want { // else the count is not ours to change
			a.Want = min(a.Want, in.jobs)
			if a.PerJobMB > 0 { // it was planned from the machine's budget, not from this one
				a.Want = min(a.Want, int(max(1, in.mb/a.PerJobMB)))
			}
			a.Least = min(a.Least, a.Want)
		}
	}
	token, err := store.RandHex(8)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	me := Entry{Token: token, PID: os.Getpid(), What: a.What, Jobs: a.Want, Waiting: true, Since: start.UTC()}
	l := &Lease{in: led, perMB: a.PerJobMB, Nested: nested, stop: make(chan struct{})}
	waited, written := false, time.Time{}
	for {
		// Looking needs no lock. Only a change does: getting in line, starting, or a waiting
		// entry's own beat. So a long line of waiting commands costs next to nothing.
		var ahead []Entry
		var n int64
		if !written.IsZero() {
			es, err := led.list()
			if err != nil {
				_ = drop(led, token) // or it would keep the others waiting
				return nil, err
			}
			n, _, ahead = decide(es, token, a, start)
		}
		if n > 0 || time.Since(written) >= beatEvery {
			err := change(led, func(es []Entry, now time.Time) []Entry {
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
				if !written.IsZero() {
					_ = drop(led, token)
				}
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
			_ = drop(led, token)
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

func drop(led ledger, token string) error {
	return change(led, func(es []Entry, _ time.Time) []Entry {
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

// claim is the share that a governed command passes to what it starts.
type claim struct {
	parent, token string // the ledger it stands in, and its name there
	jobs          int
	mb, perMB     int64
}

func (c claim) String() string {
	return fmt.Sprintf("%s:%s:%d:%d:%d", c.parent, c.token, c.jobs, c.mb, c.perMB)
}

func isToken(s string) bool {
	return len(s) == 16 && strings.Trim(s, "0123456789abcdef") == ""
}

// inherited reports the share of the governed command this process runs inside, while it lasts.
// Waiting for that command to end would be waiting for ourselves.
func inherited(home string) (c claim, ok bool) {
	f := strings.Split(os.Getenv(EnvVar), ":")
	if len(f) != 5 || f[0] != "" && !isToken(f[0]) || !isToken(f[1]) {
		return c, false
	}
	jobs, e1 := strconv.Atoi(f[2])
	mb, e2 := strconv.ParseInt(f[3], 10, 64)
	per, e3 := strconv.ParseInt(f[4], 10, 64)
	if e1 != nil || e2 != nil || e3 != nil || jobs < 1 || mb < 1 || per < 1 {
		return c, false
	}
	es, err := ledger{machine(home).dir, f[0]}.list()
	return claim{f[0], f[1], jobs, mb, per}, err == nil && find(es, f[1]) >= 0
}

// PerJobMB is the RAM per job that the governed command around this process declared, 0 if there
// is none. It knows its jobs better than a default does.
func PerJobMB(home string) int64 {
	if c, ok := inherited(home); ok {
		return c.perMB
	}
	return 0
}

// sweep removes the ledgers inside commands that were killed. The others are removed by the last
// one in them.
func sweep(dir string) {
	old, _ := filepath.Glob(filepath.Join(dir, "in-*"))
	for _, p := range old {
		if st, err := os.Stat(p); err == nil && time.Since(st.ModTime()) > sweepAge {
			_ = os.Remove(p)
		}
	}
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
			_ = change(l.in, func(es []Entry, now time.Time) []Entry {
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
	if l == nil {
		return nil
	}
	return l.env(l.Jobs)
}

// JobEnv is Env for one of its jobs: several run side by side, so each gets one job of the share.
func (l *Lease) JobEnv() []string {
	if l == nil {
		return nil
	}
	return l.env(1)
}

func (l *Lease) env(jobs int) []string {
	return []string{EnvVar + "=" + claim{l.in.name, l.entry.Token, jobs, l.entry.MB, l.perMB}.String()}
}

// Release gives the share back. It may be called on nil and more than once.
func (l *Lease) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		close(l.stop)
		l.done.Wait()
		_ = drop(l.in, l.entry.Token)
		sweep(l.in.dir)
	})
}
