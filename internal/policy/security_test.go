package policy

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestBudgetsAreBoundedAbove(t *testing.T) {
	for name, p := range map[string]Policy{
		"ram":     {RAMBudgetMB: maxBudget + 1, ScratchBudgetGB: 1},
		"scratch": {RAMBudgetMB: 1024, ScratchBudgetGB: maxBudget + 1},
		"output":  {RAMBudgetMB: 1024, ScratchBudgetGB: 1, OutputBudgetGB: maxBudget + 1},
	} {
		if _, err := Save(t.TempDir(), p); err == nil {
			t.Errorf("%s: a budget this large overflows when turned into bytes and must be refused", name)
		}
	}
}

// Protected paths that cannot be read are not "no protected paths".
func TestProtectedPathsOfAnUnreadablePolicyAreAnError(t *testing.T) {
	home, keep := t.TempDir(), t.TempDir()
	if got, err := ProtectedPaths(home); err != nil || got != nil {
		t.Fatalf("no policy declares nothing: %v, %v", got, err)
	}
	if _, err := Save(home, Policy{RAMBudgetMB: 1024, ScratchBudgetGB: 1, Protect: []string{keep}}); err != nil {
		t.Fatal(err)
	}
	if got, err := ProtectedPaths(home); err != nil || !slices.Equal(got, []string{filepath.Clean(keep)}) {
		t.Fatalf("%v, %v", got, err)
	}
	if err := os.WriteFile(Path(home), []byte(`{"protect": ["`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ProtectedPaths(home); err == nil {
		t.Fatal("a damaged policy may list folders that must not be touched")
	}
	os.Remove(Path(home))
	if err := os.Symlink(filepath.Join(keep, "gone.json"), Path(home)); err != nil {
		t.Skip("symlinks not available here:", err)
	}
	if got, err := ProtectedPaths(home); err == nil {
		t.Fatalf("a link to a policy that is gone reads as %v", got)
	}
}
