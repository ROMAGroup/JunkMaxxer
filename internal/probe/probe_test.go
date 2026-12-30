package probe

import (
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"os"
	"testing"
	"time"
)

// These tests use tiny sizes: they check the probes work and clean up, not what the hardware does.

func TestFillIsIncompressibleAndDeterministic(t *testing.T) {
	a, b := make([]byte, 4099), make([]byte, 4099)
	Fill(a, 7)
	Fill(b, 7)
	zeros := 0
	for i := range a {
		if a[i] != b[i] {
			t.Fatal("Fill is not deterministic")
		}
		if a[i] == 0 {
			zeros++
		}
	}
	if zeros > len(a)/20 {
		t.Fatalf("%d zero bytes of %d: not incompressible", zeros, len(a))
	}
}

func TestCPUScale(t *testing.T) {
	r := CPUScale(30 * time.Millisecond)
	if r.SingleMBs <= 0 || r.AllMBs <= 0 || r.Threads < 1 || r.Scaling <= 0 {
		t.Fatalf("%+v", r)
	}
}

func TestSustain(t *testing.T) {
	// A busy shared runner can stall for hundreds of ms, so ask for many samples and need few.
	r := Sustain(600*time.Millisecond, 20*time.Millisecond, 2)
	if len(r.Samples) < 2 || r.FirstMBs <= 0 || r.LastMBs <= 0 {
		t.Fatalf("%+v", r)
	}
	if one := Sustain(20*time.Millisecond, time.Hour, 1); len(one.Samples) != 1 {
		t.Fatalf("an interval longer than the run should give one sample, got %d", len(one.Samples))
	}
}

func TestMemory(t *testing.T) {
	r, err := Memory(2)
	if err != nil || r.SeqGBs <= 0 || r.RandomNs <= 0 || r.SeqNs <= 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := Memory(0); err == nil {
		t.Fatal("0 MB accepted")
	}
}

