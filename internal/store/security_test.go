package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNamesAreBounded(t *testing.T) {
	if !ValidName(strings.Repeat("a", 64)) || ValidName(strings.Repeat("a", 65)) {
		t.Fatal("a name is at most 64 characters: it becomes a file name")
	}
}

func TestInsideFollowsLinks(t *testing.T) {
	parent, outside := t.TempDir(), t.TempDir()
	if !Inside(parent, filepath.Join(parent, "a", "b")) || Inside(parent, parent+"-beside") || Inside(parent, outside) {
		t.Fatal("inside means at or below the parent, and nothing else")
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip("symlinks not available here:", err)
	}
	if Inside(parent, filepath.Join(link, "x")) {
		t.Fatal("a link that leads out of the parent is not inside it")
	}
}

// A damaged or unreadable key is an error. Replacing it silently would make every seal and receipt
// signed so far look forged; using it would let one be forged.
func TestABadKeyIsNeitherUsedNorReplaced(t *testing.T) {
	t.Run("too short", func(t *testing.T) {
		home := t.TempDir()
		p := filepath.Join(home, "key")
		if err := os.WriteFile(p, []byte("short"), 0o600); err != nil {
			t.Fatal(err)
		}
		if k, err := Key(home); err == nil {
			t.Fatalf("a key of %d bytes was accepted", len(k))
		}
		if b, _ := os.ReadFile(p); string(b) != "short" {
			t.Fatal("the damaged key was replaced")
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		home := t.TempDir()
		p := filepath.Join(home, "key")
		if err := os.Symlink("key", p); err != nil { // a link to itself: there, and never readable
			t.Skip("symlinks not available here:", err)
		}
		if _, err := Key(home); err == nil {
			t.Fatal("a key that cannot be read was replaced by a new one")
		}
		if st, err := os.Lstat(p); err != nil || st.Mode()&os.ModeSymlink == 0 {
			t.Fatal("what was there was overwritten")
		}
	})
}

func TestTheKeyIsPrivate(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	key, err := Key(home)
	if err != nil || len(key) != 32 {
		t.Fatalf("%d bytes, %v", len(key), err)
	}
	probe := filepath.Join(t.TempDir(), "probe")
	os.WriteFile(probe, nil, 0o600)
	if st, _ := os.Stat(probe); st.Mode().Perm() != 0o600 {
		t.Skip("this system does not keep permission bits")
	}
	for p, want := range map[string]os.FileMode{home: 0o700, filepath.Join(home, "key"): 0o600} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: mode %v, want %v: other accounts must not reach the signing key", filepath.Base(p), st.Mode().Perm(), want)
		}
	}
}
