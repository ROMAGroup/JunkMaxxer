package lab

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeRun scripts run times by folder and settings.
type fakeRun struct {
	times  map[string]float64 // key: dir + "|" + joined env
	out    map[string]string
	fail   map[string]bool
	calls  []string
	jitter float64
}

func (f *fakeRun) run(argv []string, dir string, env []string, _ time.Duration) (Sample, error) {
	key := filepath.Base(dir) + "|" + strings.Join(env, ",")
	f.calls = append(f.calls, argv[0]+"@"+key)
	s := Sample{WallSec: f.times[key] + f.jitter*float64(len(f.calls)%3), CPUPerWall: 1, OutputSHA: f.out[key]}
	if f.fail[argv[0]+"@"+key] {
		s.ExitCode = 1
	}
	return s, nil
}

func setup(t *testing.T, f *fakeRun) (Lab, Target, string) {
	t.Helper()
	home, root := t.TempDir(), t.TempDir()
	base, variant := filepath.Join(root, "base"), filepath.Join(root, "variant")
	for _, d := range []string{base, variant} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(d, "main.c"), []byte(d), 0o644)
	}
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	l := Lab{Home: home, Run: f.run, Now: func() time.Time { now = now.Add(time.Second); return now }}
	tg := Target{Name: "app", Dir: base, Run: []string{"run"}, Check: []string{"check"}, SameOutput: true}
	if err := Save(home, nil, tg); err != nil {
		t.Fatal(err)
	}
	tg, err := Load(home, "app")
	if err != nil {
		t.Fatal(err)
	}
	return l, tg, variant
}

func TestClearWinCostsFewRunsAndIsInterleaved(t *testing.T) {
	f := &fakeRun{times: map[string]float64{"base|": 10, "variant|": 7}, jitter: 0.05}
	l, tg, vdir := setup(t, f)
	r, err := l.Try(tg, Variant{Label: "faster-loop", Dir: vdir})
	if err != nil {
		t.Fatal(err)
	}
	if d := r.Decision; d.Verdict != Faster || d.N != 5 || d.P > 0.01 || d.Alpha != 0.05 || d.HighPct >= 0 {
		t.Fatalf("%+v", r.Decision)
	}
	// check + 2 warm-ups + 5 timed a side (the first planned look) = 13 commands.
	if r.Runs != 13 || len(r.BaseSec) != 5 || len(r.VariantSec) != 5 {
		t.Fatalf("runs=%d base=%d variant=%d calls=%v", r.Runs, len(r.BaseSec), len(r.VariantSec), f.calls)
	}
	timed := f.calls[3:9]
	want := []string{"run@base|", "run@variant|", "run@variant|", "run@base|", "run@base|", "run@variant|"}
	if !slices.Equal(timed, want) {
		t.Fatalf("timed runs must alternate and mirror:\n got %v\nwant %v", timed, want)
	}
}