func TestDiskCleansUp(t *testing.T) {
	dir := t.TempDir()
	r, err := Disk(dir, 2, 3)
	if err != nil || r.WriteMBs <= 0 || r.ReadCachedMBs <= 0 || r.FsyncMedianMs < 0 || r.Hint == "" {
		t.Fatalf("%+v %v", r, err)
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 0 {
		t.Fatalf("probe left %d file(s) behind", len(left))
	}
	if _, err := Disk(dir, 0, 1); err == nil {
		t.Fatal("0 MB accepted")
	}
	if _, err := Disk(dir+"-missing", 1, 1); err == nil {
		t.Fatal("missing directory accepted")
	}
}

func TestRatesStayFiniteOnACoarseClock(t *testing.T) {
	if got := secs(0); got != 0.001 {
		t.Fatalf("secs(0) = %v, want the 1 ms floor", got)
	}
	if got := secs(2 * time.Second); got != 2 {
		t.Fatalf("secs(2s) = %v", got)
	}
	r, err := Disk(t.TempDir(), 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := json.Marshal(r); err != nil {
		t.Fatalf("disk result must encode as JSON: %v (%+v)", err, r)
	}
}

// fakeClock runs in simulated time and shows the time of its last step, as Windows does. Steps come
// at uneven intervals between lo and hi; lo = hi = 0 is a clock without steps.
type fakeClock struct {
	rnd           *rand.Rand
	at, shown, to time.Duration
	lo, hi        time.Duration
}

func (c *fakeClock) pass(d time.Duration) {
	c.at += d
	if c.hi == 0 {
		c.shown = c.at
		return
	}
	for c.at >= c.to {
		c.shown = c.to
		c.to += c.lo + time.Duration(c.rnd.Int64N(int64(c.hi-c.lo)+1))
	}
}

func (c *fakeClock) now() time.Time {
	c.pass(50 * time.Nanosecond) // reading the clock takes time too
	return time.Unix(1000, 0).Add(c.shown)
}

func TestSyncTimesOnAClockWithSteps(t *testing.T) {
	const us = time.Microsecond
	for _, tc := range []struct {
		name          string
		write, lo, hi time.Duration
		off           float64 // largest error allowed, as a share of the true time
	}{
		{"second computer, 2026-12-29", 550 * us, 300 * us, 10000 * us, 0.06},
		{"steps of 1.5 ms", 550 * us, 1500 * us, 1500 * us, 0.06},
		{"steps of 15.6 ms", 550 * us, 15600 * us, 15600 * us, 0.04},
		{"very fast disk", 20 * us, 15600 * us, 15600 * us, 0.01},
		{"slower than the step", 4000 * us, 1500 * us, 1500 * us, 0.15},
		{"slow disk", 30000 * us, 1500 * us, 1500 * us, 0.06},
	} {
		for seed := range uint64(200) {
			c := &fakeClock{rnd: rand.New(rand.NewPCG(seed, 1)), lo: tc.lo, hi: tc.hi}
			c.pass(time.Duration(c.rnd.Int64N(int64(20 * time.Millisecond)))) // start anywhere in a step
			got, err := syncTimes(c.now, func() error { c.pass(tc.write); return nil }, 3)
			if err != nil || len(got) != 3 {
				t.Fatalf("%s: %v %v", tc.name, got, err)
			}
			want := float64(tc.write) / float64(time.Millisecond)
			for _, ms := range got {
				if math.Abs(ms-want) > tc.off*want {
					t.Fatalf("%s, seed %d: a write takes %v ms, read as %v", tc.name, seed, want, got)
				}
			}
		}
	}
}

func TestSyncTimesOnAFineClockTimesEachWrite(t *testing.T) {
	c := &fakeClock{}
	writes := 0
	got, err := syncTimes(c.now, func() error {
		writes++
		c.pass(time.Duration(writes) * time.Millisecond)
		return nil
	}, 4)
	if err != nil || writes != 4 || len(got) != 4 {
		t.Fatalf("%d writes, %v %v", writes, got, err)
	}
	for i, ms := range got {
		if math.Abs(ms-float64(i+1)) > 0.001 {
			t.Fatalf("write %d took %d ms, read as %v", i+1, i+1, ms)
		}
	}
}

func TestSyncTimesEndsWhenTheClockStandsStill(t *testing.T) {
	writes := 0
	got, err := syncTimes(func() time.Time { return time.Unix(1000, 0) }, func() error { writes++; return nil }, 2)
	if err != nil || len(got) != 2 || writes != 3*maxGroup {
		t.Fatalf("%d writes, %v %v", writes, got, err)
	}
}

func TestSyncTimesReportsAFailedWrite(t *testing.T) {
	full := errors.New("disk full")
	for _, coarse := range []bool{false, true} {
		for failAt := 1; failAt <= 3; failAt++ {
			c := &fakeClock{rnd: rand.New(rand.NewPCG(1, 1))}
			if coarse {
				c.lo, c.hi = 1500*time.Microsecond, 1500*time.Microsecond
			}
			writes := 0
			_, err := syncTimes(c.now, func() error {
				if writes++; writes == failAt {
					return full
				}
				c.pass(4 * time.Millisecond)
				return nil
			}, 3)
			if !errors.Is(err, full) {
				t.Fatalf("coarse %v, write %d failed: got %v", coarse, failAt, err)
			}
		}
	}
}

func TestSyncTimesSeesStepsInAnyPairOfReadings(t *testing.T) {
	for same := 1; same <= 8; same++ { // reading number same repeats the one before it
		at, reads, writes := time.Unix(1000, 0), 0, 0
		now := func() time.Time {
			if reads != same {
				at = at.Add(50 * time.Nanosecond)
			}
			reads++
			return at
		}
		_, err := syncTimes(now, func() error { writes++; at = at.Add(time.Millisecond); return nil }, 1)
		if err != nil || writes < 2 {
			t.Errorf("readings %d and %d are the same, but the clock is taken as fine: %d write(s), %v", same, same+1, writes, err)
		}
	}
}

// The clock moves by 5 ms at every 10th reading, so most writes see no step.
func TestDiskAveragesOnAClockWithSteps(t *testing.T) {
	reads := 0
	now := func() time.Time {
		reads++
		return time.Unix(1000, 0).Add(time.Duration(reads/10) * 5 * time.Millisecond)
	}
	r, err := diskBy(now, t.TempDir(), 1, 3)
	if err != nil || r.FsyncMedianMs != 0.5 || r.FsyncP95Ms != 0.5 {
		t.Fatalf("a write takes 0.5 ms by this clock: %+v %v", r, err)
	}
}

// Every reading is 1 ms further from the last than the one before, so each timing is 1 ms longer.
func TestDiskTimesEachWriteOnAFineClock(t *testing.T) {
	at, gap := time.Unix(1000, 0), time.Duration(0)
	now := func() time.Time {
		gap += time.Millisecond
		at = at.Add(gap)
		return at
	}
	r, err := diskBy(now, t.TempDir(), 1, 3)
	if err != nil || r.FsyncP95Ms != r.FsyncMedianMs+1 {
		t.Fatalf("want three timings, 1 ms apart: %+v %v", r, err)
	}
}
