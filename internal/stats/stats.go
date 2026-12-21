// Package stats is how JunkMaxxer decides whether one set of timings is faster than another.
// Every part of the toolkit that compares timings uses it (the lab, jm bench, the service's
// canary), so that "faster" means the same thing everywhere and comes with a stated error rate.
//
// Timings on a real machine are awkward data, and the design follows from three facts:
//
//  1. Noise is one-sided. Other programs, heat and slow cores only ever add time. The same
//     deterministic program ranged 3.7 to 6.4 s on a laptop with fast and slow cores. So the
//     slow tail is ignored. On a machine with such a tail each side is summarized by its fastest
//     run; on a quiet machine, by the mean of its faster half, which averages more observations.
//     Which of the two is used is decided from the pooled runs with the labels hidden (see
//     tailHeavy), so the choice cannot favour either side and the test below stays exact.
//     Measured on the recorded laptop noise, with up to 20 runs a side: always using the fastest
//     run found a 5% speed-up in 75% of experiments, always using the faster-half mean in 9%,
//     and choosing between them as described in 67%; on quiet timings (0.3% jitter) the same
//     rule found a 1% speed-up every time at the first look. False positives stayed at 2-3%.
//  2. The noise has no known shape (it is often two-humped), so no test that assumes a bell curve
//     is trusted. Significance comes from a permutation test: if the change did nothing, the
//     labels "baseline" and "variant" are arbitrary, so the observed difference is compared with
//     the differences obtained by reshuffling the labels. That is exact for any noise shape.
//  3. Runs are expensive, so one wants to look at the data as it arrives and stop early. Looking
//     repeatedly inflates false positives unless it is paid for. A Plan fixes the looks in advance
//     (5, 7, 10, 14, 20 ... runs a side) and splits the error budget equally between them
//     (Bonferroni), so the chance of ever calling a difference that is not there stays at or
//     below Alpha over the whole experiment.
//
// "No difference" is also a claim and is also tested: two one-sided tests show that the variant
// is neither more than Margin faster nor more than Margin slower. When the runs allowed can show
// neither a difference nor its absence, the answer is Undecided, with the interval the data
// supports, instead of a guess.
//
// Everything here is deterministic: the shuffles come from a fixed-seed generator, so the same
// samples always give the same answer.
package stats

import (
	"math"
	"slices"
)

// Median of v; 0 for an empty slice.
func Median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	if n := len(s); n%2 == 0 {
		return (s[n/2-1] + s[n/2]) / 2
	}
	return s[len(s)/2]
}

// MAD is the median absolute deviation from the median: a spread measure that one wild sample
// cannot move. Multiply by 1.4826 to compare with a standard deviation.
func MAD(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	m := Median(v)
	d := make([]float64, len(v))
	for i, x := range v {
		d[i] = math.Abs(x - m)
	}
	return Median(d)
}

// SpreadPct is (max-min)/median in percent: the plain run-to-run range.
func SpreadPct(v []float64) float64 {
	m := Median(v)
	if m <= 0 || len(v) < 2 {
		return 0
	}
	return 100 * (slices.Max(v) - slices.Min(v)) / m
}

// LowMean is the mean of the faster half of v (the smallest ceil(n/2) values).
func LowMean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	return lowMeanSorted(s)
}

func lowMeanSorted(s []float64) float64 {
	k := (len(s) + 1) / 2
	sum := 0.0
	for _, x := range s[:k] {
		sum += x
	}
	return sum / float64(k)
}

// tailHeavy reports whether timings have the long slow tail of a machine with interference:
// the slowest run is at least three times as far above the median as the fastest is below it.
// It is always called on both sides pooled together, so it knows nothing about which run
// belongs to which side.
func tailHeavy(pool []float64) bool {
	if len(pool) < 4 {
		return false
	}
	m := Median(pool)
	lo, hi := m-slices.Min(pool), slices.Max(pool)-m
	return hi > 3*lo && hi > 0.02*m
}

func center(v []float64, best bool) float64 {
	if best {
		return slices.Min(v)
	}
	return LowMean(v)
}

