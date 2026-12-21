package stats

import (
	"math"
	"testing"
)

func TestSummaries(t *testing.T) {
	v := []float64{5, 1, 100, 3, 4}
	if Median(v) != 4 || MAD(v) != 1 || LowMean(v) != 8.0/3 {
		t.Fatalf("median %v mad %v lowmean %v", Median(v), MAD(v), LowMean(v))
	}
	if Median(nil) != 0 || MAD(nil) != 0 || LowMean(nil) != 0 || SpreadPct([]float64{3}) != 0 {
		t.Fatal("empty input must not panic or return NaN")
	}
}

func TestPermTestExactValues(t *testing.T) {
	base := []float64{10, 10.1, 10.2, 10.3, 10.4}
	fast := []float64{8, 8.1, 8.2, 8.3, 8.4}
	// Complete separation with 5 a side: exactly 2 of the 252 relabellings are as extreme.
	if p := PermTest(base, fast, TwoSided); math.Abs(p-2.0/252) > 1e-9 {
		t.Fatalf("p = %v, want 2/252", p)
	}
	if p := PermTest(base, fast, Less); math.Abs(p-1.0/252) > 1e-9 {
		t.Fatalf("one-sided p = %v, want 1/252", p)
	}
	if p := PermTest(base, fast, Greater); p < 0.99 {
		t.Fatalf("the wrong direction must not be significant: %v", p)
	}
	if p := PermTest(base, base, TwoSided); p != 1 {
		t.Fatalf("identical sides: p = %v", p)
	}
}

func TestPermTestIsDeterministicWhenSampled(t *testing.T) {
	var b, v []float64
	for i := range 14 {
		b = append(b, 10+float64(i%5)*0.3)
		v = append(v, 9.6+float64(i%4)*0.3)
	}
	p1, p2 := PermTest(b, v, TwoSided), PermTest(b, v, TwoSided)
	if p1 != p2 || p1 <= 0 || p1 >= 1 {
		t.Fatalf("%v %v", p1, p2)
	}
}

// The noise recorded on a laptop with fast and slow cores: one deterministic program, same code.
var bimodal = []float64{3.82, 3.74, 4.12, 6.39, 3.85, 4.60, 4.49, 3.77, 6.37, 7.48, 3.87, 4.36, 3.76, 5.52, 6.15, 3.81, 3.75, 5.75, 5.51, 4.71}

func shrink(v []float64, pct float64) []float64 { return scaled(v, 1-pct/100) }

func TestPlanCallsAClearWinAtTheFirstLook(t *testing.T) {
	p := NewPlan(10, 0.05, 2)
	if len(p.Looks) != 3 || p.Looks[0] != 5 || p.MaxRuns() != 10 {
		t.Fatalf("%+v", p)
	}
	base := bimodal[:5]
	if o := p.Decide(base[:4], shrink(base[:4], 90)); o.Done || o.Verdict != Undecided {
		t.Fatalf("four runs a side is before the first look: %+v", o)
	}
	o := p.Decide(base, shrink(base, 90))
	if !o.Done || o.Verdict != Faster || o.N != 5 || o.EffectPct > -85 || o.P > o.LookAlpha {
		t.Fatalf("%+v", o)
	}
	if o := p.Decide(base, scaled(base, 3)); !o.Done || o.Verdict != Slower {
		t.Fatalf("%+v", o)
	}
}

func TestPlanDoesNotTestBetweenLooks(t *testing.T) {
	p := NewPlan(10, 0.05, 2)
	base, v := bimodal[:6], shrink(bimodal[6:12], 1)
	at5, at6 := p.Decide(base[:5], v[:5]), p.Decide(base, v)
	if at6.P != at5.P || at6.N != 5 {
		t.Fatalf("a sixth run is not a look; it must not get a second test: %+v vs %+v", at5, at6)
	}
	if p.NextLook(5) != 7 || p.NextLook(9) != 10 || p.NextLook(10) != 0 {
		t.Fatal("NextLook")
	}
}

