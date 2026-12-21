package policy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writePolicy(t *testing.T, home, body string) {
	t.Helper()
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(home), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMissingPolicyIsReported(t *testing.T) {
	_, err := Load(t.TempDir())
	if !errors.Is(err, ErrMissing) {
		t.Fatalf("a missing policy must be ErrMissing, got %v", err)
	}
}

func TestLoadRejectsUnknownFieldsAndBadBudgets(t *testing.T) {
	cases := map[string]string{
		"typo field":     `{"ram_budget_mb":1,"scratch_budget_gb":1,"scratch_budget":1}`,
		"zero ram":       `{"ram_budget_mb":0,"scratch_budget_gb":1}`,
		"zero scratch":   `{"ram_budget_mb":1,"scratch_budget_gb":0}`,
		"negative out":   `{"ram_budget_mb":1,"scratch_budget_gb":1,"output_budget_gb":-1}`,
		"relative guard": `{"ram_budget_mb":1,"scratch_budget_gb":1,"protect":["results"]}`,
	}
	for name, body := range cases {
		home := t.TempDir()
		writePolicy(t, home, body)
		if _, err := Load(home); err == nil {
			t.Errorf("%s: Load accepted an invalid policy", name)
		}
	}
}

func TestProtectedCoversParentsAndChildren(t *testing.T) {
	keep := filepath.Join(t.TempDir(), "keep")
	p := Policy{RAMBudgetMB: 1, ScratchBudgetGB: 1, Protect: []string{keep}}
	if !p.Protected(keep) {
		t.Error("the protected folder itself must be protected")
	}
	if !p.Protected(filepath.Join(keep, "sub")) {
		t.Error("a folder inside a protected one must be protected")
	}
	if !p.Protected(filepath.Dir(keep)) {
		t.Error("deleting a parent of a protected folder would delete it, so the parent must be protected")
	}
	if p.Protected(filepath.Join(t.TempDir(), "other")) {
		t.Error("an unrelated folder must not be protected")
	}
}

func TestCheckPlacementRefusesHomeAndProtected(t *testing.T) {
	home := t.TempDir()
	keep := filepath.Join(t.TempDir(), "keep")
	if err := CheckPlacement(home, []string{keep}, filepath.Join(home, "x")); err == nil {
		t.Error("placement inside the grading home must be refused")
	}
	if err := CheckPlacement(home, []string{keep}, filepath.Join(keep, "out")); err == nil {
		t.Error("placement inside a protected folder must be refused")
	}
	if err := CheckPlacement(home, []string{keep}, filepath.Join(t.TempDir(), "out")); err != nil {
		t.Errorf("an ordinary folder should be accepted: %v", err)
	}
}

func TestExampleParsesAsPolicy(t *testing.T) {
	home := t.TempDir()
	keep := filepath.ToSlash(filepath.Join(t.TempDir(), "keep"))
	body := strings.Replace(Example(), `"C:/Users/you/keep-these-results"`, `"`+keep+`"`, 1)
	writePolicy(t, home, body)
	if _, err := Load(home); err != nil {
		t.Fatalf("the example must be a valid policy: %v", err)
	}
}

func TestCacheReserve(t *testing.T) {
	for _, c := range []struct {
		reserve int64
		ok      bool
	}{{0, true}, {1024, true}, {4096, false}, {-1, false}} {
		_, err := Policy{RAMBudgetMB: 4096, ScratchBudgetGB: 1, CacheReserveMB: c.reserve}.validate()
		if (err == nil) != c.ok {
			t.Errorf("reserve %d: err=%v, want ok=%v", c.reserve, err, c.ok)
		}
	}
	if got := (Policy{RAMBudgetMB: 4096, CacheReserveMB: 1024}).JobRAMMB(); got != 3072 {
		t.Errorf("JobRAMMB=%d", got)
	}
}

func TestSaveValidatesAndKeepsBackup(t *testing.T) {
	home := t.TempDir()
	if _, err := Save(home, Policy{RAMBudgetMB: 0, ScratchBudgetGB: 1}); err == nil {
		t.Fatal("invalid policy saved")
	}
	backup, err := Save(home, Policy{RAMBudgetMB: 2048, ScratchBudgetGB: 10})
	if err != nil || backup != "" {
		t.Fatalf("first save: %q %v", backup, err)
	}
	backup, err = Save(home, Policy{RAMBudgetMB: 4096, ScratchBudgetGB: 10})
	if err != nil || backup == "" {
		t.Fatalf("second save should report a backup: %q %v", backup, err)
	}
	if p, err := Load(home); err != nil || p.RAMBudgetMB != 4096 {
		t.Fatalf("%+v %v", p, err)
	}
	old, _ := os.ReadFile(backup)
	if !strings.Contains(string(old), "2048") {
		t.Fatalf("backup does not hold the previous policy: %s", old)
	}
}
