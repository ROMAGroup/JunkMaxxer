package once

import (
	"context"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func quick(t *testing.T) Book {
	t.Helper()
	b, l, tt := beatEvery, lookEvery, ttl
	beatEvery, lookEvery, ttl = 20*time.Millisecond, 2*time.Millisecond, 3*time.Second
	t.Cleanup(func() { beatEvery, lookEvery, ttl = b, l, tt })
	return Open(t.TempDir())
}

func begin(t *testing.T, b Book, a Ask) *Turn {
	t.Helper()
	if a.MaxAge == 0 {
		a.MaxAge = time.Hour
	}
	turn, err := b.Begin(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { end(turn) })
	return turn
}

// end gives a turn up. Whoever does not end one holds up all who ask for the same check.
func end(turn *Turn) { _, _, _ = turn.Finish(Result{}, nil) }

// run does one whole turn that has to run, and ends with the given status.
func run(t *testing.T, b Book, a Ask, exit int) (kept, shaky bool) {
	t.Helper()
	turn := begin(t, b, a)
	if turn.Got != nil {
		t.Fatalf("did not run; it got %+v", turn.Got)
	}
	kept, shaky, err := turn.Finish(Result{Exit: exit, WallSec: 2, Tail: []string{"out"}}, &a.Print)
	if err != nil {
		t.Fatal(err)
	}
	return kept, shaky
}

var k1 = Ask{Print: Print{Key: "k1", What: "w", Files: "f1"}}

func TestAPassIsReusedAndAFailureIsNot(t *testing.T) {
	b := quick(t)
	if kept, _ := run(t, b, k1, 1); kept {
		t.Error("a failure went on record")
	}
	other := Ask{Print: Print{Key: "k2", What: "w", Files: "f2"}}
	if kept, _ := run(t, b, other, 0); !kept {
		t.Error("a pass did not go on record")
	}
	got := begin(t, b, other)
	if got.Got == nil || got.Shared || got.Got.Exit != 0 || got.Got.Tail[0] != "out" {
		t.Fatalf("%+v", got)
	}
	again := begin(t, b, k1)
	defer end(again)
	if again.Got != nil {
		t.Error("a failure was reused")
	} else if !strings.Contains(again.Why, "files") {
		t.Errorf("why: %q", again.Why)
	}
	s, err := b.Stats()
	if err != nil || s.Ran != 2 || s.Reused != 1 || s.SavedSec != 2 {
		t.Errorf("%+v, %v", s, err)
	}
}

func TestWhatIsNeverReused(t *testing.T) {
	b := quick(t)
	run(t, b, k1, 0)
	fresh := k1
	fresh.Fresh = true
	if turn := begin(t, b, fresh); turn.Got != nil {
		t.Error("-fresh was answered from the record")
	} else {
		end(turn)
	}
	old := k1
	old.MaxAge = time.Nanosecond
	if turn := begin(t, b, old); turn.Got != nil {
		t.Error("a pass that is too old was reused")
	} else {
		end(turn)
	}
	// A pass from the future: somebody set the clock back.
	if err := change(b, "k1", func(e *entry) { e.Pass.At = time.Now().Add(time.Hour) }); err != nil {
		t.Fatal(err)
	}
	if turn := begin(t, b, k1); turn.Got != nil {
		t.Error("a pass from the future was reused")
	}
}

func TestBothAnswersOnTheSameFilesAreNotTrusted(t *testing.T) {
	for name, exits := range map[string][2]int{"pass, then fail": {0, 1}, "fail, then pass": {1, 0}} {
		t.Run(name, func(t *testing.T) {
			b := quick(t)
			a := k1
			a.Fresh = true
			run(t, b, a, exits[0])
			if kept, shaky := run(t, b, a, exits[1]); kept || !shaky {
				t.Errorf("kept %v, shaky %v", kept, shaky)
			}
			if turn := begin(t, b, k1); turn.Got != nil || !turn.Shaky {
				t.Errorf("reused a check that gave both answers: %+v", turn)
			}
		})
	}
}

// Somebody saves a file while the check runs: nobody can say which files it saw.
func TestFilesThatChangeDuringTheRun(t *testing.T) {
	b := quick(t)
	turn := begin(t, b, k1)
	waiting := make(chan *Turn)
	go func() {
		w, _ := b.Begin(context.Background(), Ask{Print: k1.Print, MaxAge: time.Hour})
		waiting <- w
	}()
	time.Sleep(30 * time.Millisecond)
	if kept, _, err := turn.Finish(Result{Exit: 0}, &Print{Key: "other"}); kept || err != nil {
		t.Errorf("kept %v, %v", kept, err)
	}
	w := <-waiting
	defer end(w)
	if w == nil || w.Got != nil {
		t.Errorf("the one who waited took a result about other files: %+v", w)
	}
}

// The point of the package: many ask, one runs, all get its answer, also when it is a failure.
func TestManyAskOneRuns(t *testing.T) {
	for _, exit := range []int{0, 7} {
		b := quick(t)
		ttl = time.Minute // nobody dies here: a second run would be a mistake, not a slow machine
		var ran, shared atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 12 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				turn, err := b.Begin(context.Background(), Ask{Print: k1.Print, MaxAge: time.Hour})
				if err != nil {
					t.Error(err)
					return
				}
				if turn.Got == nil {
					ran.Add(1)
					time.Sleep(300 * time.Millisecond) // longer than all need to arrive
					if _, _, err := turn.Finish(Result{Exit: exit}, &k1.Print); err != nil {
						t.Error(err)
					}
					return
				}
				if turn.Got.Exit != exit {
					t.Errorf("got exit %d, the run had %d", turn.Got.Exit, exit)
				}
				shared.Add(1)
			}()
		}
		close(start)
		wg.Wait()
		// On a slow machine one can arrive after the end; it then runs a failed check itself.
		if ran.Load()+shared.Load() != 12 || ran.Load() > 3 || exit == 0 && ran.Load() != 1 {
			t.Errorf("exit %d: %d ran, %d were given the result", exit, ran.Load(), shared.Load())
		}
	}
}

