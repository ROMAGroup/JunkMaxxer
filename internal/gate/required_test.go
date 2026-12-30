package gate

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

// A theorem that is proved but not required can be deleted, or lose its proof, and the check still
// passes. That happened to the seven of Once.lean when they were added.
func TestEveryAuditedTheoremIsRequired(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "proofs", "Audit.lean"))
	if err != nil {
		t.Fatal(err)
	}
	var audited []string
	for _, m := range regexp.MustCompile(`(?m)^#print axioms (\S+)`).FindAllStringSubmatch(string(raw), -1) {
		audited = append(audited, m[1])
	}
	if len(audited) < 88 {
		t.Fatalf("only %d theorems in Audit.lean", len(audited))
	}
	for _, name := range audited {
		if !slices.Contains(RequiredTheorems, name) {
			t.Errorf("%s is not in RequiredTheorems", name)
		}
	}
	for _, name := range RequiredTheorems {
		if !slices.Contains(audited, name) {
			t.Errorf("%s is required, and Audit.lean does not ask about it", name)
		}
	}
}
