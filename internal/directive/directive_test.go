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

// Every entry document must quote the directive verbatim, so no doc can drift from it. CLAUDE.md
// and GEMINI.md carry it by importing AGENTS.md: see TestAgentFilesOnlyImportAgents.
func TestEntryDocsQuoteDirective(t *testing.T) {
	root := repoRoot(t)
	for _, name := range []string{"DIRECTIVE.md", "README.md", "AGENTS.md"} {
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

// CLAUDE.md and GEMINI.md must be exactly the import of AGENTS.md, so every agent loads the same
// instructions and the directive with them. Any other content could contradict it.
func TestAgentFilesOnlyImportAgents(t *testing.T) {
	root := repoRoot(t)
	for name, want := range map[string]string{
		"CLAUDE.md": "@AGENTS.md\n",
		"GEMINI.md": "<!-- Do not edit. All agent instructions live in AGENTS.md. -->\n@./AGENTS.md\n",
	} {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := strings.ReplaceAll(string(b), "\r\n", "\n"); got != want {
			t.Errorf("%s must contain exactly %q, got %q", name, want, got)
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
