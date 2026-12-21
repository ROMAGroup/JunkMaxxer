package directive

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// lockedHash pins the directive. If this test fails, someone changed the directive's wording.
//
// The JunkMaxxer directive is set in stone. Do not update this hash to make the test pass. Only
// the project owner may change the directive, as a deliberate, reviewed commit that changes
// directive.go, this hash, and DIRECTIVE.md together.
const lockedHash = "3e5725b8c6170271624fe7a924e7e620ae9da32371df79b83aa76ef93ec5ec83"

func TestDirectiveIsLocked(t *testing.T) {
	if got := Hash(); got != lockedHash {
		t.Fatalf("the JunkMaxxer directive changed (sha256 %s, locked %s).\n"+
			"The directive is set in stone; revert the edit to internal/directive/directive.go.", got, lockedHash)
	}
}

// repoRoot is two levels up from this package (internal/directive).
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// Every entry point an agent or person reads first must quote the directive verbatim, so no doc
// can drift from it.
func TestEntryDocsQuoteDirective(t *testing.T) {
	root := repoRoot(t)
	for _, name := range []string{"DIRECTIVE.md", "README.md", "AGENTS.md", "CLAUDE.md", "GEMINI.md"} {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !strings.Contains(string(b), Text) {
			t.Errorf("%s does not quote the directive verbatim:\n  %s", name, Text)
		}
	}
}

// DIRECTIVE.md must list every rule verbatim too, since it is the human-readable copy of the lock.
func TestDirectiveDocListsRules(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "DIRECTIVE.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range Rules {
		if !strings.Contains(string(b), r) {
			t.Errorf("DIRECTIVE.md is missing rule:\n  %s", r)
		}
	}
}

// Rule 6: JunkMaxxer stays one dependency-free binary. A require line in go.mod breaks that.
func TestNoThirdPartyDependencies(t *testing.T) {
	f, err := os.Open(filepath.Join(repoRoot(t), "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.HasPrefix(strings.TrimSpace(sc.Text()), "require") {
			t.Fatalf("go.mod has a require directive (%q); the directive forbids third-party dependencies", sc.Text())
		}
	}
}

func TestGetReturnsCopy(t *testing.T) {
	info := Get()
	info.Rules[0] = "changed"
	if Rules[0] == "changed" {
		t.Fatal("Get exposed the original Rules slice")
	}
	if info.Hash != lockedHash {
		t.Fatalf("Get hash %s, want %s", info.Hash, lockedHash)
	}
}