// effect is log(center(variant)/center(base)): negative when the variant is faster.
func effect(base, variant []float64, best bool) float64 {
	b, v := center(base, best), center(variant, best)
	if b <= 0 || v <= 0 {
		return 0
	}
	return math.Log(v / b)
}

type rng uint64

func (r *rng) next() uint64 {
	x := uint64(*r)
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	*r = rng(x)
	return x
}

func (r *rng) intn(n int) int { return int(r.next() % uint64(n)) }

const (
	exactLimit = 4_000 // enumerate every relabelling up to this many (7 runs a side is 3432)
	mcShuffles = 4_000 // otherwise sample this many: the smallest p is then 1/4001
	seed       = 0x9E3779B97F4A7C15
)

func choose(n, k int) float64 {
	c := 1.0
	for i := 1; i <= k; i++ {
		c = c * float64(n-k+i) / float64(i)
	}
	return c
}

// Sides of a test.
const (
	TwoSided = 0
	Less     = -1 // alternative: the variant is faster (effect < 0)
	Greater  = 1  // alternative: the variant is slower (effect > 0)
)

// PermTest returns the p-value of the observed effect under "the change did nothing". It
// enumerates every way of splitting the pooled runs when that is feasible and samples otherwise.
// The observed labelling counts as one of the relabellings, so p is never 0.
func PermTest(base, variant []float64, side int) float64 {
	nb, nv := len(base), len(variant)
	if nb == 0 || nv == 0 {
		return 1
	}
	pool := append(slices.Clone(base), variant...)
	best := tailHeavy(pool)
	obs := effect(base, variant, best)
	extreme := func(e float64) bool {
		const eps = 1e-12
		switch side {
		case Less:
			return e <= obs+eps
		case Greater:
			return e >= obs-eps
		}
		return math.Abs(e) >= math.Abs(obs)-eps
	}
	b, v := make([]float64, nb), make([]float64, nv)
	stat := func(isBase []bool) float64 {
		bi, vi := 0, 0
		for i, x := range pool {
			if isBase[i] {
				b[bi] = x
				bi++
			} else {
				v[vi] = x
				vi++
			}
		}
		return effect(b, v, best)
	}
	n := nb + nv
	mask := make([]bool, n)
	hits, total := 0, 0
	if choose(n, nb) <= exactLimit {
		// Every subset of size nb, by index combination.
		idx := make([]int, nb)
		for i := range idx {
			idx[i] = i
		}
		for {
			clear(mask)
			for _, i := range idx {
				mask[i] = true
			}
			total++
			if extreme(stat(mask)) {
				hits++
			}
			i := nb - 1
			for i >= 0 && idx[i] == n-nb+i {
				i--
			}
			if i < 0 {
				break
			}
			idx[i]++
			for j := i + 1; j < nb; j++ {
				idx[j] = idx[j-1] + 1
			}
		}
		return float64(hits) / float64(total)
	}
	r := rng(seed)
	perm := make([]int, n)
	for i := range perm {
		perm[i] = i
	}
	for range mcShuffles {
		for i := n - 1; i > 0; i-- {
			j := r.intn(i + 1)
			perm[i], perm[j] = perm[j], perm[i]
		}
		clear(mask)
		for _, i := range perm[:nb] {
			mask[i] = true
		}
		if extreme(stat(mask)) {
			hits++
		}
	}
	return float64(hits+1) / float64(mcShuffles+1)
}

// Interval is a bootstrap interval for the effect, in percent (negative = variant faster). It is
// descriptive: it shows the range the runs are compatible with, and is approximate at the small
// sample sizes used here. The verdicts do not rest on it.
func Interval(base, variant []float64, level float64) (lo, hi float64) {
	if len(base) < 2 || len(variant) < 2 {
		return math.Inf(-1), math.Inf(1)
	}
	const resamples = 2000
	r := rng(seed ^ 0xABCDEF)
	best := tailHeavy(append(slices.Clone(base), variant...))
	es := make([]float64, resamples)
	b, v := make([]float64, len(base)), make([]float64, len(variant))
	for i := range es {
		for j := range b {
			b[j] = base[r.intn(len(base))]
		}
		for j := range v {
			v[j] = variant[r.intn(len(variant))]
		}
		es[i] = effect(b, v, best)
	}
	slices.Sort(es)
	tail := (1 - level) / 2
	pct := func(q float64) float64 {
		return 100 * (math.Exp(es[min(int(q*float64(resamples)), resamples-1)]) - 1)
	}
	return pct(tail), pct(1 - tail)
}

