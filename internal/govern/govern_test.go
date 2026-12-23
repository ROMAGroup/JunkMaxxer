package govern

import (
	"errors"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"junkmaxxer/internal/policy"
)

func find(vars []Var, name string) (Var, bool) {
	for _, v := range vars {
		if v.Name == name {
			return v, true
		}
	}
	return Var{}, false
}

func TestNoPolicyDefaultsToOneJob(t *testing.T) {
	p := Build(nil, errors.New("no policy file"), Options{}, nil)
	if p.Jobs != 1 || p.Source != "default" {
		t.Fatalf("jobs=%d source=%s, want 1/default", p.Jobs, p.Source)
	}
	if len(p.Notes) == 0 {
		t.Fatal("expected a note explaining the conservative default")
	}
	if v, _ := find(p.Set, "GOFLAGS"); v.Value != "-p=1" {
		t.Fatalf("GOFLAGS=%q", v.Value)
	}
}

func TestPolicyRAMCapsJobs(t *testing.T) {
	pol := &policy.Policy{RAMBudgetMB: 3072, ScratchBudgetGB: 1}
	p := Build(pol, nil, Options{PerJobMB: 1536}, nil)
	want := min(max(runtime.NumCPU()-1, 1), 2)
	if p.Jobs != want || p.Source != "policy" {
		t.Fatalf("jobs=%d source=%s, want %d/policy", p.Jobs, p.Source, want)
	}
	if v, _ := find(p.Set, "MAKEFLAGS"); v.Value != "-j"+strconv.Itoa(want) {
		t.Fatalf("MAKEFLAGS=%q", v.Value)
	}
	if v, _ := find(p.Set, "GOMEMLIMIT"); v.Value != "1536MiB" {
		t.Fatalf("GOMEMLIMIT=%q", v.Value)
	}
}

func TestFlagOverBudgetWarns(t *testing.T) {
	pol := &policy.Policy{RAMBudgetMB: 1024, ScratchBudgetGB: 1}
	p := Build(pol, nil, Options{Jobs: 8, PerJobMB: 1024}, nil)
	if p.Jobs != 8 || p.Source != "flag" {
		t.Fatalf("jobs=%d source=%s", p.Jobs, p.Source)
	}
	if len(p.Notes) == 0 || !strings.Contains(p.Notes[0], "thrash") {
		t.Fatalf("expected thrash warning, got %v", p.Notes)
	}
}

func TestUserSettingsAreKept(t *testing.T) {
	env := []string{"cargo_build_jobs=6", "GOFLAGS=-mod=vendor -p=3", "GRADLE_OPTS=-Xmx512m"}
	p := Build(nil, nil, Options{Jobs: 2}, env)
	if _, ok := find(p.Set, "CARGO_BUILD_JOBS"); ok {
		t.Fatal("overrode a user-set CARGO_BUILD_JOBS (case-insensitive)")
	}
	if _, ok := find(p.Set, "GOFLAGS"); ok {
		t.Fatal("overrode a user GOFLAGS that already sets -p")
	}
	if v, _ := find(p.Set, "GRADLE_OPTS"); v.Value != "-Xmx512m -Dorg.gradle.workers.max=2" {
		t.Fatalf("GRADLE_OPTS=%q, want user flags preserved with the cap appended", v.Value)
	}
	if len(p.Kept) != 2 {
		t.Fatalf("kept=%v, want 2", p.Kept)
	}
}

func TestThreadsSplitBetweenJobs(t *testing.T) {
	p := Build(nil, nil, Options{Jobs: 1000}, nil)
	if p.ThreadsPerJob != 1 {
		t.Fatalf("threads per job = %d, want 1 when jobs exceed CPUs", p.ThreadsPerJob)
	}
}

func TestLeanStopsResidentDaemons(t *testing.T) {
	p := Build(nil, nil, Options{Jobs: 2, Lean: true}, []string{"GRADLE_OPTS=-Xmx512m"})
	if v, _ := find(p.Set, "GRADLE_OPTS"); v.Value != "-Xmx512m -Dorg.gradle.workers.max=2 -Dorg.gradle.daemon=false" {
		t.Fatalf("GRADLE_OPTS=%q", v.Value)
	}
	for _, n := range []string{"NX_DAEMON", "SCCACHE_IDLE_TIMEOUT"} {
		if _, ok := find(p.Set, n); !ok {
			t.Errorf("lean mode did not set %s", n)
		}
	}
	if q := Build(nil, nil, Options{Jobs: 2}, nil); len(q.Set) >= len(p.Set) {
		t.Error("lean variables must be opt-in")
	}
}

