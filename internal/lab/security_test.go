package lab

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"junkmaxxer/internal/policy"
)

func TestTargetsStayOutOfTheHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(filepath.Join(home, "gate"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{home, filepath.Join(home, "gate"), filepath.Dir(home)} {
		if err := Save(home, nil, Target{Name: "a", Dir: d, Run: []string{"x"}}); err == nil {
			t.Errorf("a target in %s was accepted: its commands would run beside the signing key", d)
		}
	}
	for _, name := range []string{"../escaped", "a/b", ""} {
		if err := Save(home, nil, Target{Name: name, Dir: t.TempDir(), Run: []string{"x"}}); err == nil {
			t.Errorf("target name %q was accepted", name)
		}
		if _, err := Load(home, name); err == nil || !strings.Contains(err.Error(), "invalid target name") {
			t.Errorf("loading target %q: %v", name, err)
		}
	}
}

// A lab opened on a home holds variants to that home's protected paths, and to all of them: when
// the policy cannot be read, no variant folder is used at all.
func TestVariantsStayOutOfProtectedPlaces(t *testing.T) {
	f := &fakeRun{times: map[string]float64{"base|": 10, "variant|": 7}, jitter: 0.05}
	l, tg, vdir := setup(t, f)
	open := func() Lab {
		o := New(l.Home)
		o.Run, o.Now = l.Run, l.Now
		return o
	}
	if _, err := policy.Save(l.Home, policy.Policy{RAMBudgetMB: 1024, ScratchBudgetGB: 1, Protect: []string{vdir}}); err != nil {
		t.Fatal(err)
	}
	if _, err := open().Try(tg, Variant{Label: "a", Dir: vdir}); err == nil || !strings.Contains(err.Error(), "protected location") {
		t.Errorf("a variant in a protected folder: %v", err)
	}
	if err := os.WriteFile(policy.Path(l.Home), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := open().Try(tg, Variant{Label: "b", Dir: vdir}); err == nil {
		t.Error("with an unreadable policy the protected folder was used")
	}
	if len(f.calls) != 0 {
		t.Fatalf("commands were run: %v", f.calls)
	}
}