// Verdicts.
const (
	Faster     = "faster"
	Slower     = "slower"
	Equivalent = "equivalent" // shown to be within the margin either way
	Undecided  = "undecided"  // the runs so far (or allowed) cannot tell
)

// Outcome is what a set of runs supports.
type Outcome struct {
	Verdict string `json:"verdict"`
	// Done means no further runs are wanted: a verdict was reached, or the plan's runs are spent.
	Done      bool    `json:"done"`
	EffectPct float64 `json:"effect_pct"` // variant vs baseline; negative = faster
	// BestRun says each side was summarized by its fastest run (the timings had a slow tail);
	// otherwise by the mean of its faster half.
	BestRun   bool    `json:"best_run"`
	P         float64 `json:"p"`       // permutation p-value of "no difference", at the latest look
	LowPct    float64 `json:"low_pct"` // approximate 95% interval for the effect
	HighPct   float64 `json:"high_pct"`
	N         int     `json:"runs_per_side"`
	Alpha     float64 `json:"alpha"`      // overall false-positive rate of the plan
	LookAlpha float64 `json:"look_alpha"` // what one look may spend of it
}

// Plan is a sequential test decided before any data is seen.
type Plan struct {
	Looks     []int   // runs per side at which the data is examined
	Alpha     float64 // overall chance of calling a difference that is not there
	MarginPct float64 // differences smaller than this are "equivalent" when that can be shown
}

// MinRuns is the first look. Below five runs a side no relabelling test can reach the 1% level
// (with four a side the smallest possible two-sided p is 2/70).
const MinRuns = 5

// NewPlan lays out looks at 5, 7, 10, 14, 20, 28, 40 ... runs a side up to maxRuns.
func NewPlan(maxRuns int, alpha, marginPct float64) Plan {
	if alpha <= 0 || alpha >= 1 {
		alpha = 0.05
	}
	if marginPct <= 0 {
		marginPct = 2
	}
	p := Plan{Alpha: alpha, MarginPct: marginPct}
	for _, n := range []int{5, 7, 10, 14, 20, 28, 40, 56, 80} {
		if n <= max(maxRuns, MinRuns) {
			p.Looks = append(p.Looks, n)
		}
	}
	return p
}

// MaxRuns is the last look.
func (p Plan) MaxRuns() int { return p.Looks[len(p.Looks)-1] }

// NextLook is how many runs a side are needed before the data is examined again; 0 if n is at or
// past the last look.
func (p Plan) NextLook(n int) int {
	for _, l := range p.Looks {
		if l > n {
			return l
		}
	}
	return 0
}

func scaled(v []float64, f float64) []float64 {
	out := make([]float64, len(v))
	for i, x := range v {
		out[i] = x * f
	}
	return out
}

// Decide examines the runs so far. It tests only when both sides have reached a planned look,
// using the first n runs of each side, where n is the largest look both have reached; between
// looks it asks for more runs.
func (p Plan) Decide(base, variant []float64) Outcome {
	o := Outcome{Verdict: Undecided, Alpha: p.Alpha, LookAlpha: p.Alpha / float64(len(p.Looks)), P: 1}
	n := 0
	for _, l := range p.Looks {
		if len(base) >= l && len(variant) >= l {
			n = l
		}
	}
	o.N = min(len(base), len(variant))
	if n == 0 {
		return o
	}
	b, v := base[:n], variant[:n]
	o.N = n
	o.BestRun = tailHeavy(append(slices.Clone(b), v...))
	o.EffectPct = 100 * (math.Exp(effect(b, v, o.BestRun)) - 1)
	o.LowPct, o.HighPct = Interval(b, v, 0.95)
	o.P = PermTest(b, v, TwoSided)
	last := n == p.MaxRuns()
	switch {
	case o.P <= o.LookAlpha && o.EffectPct < 0:
		o.Verdict, o.Done = Faster, true
	case o.P <= o.LookAlpha && o.EffectPct > 0:
		o.Verdict, o.Done = Slower, true
	default:
		// Equivalence, by two one-sided tests: shrink the variant's times by the margin and it
		// must still not be slower; stretch them and it must still not be faster.
		// (Not attempted when the estimate itself is outside the margin: it could not pass.)
		if m := p.MarginPct / 100; math.Abs(o.EffectPct) < p.MarginPct && equivalent(b, v, m, o.LookAlpha) {
			o.Verdict, o.Done = Equivalent, true
		}
	}
	if last {
		o.Done = true
	}
	return o
}

