package tune

import (
	"errors"
	"slices"
	"testing"
)

func TestCandidates(t *testing.T) {
	for limit, want := range map[int][]int{0: {1}, 1: {1}, 2: {1, 2}, 6: {1, 2, 4, 6}, 8: {1, 2, 4, 8}, 23: {1, 2, 4, 8, 16, 23}} {
		if got := Candidates(limit); !slices.Equal(got, want) {
			t.Errorf("Candidates(%d) = %v, want %v", limit, got, want)
		}
	}
}

func sweep(t *testing.T, walls map[int]float64, fail int) ([]Trial, string) {
	t.Helper()
	trials, why, err := Sweep(Candidates(16), func(j int, _ float64) (float64, bool, error) {
		return walls[j], j != fail, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return trials, why
}

func TestSweepStopsOncePastTheTurn(t *testing.T) {
	// Faster up to 4 jobs, then thrash: 8 is slower, 16 would be far slower and must still be the stop.
	trials, _ := sweep(t, map[int]float64{1: 40, 2: 21, 4: 12, 8: 30, 16: 90}, 0)
	if len(trials) != 5 {
		t.Fatalf("expected the sweep to stop at the second slower count, tried %v", trials)
	}
	if b, ok := Best(trials); !ok || b.Jobs != 4 {
		t.Fatalf("best %+v", b)
	}
}

func TestSweepGoesOnAfterACountAsFastAsTheBest(t *testing.T) {
	// 2 and 8 are slower than 1, but not in a row: the sweep has to reach 16.
	trials, _ := sweep(t, map[int]float64{1: 10, 2: 12, 4: 10.5, 8: 12, 16: 6}, 0)
	if b, _ := Best(trials); len(trials) != 5 || b.Jobs != 16 {
		t.Fatalf("best %+v of %v", b, trials)
	}
}

func TestSweepStopsAtFailure(t *testing.T) {
	trials, why := sweep(t, map[int]float64{1: 40, 2: 21, 4: 12, 8: 5}, 4)
	if len(trials) != 3 || !trials[2].Failed || why == "" {
		t.Fatalf("the sweep must stop when a job count fails: %v %q", trials, why)
	}
	if b, _ := Best(trials); b.Jobs != 2 {
		t.Fatalf("a failed trial can't be best: %+v", b)
	}
}

func TestBestPrefersFewerJobsWithinNoise(t *testing.T) {
	b, _ := Best([]Trial{{Jobs: 1, WallSec: 30}, {Jobs: 4, WallSec: 10.2}, {Jobs: 8, WallSec: 10.0}})
	if b.Jobs != 4 {
		t.Fatalf("4 jobs is within noise of 8 and uses half the RAM, got %+v", b)
	}
	if _, ok := Best([]Trial{{Jobs: 1, Failed: true}}); ok {
		t.Fatal("no successful trial, yet a best was returned")
	}
}

func TestSweepPassesMeasureErrorsUp(t *testing.T) {
	_, _, err := Sweep([]int{1}, func(int, float64) (float64, bool, error) { return 0, false, errors.New("cannot start") })
	if err == nil {
		t.Fatal("measure error swallowed")
	}
}

func TestSaveLoad(t *testing.T) {
	home := t.TempDir()
	if err := Save(home, Profile{Name: "../x", Jobs: 1}); err == nil {
		t.Fatal("path-escaping name accepted")
	}
	if err := Save(home, Profile{Name: "build", Jobs: 0}); err == nil {
		t.Fatal("zero-job profile saved")
	}
	if err := Save(home, Profile{Name: "build", Jobs: 6, WallSec: 12.5}); err != nil {
		t.Fatal(err)
	}
	if p, err := Load(home, "build"); err != nil || p.Jobs != 6 {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := Load(home, "missing"); err == nil {
		t.Fatal("missing profile loaded")
	}
}