func TestQuietMachineShowsEquivalence(t *testing.T) {
	p := NewPlan(10, 0.05, 2)
	base := []float64{10.00, 10.02, 9.99, 10.01, 10.03, 10.00, 9.98}
	same := []float64{10.01, 9.99, 10.02, 10.00, 9.98, 10.03, 10.01}
	o := p.Decide(base, same)
	if !o.Done || o.Verdict != Equivalent {
		t.Fatalf("identical speed with 0.5%% noise must be shown equivalent within 2%%: %+v", o)
	}
}

func TestNoisyMachineSaysUndecidedInsteadOfGuessing(t *testing.T) {
	p := NewPlan(10, 0.05, 2)
	o := p.Decide(bimodal[:10], bimodal[10:20]) // the same program on both sides
	if !o.Done || o.Verdict != Undecided {
		t.Fatalf("with this noise ten runs can show neither a difference nor its absence: %+v", o)
	}
	if o.LowPct >= 0 || o.HighPct <= 0 {
		t.Fatalf("the interval should straddle zero: %v..%v", o.LowPct, o.HighPct)
	}
}

// The property the whole package exists for: when nothing changed, a difference is rarely called,
// even though the data is examined at every look. Deterministic: fixed samples, fixed shuffles.
func TestFalsePositiveRateHoldsAcrossLooks(t *testing.T) {
	p := NewPlan(10, 0.05, 2)
	r := rng(12345)
	const trials = 400
	wrong := 0
	for range trials {
		var b, v []float64
		for range p.MaxRuns() {
			b = append(b, bimodal[r.intn(len(bimodal))])
			v = append(v, bimodal[r.intn(len(bimodal))])
		}
		for _, n := range p.Looks {
			if o := p.Decide(b[:n], v[:n]); o.Verdict == Faster || o.Verdict == Slower {
				wrong++
				break
			}
		}
	}
	if rate := float64(wrong) / trials; rate > 0.05 {
		t.Fatalf("called a difference in %.1f%% of experiments where there was none; the plan promises at most 5%%", rate*100)
	}
}

func TestARealTenPercentWinIsFoundDespiteTheNoise(t *testing.T) {
	p := NewPlan(20, 0.05, 2)
	r := rng(777)
	const trials = 100
	found := 0
	for range trials {
		var b, v []float64
		for range p.MaxRuns() {
			b = append(b, bimodal[r.intn(len(bimodal))])
			v = append(v, bimodal[r.intn(len(bimodal))]*0.9)
		}
		for _, n := range p.Looks {
			if o := p.Decide(b[:n], v[:n]); o.Verdict == Faster {
				found++
				break
			} else if o.Verdict == Slower {
				t.Fatal("a 10% speed-up was called slower")
			}
		}
	}
	if found < 60 {
		t.Fatalf("a 10%% speed-up was found in only %d of %d noisy experiments with up to 20 runs a side", found, trials)
	}
}

func TestCompareNeedsThreeRunsAndFindsObviousThings(t *testing.T) {
	if o := Compare([]float64{10, 10}, []float64{5, 5}, 0.05, 2); o.Verdict != Undecided {
		t.Fatalf("%+v", o)
	}
	if o := Compare([]float64{10, 10.1, 9.9, 10.2, 10}, []float64{8, 8.1, 7.9, 8.2, 8}, 0.05, 2); o.Verdict != Faster {
		t.Fatalf("%+v", o)
	}
	// Three a side can separate completely and still not be significant at 5% (p = 2/20).
	if o := Compare([]float64{10, 10.1, 9.9}, []float64{8, 8.1, 7.9}, 0.05, 2); o.Verdict != Undecided || o.P != 0.1 {
		t.Fatalf("%+v", o)
	}
}

func TestDetectableTracksTheNoise(t *testing.T) {
	quiet := []float64{10, 10.02, 9.99, 10.01, 10.03, 9.98, 10, 10.01}
	dq, dn := Detectable(quiet, 10, 0.05), Detectable(bimodal, 10, 0.05)
	if dq <= 0 || dq > 2 {
		t.Fatalf("on a quiet machine ten runs a side should catch 1-2%%, got %v", dq)
	}
	if dn <= dq || dn < 5 {
		t.Fatalf("the noisy machine must need a larger effect than the quiet one: quiet %v, noisy %v", dq, dn)
	}
	if Detectable(quiet[:3], 10, 0.05) != 0 {
		t.Fatal("too few samples: say so with 0")
	}
}
