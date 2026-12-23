package share

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"junkmaxxer/internal/store"
)

func quick(t *testing.T, beat, life time.Duration) string {
	t.Setenv(EnvVar, "")
	b, l, k := beatEvery, ttl, lookEvery
	beatEvery, ttl, lookEvery = beat, life, 5*time.Millisecond
	t.Cleanup(func() { beatEvery, ttl, lookEvery = b, l, k })
	return t.TempDir()
}

func get(t *testing.T, home string, a Ask) *Lease {
	t.Helper()
	l, err := Acquire(context.Background(), home, a)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Release)
	return l
}

func ask(want int, wait time.Duration) Ask {
	return Ask{What: "t", Want: want, PerJobMB: 512, BudgetMB: 2048, Wait: wait}
}

func TestTheSecondCommandGetsWhatIsLeft(t *testing.T) {
	home := quick(t, time.Second, time.Minute)
	a := get(t, home, ask(3, 0))
	b := get(t, home, ask(3, 0))
	if a.Jobs != 3 || b.Jobs != 1 || a.Late || b.Late {
		t.Fatalf("got %d and %d jobs (late %v %v), want 3 and 1", a.Jobs, b.Jobs, a.Late, b.Late)
	}
	c := get(t, home, ask(3, 30*time.Millisecond))
	if c.Jobs != 1 || !c.Late {
		t.Errorf("no room: got %d jobs, late %v; want its smallest count, late", c.Jobs, c.Late)
	}
	a.Release()
	b.Release()
	c.Release()
	c.Release()
	if es, err := List(home); err != nil || len(es) != 0 {
		t.Errorf("after everyone ended the ledger holds %v (%v)", es, err)
	}
}

func TestItWaitsForRoomInOrder(t *testing.T) {
	home := quick(t, time.Second, time.Minute)
	first := get(t, home, ask(4, 0))
	order := make(chan string, 2)
	var wg sync.WaitGroup
	start := func(name string, want int) {
		wg.Add(1)
		waits := make(chan struct{})
		go func() {
			defer wg.Done()
			a := ask(want, time.Minute)
			a.Least = want
			a.Note = func(string) { close(waits) }
			l, err := Acquire(context.Background(), home, a)
			if err != nil || l.Jobs != want || l.Late || l.Waited == 0 {
				t.Errorf("%s: %+v %v", name, l, err)
				order <- name + " failed"
				return
			}
			order <- name
			time.Sleep(20 * time.Millisecond)
			l.Release()
		}()
		<-waits
	}
	start("big", 4)
	start("small", 1)
	first.Release()
	wg.Wait()
	if a, b := <-order, <-order; a != "big" || b != "small" {
		t.Errorf("started %s then %s: the small one overtook", a, b)
	}
}

// Many commands start and end at once. At no moment may the ledger promise more than the budget.
func TestManyAtOnceStayInsideTheBudget(t *testing.T) {
	home := quick(t, 500*time.Millisecond, time.Minute)
	var mu sync.Mutex
	held, most, runs := 0, 0, 0
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 4 {
				l, err := Acquire(context.Background(), home, ask(1+i%4, time.Minute))
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				held += l.Jobs * 512
				most, runs = max(most, held), runs+1
				mu.Unlock()
				time.Sleep(3 * time.Millisecond)
				mu.Lock()
				held -= l.Jobs * 512
				mu.Unlock()
				l.Release()
			}
		}()
	}
	wg.Wait()
	if most > 2048 || most < 1024 || runs != 32 {
		t.Errorf("at most %d MB of 2048 held at once over %d runs", most, runs)
	}
}

