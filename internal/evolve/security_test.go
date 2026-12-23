package evolve

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/watch"
)

// The last entry has nothing chained after it, so only its signature can show an edit.
func TestEditingTheLastJournalEntryIsDetected(t *testing.T) {
	home, st := setup(t)
	if _, err := Apply(Env{Home: home}, Proposal{Finding: "policy-unmeasured", Action: act(Advise)}, st, false); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(home); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(journalPath(home))
	edited := strings.Replace(string(raw), `"status":"proposed"`, `"status":"kept"`, 1)
	if edited == string(raw) {
		t.Fatal("test assumption: the status is in the file")
	}
	os.WriteFile(journalPath(home), []byte(edited), 0o600)
	if n, err := Verify(home); err == nil || n != 0 {
		t.Fatalf("an edited last entry passed: %d good, %v", n, err)
	}
}

func TestTheBudgetNeverExceedsTheMachine(t *testing.T) {
	_, st := setup(t) // declared RAM 16384 MB
	st.MeasuredRAM = 999999
	if _, err := Validate(act(SetRAMBudget, "mb", 16385), st); err == nil {
		t.Fatal("a budget above the declared RAM was accepted because a test 'measured' it")
	}
}

// Advice is for the operator to carry out: neither automatic mode nor force turns it into a change.
func TestAdviceIsNeverApplied(t *testing.T) {
	home, st := setup(t)
	for _, force := range []bool{false, true} {
		e, err := Apply(Env{Home: home, Auto: true}, Proposal{Finding: "logs-large", Action: act(Advise)}, st, force)
		if err != nil || e.Status != Proposed {
			t.Fatalf("force=%v: %s, %v", force, e.Status, err)
		}
	}
}

func TestAChangeThatBreaksTheCanaryIsRolledBack(t *testing.T) {
	home, st := setup(t)
	calls := 0
	env := Env{Home: home, Auto: true, Measure: func() ([]float64, bool) {
		calls++
		if calls == 1 {
			return []float64{1000, 1000, 1000, 1000, 1000}, true
		}
		return []float64{1, 1, 1, 1, 1}, false // very fast, because it failed
	}}
	e, err := Apply(env, Proposal{Finding: "x", Action: act(SetCacheReserve, "mb", 1024)}, st, false)
	if err != nil || e.Status != RolledBack {
		t.Fatalf("%+v, %v", e, err)
	}
	if p, err := policy.Load(home); err != nil || p.CacheReserveMB != 0 {
		t.Fatalf("the setting was left changed: %+v, %v", p, err)
	}
}

func TestAModelCannotFloodTheJournal(t *testing.T) {
	_, st := setup(t)
	var fs []watch.Finding
	var ps []string
	for i := range 20 {
		f := watch.Finding{Kind: "bench-regression", Subject: fmt.Sprintf("w%d", i)}
		fs = append(fs, f)
		ps = append(ps, fmt.Sprintf(`{"finding":%q,"action":"advise","reason":%q}`, f.Key(), strings.Repeat("long ", 1000)))
	}
	ok, dropped, err := ParseAgent(`{"proposals":[`+strings.Join(ps, ",")+`]}`, fs, st)
	if err != nil || len(ok) != 8 || len(dropped) != 1 {
		t.Fatalf("%d accepted, %d dropped, %v", len(ok), len(dropped), err)
	}
	for _, p := range ok {
		if len(p.Reason) > 600 {
			t.Fatalf("a reason of %d bytes was kept", len(p.Reason))
		}
	}
}