func TestCacheReserveShrinksJobs(t *testing.T) {
	pol := &policy.Policy{RAMBudgetMB: 4096, CacheReserveMB: 2048, ScratchBudgetGB: 1}
	p := Build(pol, nil, Options{PerJobMB: 1024}, nil)
	if want := min(max(runtime.NumCPU()-1, 1), 2); p.Jobs != want {
		t.Fatalf("jobs=%d, want %d: kept caches must come out of the job RAM", p.Jobs, want)
	}
}

func TestScript(t *testing.T) {
	p := Plan{Set: []Var{{Name: "A", Value: "it's"}}}
	for shell, want := range map[string]string{
		"sh":  "export A='it'\\''s'\n",
		"ps":  "$env:A = 'it''s'\n",
		"cmd": "set \"A=it's\"\n",
	} {
		got, err := p.Script(shell)
		if err != nil || got != want {
			t.Errorf("%s: got %q err %v, want %q", shell, got, err, want)
		}
	}
	if _, err := p.Script("fish"); err == nil {
		t.Error("unknown shell accepted")
	}
}

func TestDifferentlyCasedVariableIsLeftAlone(t *testing.T) {
	p := Build(nil, nil, Options{Jobs: 2}, []string{"goflags=-mod=vendor"})
	if _, ok := find(p.Set, "GOFLAGS"); ok {
		t.Fatal("GOFLAGS was built from the value of a differently-cased variable")
	}
	if _, ok := find(p.Kept, "GOFLAGS"); !ok {
		t.Fatal("the differently-cased setting should be reported as kept")
	}
}

func TestCmdScriptSkipsValuesItCannotQuote(t *testing.T) {
	p := Plan{Set: []Var{{Name: "A", Value: "100%x"}, {Name: "B", Value: "ok"}}}
	got, err := p.Script("cmd")
	if err != nil || strings.Contains(got, `set "A=`) || !strings.Contains(got, `set "B=ok"`) || !strings.Contains(got, "rem skipped A") {
		t.Fatalf("%q %v", got, err)
	}
}

func TestServiceThrottleScalesDerivedJobsButNotExplicitOnes(t *testing.T) {
	pol := &policy.Policy{RAMBudgetMB: 1 << 20, ScratchBudgetGB: 1}
	free := Build(pol, nil, Options{PerJobMB: 1}, nil)
	if free.Jobs < 2 {
		t.Skip("needs a machine with at least 3 CPUs")
	}
	capped := Build(pol, nil, Options{PerJobMB: 1, CapPct: 50, CapWhy: "slow"}, nil)
	if capped.Jobs >= free.Jobs || capped.Jobs < 1 {
		t.Fatalf("jobs %d -> %d: a 50%% cap must lower the count and leave at least one", free.Jobs, capped.Jobs)
	}
	if n := capped.Notes; len(n) == 0 || !strings.Contains(strings.Join(n, " "), "JunkMaxxer service") {
		t.Fatalf("the plan must say the service lowered it: %v", n)
	}
	explicit := Build(pol, nil, Options{Jobs: free.Jobs, PerJobMB: 1, CapPct: 50}, nil)
	if explicit.Jobs != free.Jobs {
		t.Fatalf("-jobs %d is the operator's choice and must not be scaled, got %d", free.Jobs, explicit.Jobs)
	}
	measured := Build(pol, nil, Options{Jobs: free.Jobs, Measured: true, PerJobMB: 1, CapPct: 50}, nil)
	if measured.Jobs >= free.Jobs {
		t.Fatal("a profile's job count is scaled while the machine is slow")
	}
}

// What other commands left of the RAM budget lowers the count and never raises it, and the
// environment the tools read must say the lowered number.
func TestShareLowersTheJobs(t *testing.T) {
	low := Build(nil, nil, Options{Jobs: 4, Measured: true, ShareJobs: 2}, nil)
	if low.Jobs != 2 || len(low.Notes) == 0 || !strings.Contains(strings.Join(low.Env(), "\n"), "MAKEFLAGS=-j2") {
		t.Errorf("%d jobs, notes %q, env %q", low.Jobs, low.Notes, low.Env())
	}
	for _, n := range []int{0, 4, 9} {
		if p := Build(nil, nil, Options{Jobs: 4, Measured: true, ShareJobs: n}, nil); p.Jobs != 4 {
			t.Errorf("share %d gave %d jobs, want 4", n, p.Jobs)
		}
	}
}
