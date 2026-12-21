package sizeguard

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScanIgnoresDirsAndEnforcesFileBudget(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "small.txt"), 10)
	write(t, filepath.Join(dir, "big.bin"), 3<<20)
	write(t, filepath.Join(dir, ".git", "huge"), 5<<20)

	rep, err := Scan(dir, DefaultIgnore, 2)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Files != 2 {
		t.Fatalf("Files = %d, want 2 (.git must be skipped)", rep.Files)
	}
	if v := rep.Violations(Budget{MaxFileBytes: 1 << 20}); len(v) != 1 {
		t.Fatalf("violations = %v, want exactly one", v)
	}
	if v := rep.Violations(Budget{}); len(v) != 0 {
		t.Fatalf("no budget should mean no violations, got %v", v)
	}
}

func write(t *testing.T, p string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, make([]byte, n), 0o644); err != nil {
		t.Fatal(err)
	}
}