func TestARunnerThatDiedIsReplaced(t *testing.T) {
	b := quick(t)
	dead := runner{"0123", 1, time.Now().Add(-ttl).UTC()}
	if err := change(b, "k1", func(e *entry) { e.Runner = &dead }); err != nil {
		t.Fatal(err)
	}
	if turn := begin(t, b, k1); turn.Got != nil {
		t.Errorf("%+v", turn.Got)
	}
	// One whose beat lies far in the future: the clock was set back. It must not hold everybody up.
	if err := change(b, "k3", func(e *entry) { e.Runner = &runner{"0123", 1, time.Now().Add(24 * time.Hour).UTC()} }); err != nil {
		t.Fatal(err)
	}
	soon, stop3 := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop3()
	if turn, err := b.Begin(soon, Ask{Print: Print{Key: "k3"}, MaxAge: time.Hour}); err != nil {
		t.Errorf("waited for a runner from the future: %v", err)
	} else {
		end(turn)
	}
	// One that beats is waited for, until the caller gives up.
	if err := change(b, "k2", func(e *entry) { e.Runner = &runner{"0123", 1, time.Now().UTC()} }); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	noted := 0
	_, err := b.Begin(ctx, Ask{Print: Print{Key: "k2"}, MaxAge: time.Hour, Note: func(string) { noted++ }})
	if err == nil || noted != 1 {
		t.Errorf("did not wait for a live runner: %v, told %d time(s)", err, noted)
	}
}

// The wait can be long. If the files changed meanwhile, the other run was about other files.
func TestFilesThatChangeDuringTheWait(t *testing.T) {
	b := quick(t)
	turn := begin(t, b, k1)
	waiting := make(chan *Turn)
	go func() {
		w, err := b.Begin(context.Background(), Ask{Print: k1.Print, MaxAge: time.Hour,
			Again: func() (Print, error) { return Print{Key: "k9", What: "w"}, nil }})
		if err != nil {
			t.Error(err)
		}
		waiting <- w
	}()
	time.Sleep(30 * time.Millisecond)
	if _, _, err := turn.Finish(Result{Exit: 0}, &k1.Print); err != nil {
		t.Error(err)
	}
	w := <-waiting
	defer end(w)
	if w == nil || w.Got != nil || w.Print().Key != "k9" {
		t.Errorf("took a result about the files as they were before: %+v", w)
	}
}

// A run asked for with -fresh goes on beside another one, and neither takes the other's place.
func TestTwoRunsBesideEachOther(t *testing.T) {
	b := quick(t)
	begin(t, b, k1)
	fresh := k1
	fresh.Fresh = true
	second := begin(t, b, fresh)
	time.Sleep(5 * beatEvery)
	if e, err := b.read("k1"); err != nil || e.Runner == nil || e.Runner.Token != second.token {
		t.Errorf("the first one's beat took the place: %+v, %v", e.Runner, err)
	}
}

func TestTheEndOfOneRunLeavesTheOther(t *testing.T) {
	b := quick(t)
	beatEvery = time.Hour // a beat would write the second one in again
	first := begin(t, b, k1)
	fresh := k1
	fresh.Fresh = true
	second := begin(t, b, fresh)
	if _, _, err := first.Finish(Result{Exit: 0}, &k1.Print); err != nil {
		t.Fatal(err)
	}
	if e, err := b.read("k1"); err != nil || e.Runner == nil || e.Runner.Token != second.token {
		t.Errorf("the first one's end removed the second: %+v, %v", e.Runner, err)
	}
}

// The run it waited for ended without a result. Its own run is about the files as they are now.
func TestItsOwnRunAfterAWait(t *testing.T) {
	b := quick(t)
	first := begin(t, b, k1)
	waiting := make(chan *Turn)
	asked := make(chan bool, 1)
	go func() {
		w, err := b.Begin(context.Background(), Ask{Print: k1.Print, MaxAge: time.Hour, Note: func(string) { asked <- true },
			Again: func() (Print, error) { return Print{Key: "k9", What: "w"}, nil }})
		if err != nil {
			t.Error(err)
		}
		waiting <- w
	}()
	<-asked
	end(first)
	w := <-waiting
	defer end(w)
	if w == nil || w.Got != nil || w.Print().Key != "k9" {
		t.Errorf("runs for the files as they were before the wait: %+v", w)
	}
}

