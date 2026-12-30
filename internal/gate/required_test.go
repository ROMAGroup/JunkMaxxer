package gate

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// names lists what the pattern finds in the file, with before put in front.
func names(t *testing.T, path, before, pattern string) (out []string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(string(raw), -1) {
		out = append(out, before+m[1])
	}
	return out
}

// A theorem that is not required can go, together with its line in Audit.lean, and the proofs still
// count as complete. The seven of Once.lean were stated and audited, and not required.
func TestStatedAuditedAndRequiredAreTheSame(t *testing.T) {
	proofs := filepath.Join("..", "..", "proofs")
	files, err := filepath.Glob(filepath.Join(proofs, "JunkMaxxer", "*.lean"))
	if err != nil || len(files) == 0 {
		t.Fatalf("%v, %v", files, err)
	}
	var stated []string
	for _, f := range files {
		space := "JunkMaxxer." + strings.TrimSuffix(filepath.Base(f), ".lean") + "."
		stated = append(stated, names(t, f, space, `(?m)^\s*(?:(?:private|protected)\s+)*(?:theorem|lemma)\s+([^\s:({\[]+)`)...)
	}
	lists := map[string][]string{
		"stated in proofs/JunkMaxxer": stated,
		"asked about in Audit.lean":   names(t, filepath.Join(proofs, "Audit.lean"), "", `(?m)^\s*#print axioms\s+(\S+)`),
		"in RequiredTheorems":         RequiredTheorems,
	}
	for what, list := range lists {
		for i, n := range list {
			if slices.Contains(list[:i], n) {
				t.Errorf("%s is twice %s", n, what)
			}
			for other, there := range lists {
				if !slices.Contains(there, n) {
					t.Errorf("%s is %s, and not %s", n, what, other)
				}
			}
		}
	}
}
