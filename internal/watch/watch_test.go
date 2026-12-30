package watch

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"junkmaxxer/internal/bench"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/tune"
)

func hist(n int, cpu, fsync float64) []Sample {
	out := make([]Sample, n)
	for i := range out {
		out[i] = Sample{Time: time.Unix(int64(1000+i*300), 0), CPUMBs: cpu, FsyncMs: fsync, CostMs: 150}
	}
	return out
}

func kinds(fs []Finding) map[string]Finding {
	m := map[string]Finding{}
	for _, f := range fs {
		m[f.Kind] = f
	}
	return m
}

func TestSteadyMachineHasNoMachineFindings(t *testing.T) {
	if got := detectMachine(hist(20, 300, 0.5)); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestSlowdownNeedsAStreakNotOneBadSample(t *testing.T) {
	h := hist(20, 300, 0.5)
	h[19].CPUMBs = 100
	if got := detectMachine(h); len(got) != 0 {
		t.Fatalf("one slow sample is noise, got %+v", got)
	}
	for i := 17; i < 20; i++ {
		h[i].CPUMBs = 100
	}
	if _, ok := kinds(detectMachine(h))["cpu-slowdown"]; !ok {
		t.Fatal("three slow samples in a row must be reported")
	}
}

func TestAMachineThatAlwaysSwingsIsNotReportedSlow(t *testing.T) {
	// Recorded: single-thread readings on an idle laptop ranged from 1070 to 1940 MB/s.
	h := hist(20, 1500, 0.5)
	for i, v := range []float64{1113, 1070, 1827, 1466, 1941, 1789, 1343, 1983, 1281, 950, 1900, 1200, 1750, 1150, 1850, 1300, 1600} {
		h[i].CPUMBs = v
	}
	for i := 17; i < 20; i++ {
		h[i].CPUMBs = 1000 // under 70% of the median, but this machine has read lower before
	}
	if got := detectMachine(h); len(got) != 0 {
		t.Fatalf("three low-but-ordinary readings on a noisy machine are not a slowdown: %+v", got)
	}
	for i := 17; i < 20; i++ {
		h[i].CPUMBs = 300
	}
	if _, ok := kinds(detectMachine(h))["cpu-slowdown"]; !ok {
		t.Fatal("a fall far outside the usual swing must still be reported")
	}
}

func TestDiskLatencyNeedsBothRatioAndFloor(t *testing.T) {
	h := hist(20, 300, 0.1)
	for i := 17; i < 20; i++ {
		h[i].FsyncMs = 0.9 // 9x the baseline but still under 2 ms: fast in absolute terms
	}
	if got := detectMachine(h); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	for i := 17; i < 20; i++ {
		h[i].FsyncMs = 25
	}
	if _, ok := kinds(detectMachine(h))["disk-latency"]; !ok {
		t.Fatal("want disk-latency")
	}
}

// An update can change how a write is timed, and with it the reading on an unchanged disk.
func TestDiskLatencyComparesOnlyReadingsTimedTheSameWay(t *testing.T) {
	late := func(before, after int) bool {
		h := append(hist(before, 300, 0.5), hist(after, 300, 0.5)...)
		for i := before; i < len(h); i++ {
			h[i].FsyncBy = 1
		}
		for i := len(h) - 3; i < len(h); i++ {
			h[i].FsyncMs = 5
		}
		_, ok := kinds(detectMachine(h))["disk-latency"]
		return ok
	}
	for after := 1; after <= 10; after++ {
		if late(20, after) {
			t.Fatalf("%d reading(s) after an update were judged by older ones", after)
		}
	}
	if !late(20, 11) || !late(0, 11) {
		t.Fatal("eight comparable readings are enough to report a slow disk")
	}
	h := hist(23, 300, 0.5) // back on the older build after two samples of the newer one
	for i := 20; i < 23; i++ {
		h[i].FsyncMs = 5
	}
	h[20].FsyncBy, h[21].FsyncBy = 1, 1
	if _, ok := kinds(detectMachine(h))["disk-latency"]; ok {
		t.Fatal("two of the three slow readings were timed in another way than the usual ones")
	}
}

// How a reading was timed has to survive the file: each cycle judges what it reads back.
func TestDiskLatencyIsFoundInStoredSamples(t *testing.T) {
	home := t.TempDir()
	for i := range 12 {
		h, err := History(home)
		if err != nil {
			t.Fatal(err)
		}
		s := Sample{Time: time.Unix(int64(1000+i*300), 0), CPUMBs: 300, FsyncMs: 0.5, CostMs: 150, FsyncBy: fsyncBy}
		if i >= 9 {
			s.FsyncMs = 25
		}
		if h, err = Record(home, h, s); err != nil {
			t.Fatal(err)
		}
		if _, late := kinds(detectMachine(h))["disk-latency"]; late != (i == 11) {
			t.Fatalf("sample %d: disk-latency %v", i+1, late)
		}
	}
}

func TestMeasureSaysHowItTimedTheDisk(t *testing.T) {
	s, err := Measure(t.TempDir())
	if err != nil || s.FsyncBy != fsyncBy || fsyncBy == 0 {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestTooLittleHistoryReportsNothing(t *testing.T) {
	h := hist(5, 300, 0.5)
	h[4].CPUMBs = 1
	if got := detectMachine(h); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestPolicyFindings(t *testing.T) {
	home := t.TempDir()
	if _, ok := kinds(detectPolicy(Inputs{Home: home}))["policy-missing"]; !ok {
		t.Fatal("want policy-missing")
	}
	p := policy.Policy{RAMBudgetMB: 8192, ScratchBudgetGB: 10, CacheReserveMB: 1}
	if _, ok := kinds(detectPolicy(Inputs{Home: home, Policy: &p}))["policy-unmeasured"]; !ok {
		t.Fatal("want policy-unmeasured")
	}
	rep := filepath.Join(home, "hwtest", "20260101-000000-aa")
	if err := os.MkdirAll(rep, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rep, "report.json"), []byte(`{"pressure_allowed":true,"recommend":{"ram_budget_mb":4096}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f, ok := kinds(detectPolicy(Inputs{Home: home, Policy: &p}))["ram-budget-high"]
	if !ok || f.Data["measured_mb"] != int64(4096) {
		t.Fatalf("%+v", f)
	}
	p.RAMBudgetMB = 4096
	if got := kinds(detectPolicy(Inputs{Home: home, Policy: &p})); len(got) != 0 {
		t.Fatalf("a budget at the measured value is fine: %+v", got)
	}
}

func TestBenchRegressionAndStaleProfile(t *testing.T) {
	home := t.TempDir()
	var recs []bench.Record
	for i := range 3 {
		recs = append(recs, bench.Record{Time: time.Unix(int64(i), 0), Label: "raw", WallSec: 2.0 + float64(i)*0.01})
	}
	for i := range 3 {
		recs = append(recs, bench.Record{Time: time.Unix(int64(10+i), 0), Label: "governed", Governed: true, Jobs: 2, WallSec: 6.0 + float64(i)*0.01})
	}
	if err := bench.Append(home, "gotest", recs...); err != nil {
		t.Fatal(err)
	}
	fs := detectBench(home)
	if len(fs) != 1 || fs[0].Kind != "bench-regression" || fs[0].Subject != "gotest" {
		t.Fatalf("%+v", fs)
	}
	if err := tune.Save(home, tune.Profile{Name: "gotest", Jobs: 4, CPUs: 4, Argv: []string{"go", "test"}}); err != nil {
		t.Fatal(err)
	}
	if fs := detectProfiles(home, 4); len(fs) != 0 {
		t.Fatalf("%+v", fs)
	}
	if fs := detectProfiles(home, 16); len(fs) != 1 || fs[0].Kind != "profile-stale" {
		t.Fatalf("%+v", fs)
	}
}

func TestMeasureAndRecordStayBounded(t *testing.T) {
	home := t.TempDir()
	s, err := Measure(home)
	if err != nil || s.CPUMBs <= 0 {
		t.Fatalf("%+v %v", s, err)
	}
	ents, _ := os.ReadDir(filepath.Join(home, "daemon"))
	if len(ents) != 0 {
		t.Fatalf("the probe must remove its file, left %v", ents)
	}
	h := hist(keepSamples, 300, 0.5)
	h, err = Record(home, h, s)
	if err != nil || len(h) > keepSamples {
		t.Fatalf("%d %v", len(h), err)
	}
	back, err := History(home)
	if err != nil || len(back) != len(h) {
		t.Fatalf("%d vs %d %v", len(back), len(h), err)
	}
}