func TestADeadHolderIsForgottenAndALiveOneIsNot(t *testing.T) {
	home := quick(t, 40*time.Millisecond, 2*time.Second)
	dead := get(t, home, ask(4, 0))
	close(dead.stop) // killed: no more beats, no release
	dead.done.Wait()
	dead.once.Do(func() {})
	l := get(t, home, ask(4, time.Minute))
	if l.Jobs != 4 || l.Late || l.Waited < time.Second {
		t.Fatalf("after a crash: %d jobs, late %v, waited %s", l.Jobs, l.Late, l.Waited)
	}
	time.Sleep(3 * ttl / 2)
	if es, _ := List(home); len(es) != 1 {
		t.Errorf("a running command fell out of the ledger: %v", es)
	}
	// The ledger is lost or damaged while the command runs: it writes itself in again.
	if err := os.WriteFile(filepath.Join(home, "share", "ledger.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if es, _ := List(home); len(es) == 1 && es[0].MB == 2048 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the holder never came back into the ledger")
		}
	}
}

// jm exec -- make, where make calls jm exec: waiting for the outer one would never end.
func TestACommandInsideAnotherUsesItsShare(t *testing.T) {
	home := quick(t, time.Second, time.Minute)
	outer := get(t, home, ask(4, 0))
	env := outer.Env()
	if len(env) != 1 {
		t.Fatalf("env %v", env)
	}
	t.Setenv(EnvVar, env[0][len(EnvVar)+1:])
	in := get(t, home, ask(8, time.Hour))
	if !in.Nested || in.Jobs != 4 || PerJobMB(home) != 512 {
		t.Errorf("inner: %+v", in)
	}
	// And one inside that one.
	t.Setenv(EnvVar, in.Env()[0][len(EnvVar)+1:])
	deep := get(t, home, ask(4, time.Hour))
	if !deep.Nested || deep.Jobs != 4 || deep.Late {
		t.Errorf("two levels down: %+v", deep)
	}
	deep.Release()
	t.Setenv(EnvVar, env[0][len(EnvVar)+1:])
	in.Release()
	if es, _ := List(home); len(es) != 1 {
		t.Errorf("the inner command changed the ledger: %v", es)
	}
	outer.Release()
	if left, _ := filepath.Glob(filepath.Join(home, "share", "in-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if after := get(t, home, ask(2, 0)); after.Nested {
		t.Error("the outer command has ended, so its share is gone")
	}
}

func TestGivingUpLeavesTheLine(t *testing.T) {
	home := quick(t, time.Second, time.Minute)
	get(t, home, ask(4, 0))
	ctx, cancel := context.WithCancel(context.Background())
	a := ask(4, time.Hour)
	a.Note = func(string) { cancel() }
	if _, err := Acquire(ctx, home, a); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if es, _ := List(home); len(es) != 1 {
		t.Errorf("the one that gave up is still in line: %v", es)
	}
}

func TestNameKeepsArgumentsOut(t *testing.T) {
	for want, argv := range map[string][]string{
		"go test": {filepath.Join("x", "go.exe"), "test", "./..."},
		"curl":    {"curl", "-H", "Authorization: secret"},
		"tool":    {"tool", "0123456789abcdef0123"},
		"?":       nil,
	} {
		if got := Name(argv); got != want {
			t.Errorf("Name(%q) = %q, want %q", argv, got, want)
		}
	}
}

func TestInnerCommandsTogetherStayInsideTheOuterShare(t *testing.T) {
	home := quick(t, time.Second, time.Minute)
	outer := get(t, home, ask(4, 0)) // the whole budget
	t.Setenv(EnvVar, outer.JobEnv()[0][len(EnvVar)+1:])
	for range 4 { // four jobs of a jm run, each with a jm exec in it
		if l := get(t, home, ask(4, 0)); l.Jobs != 1 || l.Late {
			t.Errorf("a job of the outer command got %d jobs, late %v", l.Jobs, l.Late)
		}
	}
	if l := get(t, home, ask(4, 0)); !l.Late {
		t.Error("a fifth one fitted into a share of four")
	}
}

func TestAnInnerCommandWithBiggerJobsStaysInsideTheClaim(t *testing.T) {
	home := quick(t, time.Second, time.Minute)
	a := ask(4, 0)
	a.PerJobMB = 128
	t.Setenv(EnvVar, get(t, home, a).Env()[0][len(EnvVar)+1:])
	if mb := get(t, home, ask(4, 0)).Jobs * 512; mb > 512 {
		t.Errorf("%d MB of jobs inside a claim of 512 MB", mb)
	}
}

func TestNoLedgerIsLeftBehind(t *testing.T) {
	home := quick(t, 20*time.Millisecond, time.Minute)
	outer := get(t, home, ask(4, 0))
	t.Setenv(EnvVar, outer.Env()[0][len(EnvVar)+1:])
	in := get(t, home, ask(1, 0))
	outer.Release()
	time.Sleep(100 * time.Millisecond) // the inner one goes on
	in.Release()
	killed := filepath.Join(home, "share", "in-0123456789abcdef.json")
	if err := os.WriteFile(killed, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * sweepAge)
	if err := os.Chtimes(killed, old, old); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvVar, "")
	get(t, home, ask(1, 0)).Release()
	if left, _ := filepath.Glob(filepath.Join(home, "share", "in-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestAMadeUpShareIsIgnored(t *testing.T) {
	home := quick(t, time.Second, time.Minute)
	for _, v := range []string{"x", "../../a:b:1:1:1", ":0123456789abcdef:4:2048:512", "::4:2048:512", ":0123456789abcdef:0:0:0"} {
		t.Setenv(EnvVar, v)
		if l := get(t, home, ask(1, 0)); l.Nested {
			t.Errorf("%q was believed", v)
		}
	}
}

func TestALeftBehindLockDoesNotForgetRunningCommands(t *testing.T) {
	if ttl <= store.LockStaleAge+beatEvery {
		t.Errorf("entries expire after %s, but a lock left behind can keep a holder from renewing for %s", ttl, store.LockStaleAge+beatEvery)
	}
}

func TestASmallOneThatFitsDoesNotOvertake(t *testing.T) {
	home := quick(t, time.Second, time.Minute)
	get(t, home, ask(3, 0)) // one job of room is left
	big := ask(4, time.Minute)
	big.Least = 4
	waits, ended := make(chan struct{}), make(chan struct{})
	big.Note = func(string) { close(waits) }
	ctx, cancel := context.WithCancel(context.Background())
	go func() { defer close(ended); l, _ := Acquire(ctx, home, big); l.Release() }()
	defer func() { cancel(); <-ended }()
	<-waits
	if l := get(t, home, ask(1, 500*time.Millisecond)); l.Waited < 500*time.Millisecond {
		t.Errorf("the small one started after %s, before the big one that was first", l.Waited)
	}
}

func TestAHolderWritesItselfBack(t *testing.T) {
	home := quick(t, 40*time.Millisecond, time.Minute)
	get(t, home, ask(4, 0))
	led := machine(home)
	for _, damage := range []string{"[]", "{"} {
		k, err := store.Lock(led.lock()) // so that no beat is half-way
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(led.path(), []byte(damage), 0o600); err != nil {
			t.Fatal(err)
		}
		k.Unlock()
		ok := false
		for end := time.Now().Add(20 * time.Second); !ok && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			es, _ := List(home)
			ok = len(es) == 1
		}
		if !ok {
			t.Fatalf("after %q the holder never came back", damage)
		}
	}
}

func TestABeatFromTheFutureIsNoHolder(t *testing.T) {
	now := time.Now()
	if got := live([]Entry{{Token: "a", Beat: now.Add(2 * ttl)}, {Token: "b", Beat: now}}, now); len(got) != 1 || got[0].Token != "b" {
		t.Errorf("%v", got)
	}
}

func TestAReaderDoesNotKeepAFinishedInnerCommandInTheLedger(t *testing.T) {
	home := quick(t, time.Hour, time.Minute)
	outer := get(t, home, ask(4, 0))
	t.Setenv(EnvVar, outer.Env()[0][len(EnvVar)+1:])
	in := get(t, home, ask(4, 0))
	f, err := os.Open(in.in.path())
	if err != nil {
		t.Fatal(err)
	}
	go func() { time.Sleep(100 * time.Millisecond); f.Close() }()
	in.Release()
	if es, err := in.in.list(); err != nil || len(es) != 0 {
		t.Errorf("still in the ledger: %+v %v", es, err)
	}
}