func equivalent(base, variant []float64, m, alpha float64) bool {
	return PermTest(base, scaled(variant, 1/(1+m)), Less) <= alpha &&
		PermTest(base, scaled(variant, 1/(1-m)), Greater) <= alpha
}

// Compare is a single fixed-size comparison (one look, the whole Alpha), for data that was
// collected without a plan, such as a bench ledger. It needs at least three runs a side to say
// anything, and says so in the verdict otherwise.
func Compare(base, variant []float64, alpha, marginPct float64) Outcome {
	n := min(len(base), len(variant))
	o := Outcome{Verdict: Undecided, Done: true, Alpha: alpha, LookAlpha: alpha, P: 1, N: n}
	if n < 3 {
		return o
	}
	o.BestRun = tailHeavy(append(slices.Clone(base), variant...))
	o.EffectPct = 100 * (math.Exp(effect(base, variant, o.BestRun)) - 1)
	o.LowPct, o.HighPct = Interval(base, variant, 0.95)
	o.P = PermTest(base, variant, TwoSided)
	switch {
	case o.P <= alpha && o.EffectPct < 0:
		o.Verdict = Faster
	case o.P <= alpha && o.EffectPct > 0:
		o.Verdict = Slower
	case math.Abs(o.EffectPct) < marginPct && equivalent(base, variant, marginPct/100, alpha):
		o.Verdict = Equivalent
	}
	return o
}

// Detectable estimates the smallest speed-up, in percent, that a comparison with runs a side
// would catch four times out of five on a machine whose timings look like samples. It replays
// experiments from the samples themselves (resampling them for the baseline, and the same
// shrunk by the candidate effect for the variant), so it reflects the noise actually seen, humps
// and all. It needs at least four samples and returns 0 when it has too few, or 100 when even a
// halving would be missed.
func Detectable(samples []float64, runs int, alpha float64) float64 {
	if len(samples) < 4 || runs < 3 {
		return 0
	}
	const sims = 120
	for _, pct := range []float64{1, 2, 3, 5, 7, 10, 15, 20, 30, 50} {
		r := rng(seed ^ uint64(pct*1000))
		wins := 0
		b, v := make([]float64, runs), make([]float64, runs)
		for range sims {
			for i := range b {
				b[i] = samples[r.intn(len(samples))]
				v[i] = samples[r.intn(len(samples))] * (1 - pct/100)
			}
			if quickP(b, v, &r) <= alpha {
				wins++
			}
		}
		if wins*5 >= sims*4 {
			return pct
		}
	}
	return 100
}

// quickP is a coarse sampled permutation p-value, enough for the power estimate.
func quickP(base, variant []float64, r *rng) float64 {
	const shuffles = 400
	pool := append(slices.Clone(base), variant...)
	best := tailHeavy(pool)
	obs := math.Abs(effect(base, variant, best))
	hits := 0
	for range shuffles {
		for i := len(pool) - 1; i > 0; i-- {
			j := r.intn(i + 1)
			pool[i], pool[j] = pool[j], pool[i]
		}
		if math.Abs(effect(pool[:len(base)], pool[len(base):], best)) >= obs-1e-12 {
			hits++
		}
	}
	return float64(hits+1) / float64(shuffles+1)
}
