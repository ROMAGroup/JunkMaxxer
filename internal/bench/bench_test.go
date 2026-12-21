package bench

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestAppendLoadSummarize(t *testing.T) {
	home := t.TempDir()
	recs := []Record{
		{Label: "before", WallSec: 10, CPUPerWall: 0.5},
		{Label: "before", WallSec: 12, CPUPerWall: 0.5},
		{Label: "before", WallSec: 11, CPUPerWall: 0.5},
		{Label: "after", WallSec: 5, CPUPerWall: 1.5, Governed: true, Jobs: 2},
		{Label: "after", WallSec: 1, ExitCode: 1}, // failure: counted, never timed
		{Label: "after", WallSec: 6, CPUPerWall: 1.5, Governed: true, Jobs: 2},
	}
	if err := Append(home, "build", recs[:3]...); err != nil {
		t.Fatal(err)
	}
	if err := Append(home, "build", recs[3:]...); err != nil {
		t.Fatal(err)
	}
	got, bad, err := Load(home, "build")
	if err != nil || bad != 0 || len(got) != 6 {
		t.Fatalf("load: %d recs, %d bad, %v", len(got), bad, err)
	}
	g := Summarize(got)
	if len(g) != 2 || g[0].Label != "before" || g[1].Label != "after" {
		t.Fatalf("groups %+v", g)
	}
	if g[0].MedianWall != 11 || g[0].VsFirstPct != 0 {
		t.Fatalf("before %+v", g[0])
	}
	if g[1].Runs != 2 || g[1].Failed != 1 || g[1].MedianWall != 5.5 {
		t.Fatalf("after %+v", g[1])
	}
	if want := 100 * (5.5 - 11) / 11; math.Abs(g[1].VsFirstPct-want) > 1e-9 {
		t.Fatalf("vs first %.2f, want %.2f", g[1].VsFirstPct, want)
	}
	if !g[1].NoiseWarning {
		t.Fatal("2 runs should carry a noise warning")
	}
	names, err := Names(home)
	if err != nil || len(names) != 1 || names[0] != "build" {
		t.Fatalf("names %v %v", names, err)
	}
}

func TestCorruptLineSkipped(t *testing.T) {
	home := t.TempDir()
	if err := Append(home, "x", Record{Label: "a", WallSec: 1}); err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(filepath.Join(Dir(home), "x.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("{not json\n")
	f.Close()
	recs, bad, err := Load(home, "x")
	if err != nil || bad != 1 || len(recs) != 1 {
		t.Fatalf("%d recs %d bad %v", len(recs), bad, err)
	}
}

func TestBadNameRefused(t *testing.T) {
	if err := Append(t.TempDir(), "../escape", Record{}); err == nil {
		t.Fatal("path-escaping name accepted")
	}
}

func TestMissingLedger(t *testing.T) {
	if _, _, err := Load(t.TempDir(), "nope"); err == nil {
		t.Fatal("expected error")
	}
}

func TestMedian(t *testing.T) {
	if Median([]float64{3, 1, 2}) != 2 || Median([]float64{4, 1, 3, 2}) != 2.5 || Median(nil) != 0 {
		t.Fatal("median wrong")
	}
}

func TestBaselineIsFirstLabelWithAPassingRun(t *testing.T) {
	g := Summarize([]Record{
		{Label: "broken", WallSec: 1, ExitCode: 2},
		{Label: "before", WallSec: 10},
		{Label: "after", WallSec: 5},
	})
	if g[0].Baseline || g[0].Runs != 0 {
		t.Fatalf("a label with no passing runs can't be the baseline: %+v", g[0])
	}
	if !g[1].Baseline || g[1].VsFirstPct != 0 {
		t.Fatalf("first passing label should be the baseline: %+v", g[1])
	}
	if g[2].VsFirstPct != -50 {
		t.Fatalf("after should be -50%% vs before, got %v", g[2].VsFirstPct)
	}
}