// Something writes into the project all the time. After a wait the check must still start.
func TestFilesThatKeepChangingAfterAWait(t *testing.T) {
	b := quick(t)
	first := begin(t, b, k1)
	var looks atomic.Int64
	asked, got := make(chan bool, 1), make(chan *Turn, 1)
	go func() {
		w, err := b.Begin(context.Background(), Ask{Print: k1.Print, MaxAge: time.Hour, Note: func(string) { asked <- true },
			Again: func() (Print, error) {
				n := min(looks.Add(1), 50) // ends one day, so that a mistake fails instead of hanging
				return Print{Key: "n" + strconv.FormatInt(n, 10), What: "w"}, nil
			}})
		if err != nil {
			t.Error(err)
		}
		got <- w
	}()
	<-asked
	end(first)
	w := <-got
	defer end(w)
	if n := looks.Load(); n != 1 {
		t.Errorf("looked %d times before it ran", n)
	}
}

// Waiting for one run, it finds the pass of another. That is an answer after a wait too.
func TestAnotherPassDuringTheWait(t *testing.T) {
	b := quick(t)
	first := begin(t, b, k1)
	fresh := k1
	fresh.Fresh = true
	begin(t, b, fresh) // goes on, and is the one that is waited for
	waiting := make(chan *Turn)
	asked := make(chan bool, 1)
	go func() {
		w, err := b.Begin(context.Background(), Ask{Print: k1.Print, MaxAge: time.Hour, Note: func(string) { asked <- true },
			Again: func() (Print, error) { return Print{Key: "k9", What: "w"}, nil }})
		if err != nil {
			t.Error(err)
		}
		waiting <- w
	}()
	<-asked
	if _, _, err := first.Finish(Result{Exit: 0}, &k1.Print); err != nil {
		t.Error(err)
	}
	w := <-waiting
	defer end(w)
	if w == nil || w.Got != nil {
		t.Errorf("its files changed while it waited, and it got a result: %+v", w)
	}
}

func TestARunWithoutAResult(t *testing.T) {
	b := quick(t)
	turn := begin(t, b, k1)
	if kept, _, err := turn.Finish(Result{Exit: 0}, nil); kept || err != nil {
		t.Errorf("kept %v, %v", kept, err)
	}
	if next := begin(t, b, k1); next.Got != nil {
		t.Error("a run that was stopped counted as a pass")
	}
	var none *Turn
	if _, _, err := none.Finish(Result{}, nil); err != nil {
		t.Error(err)
	}
}

func TestDamagedAndClearedRecords(t *testing.T) {
	b := quick(t)
	run(t, b, k1, 0)
	if err := os.WriteFile(b.path("k1"), []byte(`{"pass":`), 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, b, k1, 0) // runs, instead of failing or answering
	live := begin(t, b, Ask{Print: Print{Key: "live"}})
	if n, err := b.Clear(); err != nil || n != 1 { // the note "last-w" is no result
		t.Errorf("cleared %d, %v", n, err)
	}
	if e, _ := b.read("live"); e.Runner == nil {
		t.Error("a running check lost its place")
	}
	end(live)
	if turn := begin(t, b, k1); turn.Got != nil {
		t.Error("a cleared result was reused")
	}
}

func TestOldRecordsGo(t *testing.T) {
	b := quick(t)
	run(t, b, k1, 0)
	old := time.Now().Add(-LongestAge - time.Hour)
	if err := os.Chtimes(b.path("k1"), old, old); err != nil {
		t.Fatal(err)
	}
	run(t, b, Ask{Print: Print{Key: "k2", What: "v"}}, 0)
	if _, err := os.Stat(b.path("k1")); err == nil {
		t.Error("a record older than any pass may be is still there")
	}
}

func TestTheKeptOutputIsSmall(t *testing.T) {
	got := clip([]string{"first", strings.Repeat("x", tailBytes), "last"})
	if len(got) != 1 || got[0] != "last" {
		t.Errorf("%d lines kept", len(got))
	}
}

// What judges or measures must always run.
func TestTheJudgesDoNotUseIt(t *testing.T) {
	for _, dir := range []string{"gate", "grade", "judge", "lab", "bench", "tune", "exam", "hwtest", "evolve", "daemon"} {
		files, _ := filepath.Glob(filepath.Join("..", dir, "*.go"))
		if len(files) == 0 {
			t.Errorf("no package %s", dir)
		}
		for _, f := range files {
			p, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, im := range p.Imports {
				if im.Path.Value == `"junkmaxxer/internal/once"` {
					t.Errorf("%s answers from earlier results", f)
				}
			}
		}
	}
}
