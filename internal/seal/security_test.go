package seal

import (
	"os"
	"path/filepath"
	"testing"
)

// A file that cannot be read cannot be vouched for: the manifest fails instead of leaving it out
// or recording an empty hash that a later run would match.
func TestAnUnreadableFileStopsTheManifest(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "a_test.go")
	if err := os.WriteFile(p, []byte("package a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(p); err == nil {
		t.Skip("this user can read every file")
	}
	if m, err := Build(root, []string{"**"}, nil); err == nil {
		t.Fatalf("sealed what could not be read: %v", m)
	}
}