func TestSecondIdeaReusesTheBaseline(t *testing.T) {
	f := &fakeRun{times: map[string]float64{"base|": 10, "variant|": 7, "base|THREADS=2": 12}, jitter: 0.05}
	l, tg, vdir := setup(t, f)
	if _, err := l.Try(tg, Variant{Label: "a", Dir: vdir}); err != nil {
		t.Fatal(err)
	}
	before := len(f.calls)
	r, err := l.Try(tg, Variant{Label: "b", Env: []string{"THREADS=2"}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Decision.Verdict != Slower || r.BaselineReuse != 5 {
		t.Fatalf("%+v reuse=%d", r.Decision, r.BaselineReuse)
	}
	for _, c := range f.calls[before:] {
		if c == "run@base|" {
			t.Fatalf("an unchanged baseline timed minutes ago must not be re-run: %v", f.calls[before:])
		}
	}
	if spent := len(f.calls) - before; spent != 7 { // check + warm-up + 5 timed
		t.Fatalf("the second idea cost %d commands, want 7", spent)
	}
	// Touch the baseline: its timings are no longer its own.
	os.WriteFile(filepath.Join(tg.Dir, "main.c"), []byte("changed and longer"), 0o644)
	r, _ = l.Try(tg, Variant{Label: "c", Env: []string{"THREADS=2"}})
	if r.BaselineReuse != 0 {
		t.Fatal("a changed baseline must be timed again")
	}
}

func TestAReusedBaselineStillExpires(t *testing.T) {
	f := &fakeRun{times: map[string]float64{"base|": 10, "variant|": 7}, jitter: 0.05}
	l, tg, vdir := setup(t, f)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	l.Now = func() time.Time { return now }
	// Ideas ten minutes apart: the first two share a baseline, the third needs its own.
	for i, want := range []int{0, 5, 0, 5} {
		r, err := l.Try(tg, Variant{Label: fmt.Sprintf("idea-%d", i), Dir: vdir})
		if err != nil || r.BaselineReuse != want {
			t.Fatalf("idea %d: reused %d baseline runs, want %d (%v)", i, r.BaselineReuse, want, err)
		}
		now = now.Add(10 * time.Minute)
	}
}

// Timing a slow program can itself take 20 minutes: its baseline is then as old as its last run.
func TestASlowBaselineIsStillReused(t *testing.T) {
	f := &fakeRun{times: map[string]float64{"base|": 120, "variant|": 84}, jitter: 0.05}
	l, tg, vdir := setup(t, f)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	l.Now = func() time.Time { return now }
	inner := l.Run
	l.Run = func(a []string, d string, e []string, to time.Duration) (Sample, error) {
		s, err := inner(a, d, e, to)
		now = now.Add(time.Duration(s.WallSec * float64(time.Second)))
		return s, err
	}
	for i, want := range []int{0, 5} {
		if r, err := l.Try(tg, Variant{Label: "x", Dir: vdir}); err != nil || r.BaselineReuse != want {
			t.Fatalf("idea %d: reused %d, want %d (%v)", i, r.BaselineReuse, want, err)
		}
	}
}

func TestBaselineIsNotReusedAcrossCommandsOrPlaces(t *testing.T) {
	f := &fakeRun{times: map[string]float64{"base|": 10, "variant|": 7}, jitter: 0.05}
	l, tg, vdir := setup(t, f)
	if _, err := l.Try(tg, Variant{Label: "a", Dir: vdir}); err != nil {
		t.Fatal(err)
	}
	moved := l
	moved.Where = "container some-image"
	if r, _ := moved.Try(tg, Variant{Label: "b", Dir: vdir}); r.BaselineReuse != 0 {
		t.Fatal("a baseline timed directly must not be compared with runs made in a container")
	}
	other := tg
	other.Run = []string{"run", "--big-input"}
	if r, _ := l.Try(other, Variant{Label: "c", Dir: vdir}); r.BaselineReuse != 0 {
		t.Fatal("a baseline of one command must not be reused for another")
	}
}

func TestAChangeThatDoesNothingIsNotCalledAWin(t *testing.T) {
	f := &fakeRun{times: map[string]float64{"base|": 10, "base|X=1": 10}, jitter: 0.02}
	l, tg, _ := setup(t, f)
	r, err := l.Try(tg, Variant{Label: "placebo", Env: []string{"X=1"}})
	if err != nil {
		t.Fatal(err)
	}
	if v := r.Decision.Verdict; v != NoDifference && v != Inconclusive {
		t.Fatalf("identical speed must never be faster or slower: %+v", r.Decision)
	}
	if len(r.VariantSec) > tg.Plan().MaxRuns() {
		t.Fatalf("ran past the plan: %d", len(r.VariantSec))
	}
}

func TestTargetStatisticsAreBounded(t *testing.T) {
	f := &fakeRun{}
	l, tg, _ := setup(t, f)
	for _, bad := range []Target{
		{Name: "a", Dir: tg.Dir, Run: tg.Run, MaxRuns: 3},
		{Name: "a", Dir: tg.Dir, Run: tg.Run, Alpha: 0.9},
		{Name: "a", Dir: tg.Dir, Run: tg.Run, MarginPct: 80},
	} {
		if err := Save(l.Home, nil, bad); err == nil {
			t.Errorf("%+v must be refused", bad)
		}
	}
	if p := (Target{MaxRuns: 20, Alpha: 0.01}).Plan(); p.MaxRuns() != 20 || p.Alpha != 0.01 || p.MarginPct != 2 {
		t.Fatalf("%+v", p)
	}
}

func TestBrokenVariantsAreNotTimedOrCredited(t *testing.T) {
	f := &fakeRun{times: map[string]float64{"base|": 10, "variant|": 1}, out: map[string]string{"base|": "A", "variant|": "B"}}
	l, tg, vdir := setup(t, f)
	r, err := l.Try(tg, Variant{Label: "wrong-answer", Dir: vdir})
	if err != nil || r.Decision.Verdict != Broken || !strings.Contains(r.Reason, "output differs") {
		t.Fatalf("ten times faster with different output is broken, not faster: %+v %v", r, err)
	}
	f.out = nil
	f.fail = map[string]bool{"check@variant|": true}
	before := len(f.calls)
	r, err = l.Try(tg, Variant{Label: "fails-check", Dir: vdir})
	if err != nil || r.Decision.Verdict != Broken || len(f.calls)-before != 1 {
		t.Fatalf("a variant that fails the check must cost one command and no timing: %+v calls=%v", r, f.calls[before:])
	}
}

func TestVariantRules(t *testing.T) {
	f := &fakeRun{times: map[string]float64{"base|": 10}}
	l, tg, _ := setup(t, f)
	for name, v := range map[string]Variant{
		"same as baseline": {Label: "x"},
		"no label":         {Env: []string{"A=1"}},
		"sets JM_HOME":     {Label: "x", Env: []string{"JM_HOME=/tmp"}},
		"sets PATH":        {Label: "x", Env: []string{"PATH=/evil"}},
		"malformed env":    {Label: "x", Env: []string{"novalue"}},
		"inside jm home":   {Label: "x", Dir: l.Home},
	} {
		if _, err := l.Try(tg, v); err == nil {
			t.Errorf("%s: must be refused", name)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("refused variants must run nothing: %v", f.calls)
	}
}

func TestHistoryRejectsEditedRecords(t *testing.T) {
	f := &fakeRun{times: map[string]float64{"base|": 10, "variant|": 12}, jitter: 0.05}
	l, tg, vdir := setup(t, f)
	if _, err := l.Try(tg, Variant{Label: "slow", Dir: vdir}); err != nil {
		t.Fatal(err)
	}
	h, forged, err := History(l.Home, "app")
	if err != nil || len(h) != 1 || forged != 0 || h[0].Decision.Verdict != Slower {
		t.Fatalf("%+v %d %v", h, forged, err)
	}
	p := filepath.Join(l.Home, "lab", "app", "experiments.jsonl")
	b, _ := os.ReadFile(p)
	os.WriteFile(p, []byte(strings.Replace(string(b), `"verdict":"slower"`, `"verdict":"faster"`, 1)), 0o600)
	if h, forged, _ := History(l.Home, "app"); len(h) != 0 || forged != 1 {
		t.Fatalf("an edited verdict must not be shown as genuine: %d good, %d forged", len(h), forged)
	}
}

// Kinds is the list other packages build on (internal/advise keeps a rule per kind). It has to be
// exactly what Diagnose can say: a kind missing from it would get no advice, and one that Diagnose
// never reports would be advice nobody can reach.
func TestKindsIsExactlyWhatDiagnoseReports(t *testing.T) {
	reported := map[string]bool{}
	for _, p := range []Profile{
		{WarmSec: 0.05, ColdSec: 3},
		{WarmSec: 2, ColdSec: 9, CPUPerWall: 3, OneThreadSec: 6, CPUs: 8},
		{WarmSec: 10, ColdSec: 10, CPUPerWall: 0.2, OneThreadSec: 10, CPUs: 8},
		{WarmSec: 10, ColdSec: 10, CPUPerWall: 7, OneThreadSec: 8, CPUs: 8},
		{WarmSec: 10, ColdSec: 10, CPUPerWall: 7, OneThreadSec: 8, CPUs: 8, SpreadPct: 25},
		{WarmSec: 10, ColdSec: 10, CPUPerWall: 1, OneThreadSec: 10.2, CPUs: 8},
		{WarmSec: 10, ColdSec: 10, CPUPerWall: 6, OneThreadSec: 40, CPUs: 8, OutputMB: 200},
	} {
		for _, in := range Diagnose(p) {
			reported[in.Kind] = true
			if !slices.Contains(Kinds, in.Kind) {
				t.Errorf("Diagnose reports %q, which Kinds does not list", in.Kind)
			}
		}
	}
	for _, k := range Kinds {
		if !reported[k] {
			t.Errorf("Kinds lists %q, which no profile here makes Diagnose report", k)
		}
	}
	src, err := os.ReadFile("lab.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`add\("([a-z-]+)"`).FindAllStringSubmatch(string(src), -1) {
		if !slices.Contains(Kinds, m[1]) {
			t.Errorf("lab.go reports %q, which Kinds does not list", m[1])
		}
	}
}

func TestDiagnose(t *testing.T) {
	kinds := func(p Profile) string {
		var k []string
		for _, in := range Diagnose(p) {
			k = append(k, in.Kind)
		}
		return strings.Join(k, ",")
	}
	for want, p := range map[string]Profile{
		"too-short":       {WarmSec: 0.05, ColdSec: 3},
		"":                {WarmSec: 10, ColdSec: 10.5, CPUPerWall: 6, OneThreadSec: 40, CPUs: 8, SpreadPct: 3},
		"cold-start":      {WarmSec: 2, ColdSec: 9, CPUPerWall: 3, OneThreadSec: 6, CPUs: 8},
		"waiting":         {WarmSec: 10, ColdSec: 10, CPUPerWall: 0.2, OneThreadSec: 10, CPUs: 8},
		"oversubscribed":  {WarmSec: 10, ColdSec: 10, CPUPerWall: 7, OneThreadSec: 8, CPUs: 8},
		"noisy":           {WarmSec: 10, ColdSec: 10, CPUPerWall: 7, OneThreadSec: 8, CPUs: 8, SpreadPct: 25},
		"single-threaded": {WarmSec: 10, ColdSec: 10, CPUPerWall: 1, OneThreadSec: 10.2, CPUs: 8},
		// The first real profile: deterministic and single-threaded, but 30% noisy. The noise must
		// not be read as a cold start, and the one-thread timing must not be trusted.
		"noisy,single-threaded": {WarmSec: 3.69, WarmMaxSec: 4.8, ColdSec: 5.9, SpreadPct: 30, CPUPerWall: 1.0, OneThreadSec: 5.4, CPUs: 24},
		"chatty-output":         {WarmSec: 10, ColdSec: 10, CPUPerWall: 6, OneThreadSec: 40, CPUs: 8, OutputMB: 200},
	} {
		if got := kinds(p); got != want {
			t.Errorf("%+v: got %q, want %q", p, got, want)
		}
	}
	p := Profile{WarmSec: 2, ColdSec: 9, CPUPerWall: 0.2, CPUs: 8}
	p.Inefficiencies = Diagnose(p)
	if h := Hypotheses(p); len(h) < 5 || !strings.HasPrefix(h[0], "[cold-start]") {
		t.Fatalf("%q", h)
	}
}

func TestProfileSpendsFewRunsAndNotesDeterminism(t *testing.T) {
	f := &fakeRun{times: map[string]float64{"base|": 4}, out: map[string]string{"base|": "same"}}
	l, tg, _ := setup(t, f)
	f.times["base|"+strings.Join(oneThread, ",")] = 4.1
	p, err := l.ProfileTarget(tg)
	if err != nil {
		t.Fatal(err)
	}
	if p.Runs > 7 || !p.Deterministic {
		t.Fatalf("runs=%d deterministic=%v", p.Runs, p.Deterministic)
	}
	if back, err := LoadProfile(l.Home, "app"); err != nil || back.WarmSec != p.WarmSec {
		t.Fatalf("%v", err)
	}
}
