package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHomeOverrideAndDefault(t *testing.T) {
	custom := filepath.Join(t.TempDir(), "jm")
	t.Setenv("JM_HOME", custom)
	h, err := Home()
	if err != nil || h != custom {
		t.Fatalf("Home() = %q, %v; want JM_HOME override", h, err)
	}
	t.Setenv("JM_HOME", "")
	h, err = Home()
	if err != nil || h == "" {
		t.Fatalf("default Home() = %q, %v", h, err)
	}
	if filepath.Base(h) != "junkmaxxer" {
		t.Errorf("default home %q should end in junkmaxxer", h)
	}
}

func TestNamesRejectTraversal(t *testing.T) {
	for _, bad := range []string{"../x", "a/b", "", ".hidden", "a b"} {
		if _, err := ExamDir("/h", bad); err == nil {
			t.Errorf("ExamDir accepted %q", bad)
		}
		if _, err := RunDir("/h", bad); err == nil {
			t.Errorf("RunDir accepted %q", bad)
		}
	}
}

func TestHomeIsAbsolute(t *testing.T) {
	t.Setenv("JM_HOME", "relative-home")
	h, err := Home()
	if err != nil || !filepath.IsAbs(h) {
		t.Fatalf("Home() = %q, %v; a relative JM_HOME must become absolute", h, err)
	}
}

func TestOverlapsRelativeCaseAndLinks(t *testing.T) {
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(old) })
	if !Overlaps("home", filepath.Join(dir, "home", "x")) {
		t.Error("relative vs absolute path not compared")
	}
	if !Overlaps(filepath.Join(dir, "Keep"), filepath.Join(dir, "keep", "a")) {
		t.Error("case difference must count as overlap")
	}
	if Overlaps(filepath.Join(dir, "a"), filepath.Join(dir, "ab")) {
		t.Error("sibling with a shared prefix is not an overlap")
	}
	target := filepath.Join(dir, "protected")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("symlinks not available here:", err)
	}
	if !Overlaps(target, filepath.Join(link, "out")) {
		t.Error("a path through a symlink into a protected folder must overlap it")
	}
}

func TestWriteFileAtomic(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.json")
	for _, body := range []string{"one", "two"} {
		if err := WriteFileAtomic(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(p); string(b) != body {
			t.Fatalf("got %q", b)
		}
	}
	if ents, _ := os.ReadDir(filepath.Dir(p)); len(ents) != 1 {
		t.Fatalf("temp files left behind: %d entries", len(ents))
	}
}

func TestExtendedLengthPathFolds(t *testing.T) {
	dir := t.TempDir()
	ext := `\\?\` + dir
	if !filepath.IsAbs(ext) {
		t.Skip("extended-length paths are not a syntax on this system")
	}
	if !Overlaps(dir, filepath.Join(ext, "hidden")) {
		t.Error(`a \\?\ spelling of a path inside home must overlap it`)
	}
}
